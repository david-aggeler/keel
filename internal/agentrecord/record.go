package agentrecord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

// RecordedDir is the fixture root relative to the module root.
const RecordedDir = "testdata/recorded"

// Manifest is manifest.json of one case directory.
type Manifest struct {
	CLI                 string   `json:"cli"`
	CLIVersion          string   `json:"cli_version"`
	Case                string   `json:"case"`
	Kind                Kind     `json:"kind"`
	RecordedAt          string   `json:"recorded_at"`
	Argv                []string `json:"argv"`
	EnvProfile          string   `json:"env_profile"`
	Source              string   `json:"source"`
	RegenerationCommand string   `json:"regeneration_command"`
	ReviewedBy          string   `json:"reviewed_by"`
	DerivedFrom         string   `json:"derived_from,omitempty"`
	EditedFields        []string `json:"edited_fields,omitempty"`
}

// Recorder records one planted case.
type Recorder struct {
	// Root is the module root; files go under Root/testdata/recorded.
	Root string
	// Bin overrides the CLI program; empty resolves the CLI name on PATH.
	Bin string
	// CredentialHome is the operator home the credential file is copied
	// from; empty means the current user's home.
	CredentialHome string
	// DeadCredentialFile is the operator-supplied dead credential file a
	// DeadCredential case copies into its config home in place of the live
	// login. Required by such a case and refused by every other case.
	DeadCredentialFile string
	// ReviewedBy is written to manifest.json; required.
	ReviewedBy string
	// Logger receives the keel/exec lifecycle and the recorder's records.
	Logger *slog.Logger
	// Sanitize is a test seam that replaces the sanitizing step; nil uses
	// (*Sanitizer).Sanitize. The second pass always runs.
	Sanitize func(*Sanitizer, []byte) []byte
	// Now is a test seam for recorded_at; nil uses time.Now.
	Now func() time.Time
	// Timeout bounds one CLI run; zero means 4 minutes.
	Timeout time.Duration
}

// credentialFiles names, per CLI, the credential file relative to the
// operator home and the config-home directory relative to the recording home.
var credentialFiles = map[string]struct{ file, configDir, envVar string }{
	"claude": {file: ".claude/.credentials.json", configDir: ".claude", envVar: "CLAUDE_CONFIG_DIR"},
	"codex":  {file: ".codex/auth.json", configDir: ".codex", envVar: "CODEX_HOME"},
	"agy":    {file: ".gemini/antigravity-cli/antigravity-oauth-token", configDir: "", envVar: ""},
}

// hostIdentity returns the host-identity literals of the recording box. It
// is a variable so the package tests run with fixed literals on any box.
var hostIdentity = boxLiterals

// RegenerationCommand is the command that re-records cli/name. The operator
// replaces <identity> by the identity that reads the written files.
// A dead-token case also names --dead-credential with a placeholder; the
// path of the dead credential file is never recorded.
func RegenerationCommand(cli, name string) string {
	cmd := "go run ./cmd/keel-dev testdata agent-record --reviewed-by <identity> "
	if c, ok := Lookup(cli, name); ok && c.DeadCredential {
		cmd += "--dead-credential <dead-credential-file> "
	}
	return cmd + cli + " " + name
}

// recording is the raw, unsanitized result of one case.
type recording struct {
	files map[string][]byte
	argv  []string
}

// env describes one recording environment.
type env struct {
	base, home, work, configHome string
	profile                      string
	vars                         *procexec.Env
	// credential is the operator credential file as copied into home; nil
	// for a signed-out case.
	credential []byte
}

// Record records cli/name and writes its case directory, or writes nothing.
//
// DHF-REQ: keel/requirement-238 (keel/ac-1160, keel/ac-1181)
func (r *Recorder) Record(ctx context.Context, cli, name string) error {
	c, ok := Lookup(cli, name)
	if !ok {
		return fmt.Errorf("keel/agentrecord: unknown case %s/%s", cli, name)
	}
	if strings.TrimSpace(r.ReviewedBy) == "" {
		return errors.New("keel/agentrecord: reviewed_by is required")
	}
	switch {
	case c.DeadCredential && strings.TrimSpace(r.DeadCredentialFile) == "":
		return fmt.Errorf("keel/agentrecord: %s/%s records a dead-token home: pass --dead-credential <file>", cli, name)
	case !c.DeadCredential && r.DeadCredentialFile != "":
		return fmt.Errorf("keel/agentrecord: %s/%s takes no --dead-credential", cli, name)
	}
	if c.DerivedFrom != "" {
		return r.derive(c)
	}
	program := r.Bin
	if program == "" {
		program = cli
	}
	e, cleanup, err := r.prepare(c)
	if err != nil {
		return err
	}
	// The credential write-back runs on every path after prepare, before the
	// recording directory and its rotated credential are removed.
	defer func() {
		r.syncCredential(c, e)
		cleanup()
	}()

	version, err := r.version(ctx, program, e)
	if err != nil {
		return fmt.Errorf("keel/agentrecord: %s/%s: %w", cli, name, err)
	}
	var rec recording
	switch c.Kind {
	case KindRun:
		rec, err = r.run(ctx, program, c, e)
	case KindExchange:
		rec, err = r.exchange(ctx, program, c, e)
	case KindCommands:
		rec, err = r.commands(ctx, program, c, e)
	}
	if err != nil {
		return fmt.Errorf("keel/agentrecord: %s/%s: %w", cli, name, err)
	}

	literals := r.literals(e)
	s := NewSanitizer(cli, literals)
	sanitize := r.Sanitize
	if sanitize == nil {
		sanitize = (*Sanitizer).Sanitize
	}
	out := map[string][]byte{}
	for file, data := range rec.files {
		if file == "commands.jsonl" {
			if out[file], err = sanitizeCommands(s, sanitize, data); err != nil {
				return fmt.Errorf("keel/agentrecord: %s/%s: %w", cli, name, err)
			}
			continue
		}
		out[file] = sanitize(s, data)
	}
	// The recorder's own request lines are constants; keep them verbatim so a
	// replay pairs each request with its response. The second pass still
	// checks them.
	for _, step := range c.Steps {
		line := []byte(step.Line + "\n")
		out["rpc.jsonl"] = bytes.ReplaceAll(out["rpc.jsonl"], sanitize(s, line), line)
	}
	argv := make([]string, 0, len(rec.argv)+1)
	argv = append(argv, cli)
	for _, a := range rec.argv {
		argv = append(argv, s.Text(a))
	}
	m := Manifest{
		CLI: cli, CLIVersion: version, Case: name, Kind: c.Kind, RecordedAt: r.now().UTC().Format(time.RFC3339),
		Argv: argv, EnvProfile: e.profile, Source: "real run of the installed " + cli + " CLI on the operator box, through the recorder",
		RegenerationCommand: RegenerationCommand(cli, name), ReviewedBy: r.ReviewedBy,
	}
	return r.write(c, m, out, literals)
}

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Recorder) logger() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return logging.Discard()
}

func (r *Recorder) operatorHome() (string, error) {
	if r.CredentialHome != "" {
		return r.CredentialHome, nil
	}
	return os.UserHomeDir()
}

// prepare creates the empty work directory and the credential-only home,
// both outside any git work tree.
func (r *Recorder) prepare(c Case) (env, func(), error) {
	base, err := os.MkdirTemp("", "keel-agent-record-")
	if err != nil {
		return env{}, nil, fmt.Errorf("keel/agentrecord: create recording directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(base) }
	if base, err = filepath.EvalSymlinks(base); err != nil {
		cleanup()
		return env{}, nil, fmt.Errorf("keel/agentrecord: resolve recording directory: %w", err)
	}
	if repo := gitWorkTree(base); repo != "" {
		cleanup()
		return env{}, nil, fmt.Errorf("keel/agentrecord: recording directory %s is inside a git work tree; set TMPDIR outside it", base)
	}
	e := env{base: base, home: filepath.Join(base, "home"), work: filepath.Join(base, "work")}
	cred := credentialFiles[c.CLI]
	e.configHome = filepath.Join(e.home, cred.configDir)
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{e.work, e.configHome, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			cleanup()
			return env{}, nil, fmt.Errorf("keel/agentrecord: create %s: %w", dir, err)
		}
	}
	// The child's TMPDIR is inside the recording directory, so files a CLI
	// sandbox creates there are removed with it.
	e.vars = procexec.NewEnv().InheritProfiles().Set("HOME", e.home).Set("TMPDIR", tmp)
	e.profile = "base; HOME=<config_home>; TMPDIR=<tmp>/tmp"
	if cred.envVar != "" {
		e.vars.Set(cred.envVar, e.configHome)
		e.profile += "; " + cred.envVar + "=<config_home>/" + cred.configDir
	}
	if c.SignedOut {
		e.profile += "; signed out (no credential file)"
		return e, cleanup, nil
	}
	var data []byte
	if c.DeadCredential {
		e.profile += "; dead credential (--dead-credential)"
		if data, err = os.ReadFile(r.DeadCredentialFile); err != nil {
			cleanup()
			return env{}, nil, fmt.Errorf("keel/agentrecord: read the --dead-credential file: %w", err)
		}
	} else {
		opHome, err := r.operatorHome()
		if err != nil {
			cleanup()
			return env{}, nil, fmt.Errorf("keel/agentrecord: resolve operator home: %w", err)
		}
		if data, err = os.ReadFile(filepath.Join(opHome, cred.file)); err != nil {
			cleanup()
			return env{}, nil, fmt.Errorf("keel/agentrecord: %s is not logged in on this box: read credential file: %w", c.CLI, err)
		}
	}
	dst := filepath.Join(e.home, cred.file)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		cleanup()
		return env{}, nil, err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		cleanup()
		return env{}, nil, fmt.Errorf("keel/agentrecord: copy credential file: %w", err)
	}
	e.credential = data
	return e, cleanup, nil
}

// syncCredential writes a credential the CLI rotated during the recording
// back to the operator home, so a refresh-token rotation does not sign the
// operator out. It writes only when the CLI changed the copy and the
// operator file still holds the bytes that were copied: a newer operator
// credential (refreshed by the operator's own CLI during the recording) is
// never overwritten.
//
// A dead credential is never written back: it is not the operator's login.
func (r *Recorder) syncCredential(c Case, e env) {
	if c.SignedOut || c.DeadCredential || e.credential == nil {
		return
	}
	cred := credentialFiles[c.CLI]
	rotated, err := os.ReadFile(filepath.Join(e.home, cred.file))
	if err != nil || bytes.Equal(rotated, e.credential) {
		return
	}
	opHome, err := r.operatorHome()
	if err != nil {
		r.logger().Warn("rotated credential not written back: operator home unknown", "cli", c.CLI, "error", err)
		return
	}
	src := filepath.Join(opHome, cred.file)
	current, err := os.ReadFile(src)
	if err != nil {
		r.logger().Warn("rotated credential not written back: operator credential unreadable", "cli", c.CLI, "error", err)
		return
	}
	if !bytes.Equal(current, e.credential) {
		r.logger().Warn("rotated credential not written back: the operator credential changed during the recording; it is kept", "cli", c.CLI)
		return
	}
	tmp := src + ".keel-agent-record"
	if err := os.WriteFile(tmp, rotated, 0o600); err != nil {
		r.logger().Warn("rotated credential not written back", "cli", c.CLI, "error", err)
		return
	}
	if err := os.Rename(tmp, src); err != nil {
		_ = os.Remove(tmp)
		r.logger().Warn("rotated credential not written back", "cli", c.CLI, "error", err)
		return
	}
	r.logger().Info("credential rotated during the recording; written back to the operator home", "cli", c.CLI)
}

// gitWorkTree returns the first ancestor of dir that is a git work tree, or
// "". A .git file (linked worktree) or a .git directory holding HEAD counts;
// an empty .git directory, such as a sandbox mount target, does not.
func gitWorkTree(dir string) string {
	for d := dir; ; {
		dotGit := filepath.Join(d, ".git")
		if fi, err := os.Lstat(dotGit); err == nil {
			if !fi.IsDir() {
				return d
			}
			if _, err := os.Stat(filepath.Join(dotGit, "HEAD")); err == nil {
				return d
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// literals are the host-identity values of this recording.
func (r *Recorder) literals(e env) []Literal {
	var l []Literal
	for _, p := range []Literal{
		{Value: e.work, Placeholder: "<workdir>"}, {Value: e.configHome, Placeholder: "<config_home>"},
		{Value: e.home, Placeholder: "<config_home>"}, {Value: e.base, Placeholder: "<tmp>"},
		{Value: r.CredentialHome, Placeholder: "<home>"},
	} {
		l = appendPathLiteral(l, p.Value, p.Placeholder)
	}
	return append(l, hostIdentity()...)
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

func (r *Recorder) version(ctx context.Context, program string, e env) (string, error) {
	var out bytes.Buffer
	res, err := r.start(ctx, procexec.Request{Program: program, Args: []string{"--version"}, Dir: e.work, Env: e.vars, Stdout: &out, Stderr: io.Discard}, nil)
	if err != nil {
		return "", fmt.Errorf("read CLI version: %w", err)
	}
	v := versionPattern.FindString(out.String())
	if res.ExitCode != 0 || v == "" {
		return "", fmt.Errorf("read CLI version: exit %d, no version in the output", res.ExitCode)
	}
	return v, nil
}

func (r *Recorder) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return 4 * time.Minute
}

// start runs req to completion. A non-nil cancel receives the run's cancel
// function before the child starts.
func (r *Recorder) start(ctx context.Context, req procexec.Request, cancel *context.CancelFunc) (procexec.Result, error) {
	ctx, stop := context.WithTimeout(ctx, r.timeout())
	defer stop()
	if cancel != nil {
		*cancel = stop
	}
	req.Logger = r.logger()
	proc, err := procexec.Start(ctx, req)
	if err != nil {
		return procexec.Result{}, err
	}
	res, err := proc.Wait()
	// A non-zero exit or a cancel is recorded data, not a recorder failure.
	if err != nil && res.KillReason != procexec.KillReasonContextCancel && (res.KillReason != "" || res.ExitCode < 0) {
		return res, err
	}
	return res, nil
}

// watchWriter buffers a stream and reports each complete line to onLine.
type watchWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	pending []byte
	onLine  func(line []byte)
}

func (w *watchWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			break
		}
		line := append([]byte(nil), w.pending[:i]...)
		w.pending = w.pending[i+1:]
		if w.onLine != nil {
			w.onLine(line)
		}
	}
	return len(p), nil
}

func (w *watchWriter) bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf.Bytes()...)
}

func (r *Recorder) run(ctx context.Context, program string, c Case, e env) (recording, error) {
	var stop context.CancelFunc
	var once sync.Once
	var fired atomic.Bool
	stdout := &watchWriter{}
	if c.Interrupt != nil {
		stdout.onLine = func(line []byte) {
			for _, t := range c.Interrupt.Trigger {
				if !bytes.Contains(line, []byte(t)) {
					return
				}
			}
			once.Do(func() {
				fired.Store(true)
				r.logger().Info("tool in flight; interrupting", "cli", c.CLI, "case", c.Name, "signal", c.Interrupt.Signal.String())
				time.AfterFunc(c.Interrupt.Delay, func() { stop() })
			})
		}
	}
	var stderr bytes.Buffer
	req := procexec.Request{Program: program, Args: c.Args, Dir: e.work, Env: e.vars, Stdout: stdout, Stderr: &stderr}
	if len(c.Stdin) > 0 {
		req.Stdin = strings.NewReader(strings.Join(c.Stdin, "\n") + "\n")
	}
	if c.Interrupt != nil {
		req.Cancel = &procexec.CancelPolicy{Signal: c.Interrupt.Signal, Grace: 30 * time.Second}
	}
	res, err := r.start(ctx, req, &stop)
	if err != nil {
		return recording{}, err
	}
	if c.Interrupt != nil {
		if !fired.Load() || res.KillReason != procexec.KillReasonContextCancel {
			return recording{}, errors.New("the run ended before a tool was in flight; no interrupt was sent")
		}
	} else if res.KillReason == procexec.KillReasonContextCancel {
		return recording{}, fmt.Errorf("the run did not finish within %s", r.timeout())
	}
	return recording{
		files: map[string][]byte{
			"stdout.jsonl": stdout.bytes(),
			"stderr.txt":   stderr.Bytes(),
			"exit.txt":     []byte(strconv.Itoa(res.ExitCode) + "\n"),
		},
		argv: c.Args,
	}, nil
}

// exchange drives one stdio JSON-RPC or control-protocol session. The
// child's stdin is an OS pipe, so keel/exec runs no copy goroutine and the
// run ends when the child exits. The recorder keeps the read end open until
// then, so a request write never blocks on a child that has not read yet,
// and closes it when the child exits, so a later request write fails instead
// of blocking.
func (r *Recorder) exchange(ctx context.Context, program string, c Case, e env) (recording, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var mu sync.Mutex
	var transcript bytes.Buffer
	responses := make(chan string, 64)
	stepsDone := make(chan struct{})
	stdout := &watchWriter{onLine: func(line []byte) {
		mu.Lock()
		transcript.Write(line)
		transcript.WriteByte('\n')
		mu.Unlock()
		if id := responseID(line); id != "" {
			select {
			case responses <- id:
			case <-stepsDone:
			}
		}
	}}
	inR, inW, err := os.Pipe()
	if err != nil {
		return recording{}, fmt.Errorf("create stdin pipe: %w", err)
	}
	defer func() { _ = inW.Close() }()
	done := make(chan struct{})
	var res procexec.Result
	var runErr error
	go func() {
		defer close(done)
		res, runErr = r.start(ctx, procexec.Request{Program: program, Args: c.Args, Dir: e.work, Env: e.vars, Stdin: inR, Stdout: stdout, Stderr: io.Discard}, nil)
	}()
	go func() {
		<-done
		_ = inR.Close()
	}()
	var stepErr error
	for _, step := range c.Steps {
		mu.Lock()
		transcript.WriteString(step.Line)
		transcript.WriteByte('\n')
		mu.Unlock()
		if _, err := io.WriteString(inW, step.Line+"\n"); err != nil {
			stepErr = fmt.Errorf("write request: %w", err)
			break
		}
		if step.AwaitID == "" {
			continue
		}
		if err := awaitResponse(responses, step.AwaitID, done); err != nil {
			stepErr = err
			break
		}
	}
	close(stepsDone)
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		stop()
		<-done
	}
	if stepErr != nil {
		return recording{}, stepErr
	}
	if runErr != nil {
		return recording{}, runErr
	}
	r.logger().Info("exchange finished", "cli", c.CLI, "case", c.Name, "exit_code", res.ExitCode)
	mu.Lock()
	defer mu.Unlock()
	return recording{files: map[string][]byte{"rpc.jsonl": append([]byte(nil), transcript.Bytes()...)}, argv: c.Args}, nil
}

func awaitResponse(responses <-chan string, id string, done <-chan struct{}) error {
	timeout := time.After(90 * time.Second)
	for {
		select {
		case got := <-responses:
			if got == id {
				return nil
			}
		case <-done:
			// The run ends only after the stdout copy has queued every
			// response, so a CLI that answered and then exited has its id
			// in responses. Drain it before reporting the exit.
			for {
				select {
				case got := <-responses:
					if got == id {
						return nil
					}
				default:
					return fmt.Errorf("the CLI exited before the response to request %s", id)
				}
			}
		case <-timeout:
			return fmt.Errorf("no response to request %s within 90s", id)
		}
	}
}

// responseID returns the id of a JSON-RPC response or the request_id of a
// claude control_response, else "".
func responseID(line []byte) string {
	var m struct {
		ID       json.RawMessage `json:"id"`
		Method   string          `json:"method"`
		Type     string          `json:"type"`
		Response struct {
			RequestID string `json:"request_id"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	if m.Type == "control_response" {
		return m.Response.RequestID
	}
	if len(m.ID) > 0 && m.Method == "" {
		return strings.Trim(string(m.ID), `"`)
	}
	return ""
}

// commandLine is one line of commands.jsonl.
type commandLine struct {
	Argv   []string `json:"argv"`
	Stdout string   `json:"stdout"`
	Stderr string   `json:"stderr"`
	Exit   int      `json:"exit"`
}

func (r *Recorder) commands(ctx context.Context, program string, c Case, e env) (recording, error) {
	var lines []commandLine
	var argv []string
	for _, args := range c.Commands {
		var stdout, stderr bytes.Buffer
		res, err := r.start(ctx, procexec.Request{Program: program, Args: args, Dir: e.work, Env: e.vars, Stdout: &stdout, Stderr: &stderr}, nil)
		if err != nil {
			return recording{}, err
		}
		if res.KillReason == procexec.KillReasonContextCancel {
			return recording{}, fmt.Errorf("command %v did not finish within %s", args, r.timeout())
		}
		lines = append(lines, commandLine{Argv: append([]string{c.CLI}, args...), Stdout: stdout.String(), Stderr: stderr.String(), Exit: res.ExitCode})
		argv = append(argv, strings.Join(args, " "))
	}
	return recording{files: map[string][]byte{"commands.jsonl": encodeCommands(lines)}, argv: argv}, nil
}

// sanitizeCommands sanitizes each command line field-wise: argv by the text
// rules (the recorder's own constants), stdout and stderr as recorded files.
func sanitizeCommands(s *Sanitizer, sanitize func(*Sanitizer, []byte) []byte, data []byte) ([]byte, error) {
	var lines []commandLine
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var l commandLine
		if err := dec.Decode(&l); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode commands.jsonl: %w", err)
		}
		for i, a := range l.Argv {
			l.Argv[i] = s.Text(a)
		}
		l.Stdout = string(sanitize(s, []byte(l.Stdout)))
		l.Stderr = string(sanitize(s, []byte(l.Stderr)))
		lines = append(lines, l)
	}
	return encodeCommands(lines), nil
}

func encodeCommands(lines []commandLine) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	for _, l := range lines {
		_ = enc.Encode(l)
	}
	return out.Bytes()
}

// write runs the second pass over every file and, when it is clean, replaces
// the case directory. On any finding nothing is written.
func (r *Recorder) write(c Case, m Manifest, files map[string][]byte, literals []Literal) error {
	var manifest bytes.Buffer
	enc := json.NewEncoder(&manifest)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return err
	}
	files["manifest.json"] = manifest.Bytes()
	kinds := map[string]bool{}
	for _, data := range files {
		for _, k := range Findings(data, literals) {
			kinds[k] = true
		}
	}
	if len(kinds) > 0 {
		names := make([]string, 0, len(kinds))
		for k := range kinds {
			names = append(names, k)
		}
		sort.Strings(names)
		return fmt.Errorf("keel/agentrecord: %s/%s: the second pass found %s after sanitizing; nothing written", c.CLI, c.Name, strings.Join(names, ", "))
	}
	parent := filepath.Join(r.Root, filepath.FromSlash(RecordedDir), c.CLI)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("keel/agentrecord: create %s: %w", parent, err)
	}
	staging, err := os.MkdirTemp(parent, "."+c.Name+".staging-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(staging, name), data, 0o644); err != nil {
			return fmt.Errorf("keel/agentrecord: write %s: %w", name, err)
		}
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(parent, c.Name)
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("keel/agentrecord: replace %s: %w", dst, err)
	}
	if err := os.Rename(staging, dst); err != nil {
		return fmt.Errorf("keel/agentrecord: replace %s: %w", dst, err)
	}
	r.logger().Info("case recorded", "cli", c.CLI, "case", c.Name, "dir", filepath.ToSlash(filepath.Join(RecordedDir, c.CLI, c.Name)), "source", m.Source)
	return nil
}
