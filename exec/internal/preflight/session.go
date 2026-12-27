package preflight

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	logging "github.com/david-aggeler/keel/log"
)

// maxSessionBytes bounds the stdout a session buffers. A control-protocol
// answer is a few hundred KiB at most; more is a misbehaving child.
const maxSessionBytes = 16 << 20

// closeGrace is how long a session waits for the child to exit by itself
// after its stdin closed, before it cancels the child.
var closeGrace = 2 * time.Second

// ErrSessionOverflow ends a session whose stdout exceeds the buffer bound.
var ErrSessionOverflow = errors.New("keel/exec: preflight session output exceeds 16 MiB")

// Session is one line-oriented stdio exchange with a child: requests go to
// its stdin, one JSON line at a time, and its stdout is read line by line.
//
// DHF-REQ: keel/requirement-235
type Session struct {
	proc   *procexec.Process
	cancel context.CancelFunc
	stdin  *os.File
	stderr *procexec.Capture
	start  time.Time
	done   chan struct{}
	result procexec.Result
	err    error

	mu     sync.Mutex
	lines  [][]byte
	notify chan struct{}
	eof    bool
	size   int
	tail   []byte
}

// StartSession starts req as a session. It sets Stdin, Stdout and Stderr of
// req itself; the caller sets Program, Args, Dir, Env and Logger.
//
// DHF-REQ: keel/requirement-235
func StartSession(ctx context.Context, req procexec.Request) (*Session, error) {
	ctx, cancel := context.WithCancel(ctx)
	// An *os.File stdin goes to the child directly, with no copy goroutine,
	// so a child that exits early is reaped without waiting for this side
	// to close its end.
	pr, pw, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	s := &Session{cancel: cancel, stdin: pw, stderr: procexec.NewCapture(64 << 10), notify: make(chan struct{}, 1), start: time.Now(), done: make(chan struct{})}
	req.Stdin = pr
	req.Stdout = (*sessionWriter)(s)
	req.Stderr = s.stderr
	proc, err := procexec.Start(ctx, req)
	_ = pr.Close()
	if err != nil {
		cancel()
		_ = pw.Close()
		return nil, err
	}
	s.proc = proc
	go func() {
		s.result, s.err = proc.Wait()
		s.markEOF()
		close(s.done)
	}()
	return s, nil
}

type sessionWriter Session

func (w *sessionWriter) Write(p []byte) (int, error) {
	s := (*Session)(w)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.size += len(p)
	if s.size > maxSessionBytes {
		return 0, ErrSessionOverflow
	}
	// Only the new chunk is scanned; the partial line grows by amortized
	// append, so a long line costs linear time.
	for rest := p; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			s.tail = append(s.tail, rest...)
			break
		}
		s.tail = append(s.tail, rest[:i]...)
		if line := bytes.TrimSpace(s.tail); len(line) > 0 {
			s.lines = append(s.lines, append([]byte(nil), line...))
		}
		s.tail = s.tail[:0]
		rest = rest[i+1:]
	}
	s.signal()
	return len(p), nil
}

func (s *Session) signal() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Send writes v as one JSON line to the child's stdin.
func (s *Session) Send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.stdin.Write(append(data, '\n'))
	return err
}

// Next returns the next non-blank stdout line. It returns io.EOF when the
// child's stdout ended, and ctx.Err() when ctx ends first.
func (s *Session) Next(ctx context.Context) ([]byte, error) {
	for {
		s.mu.Lock()
		if len(s.lines) > 0 {
			line := s.lines[0]
			s.lines = s.lines[1:]
			s.mu.Unlock()
			return line, nil
		}
		if s.eof {
			s.mu.Unlock()
			return nil, io.EOF
		}
		s.mu.Unlock()
		select {
		case <-s.notify:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Wait closes the child's stdin and waits for it to exit. A child that is
// still running after the close grace is canceled.
func (s *Session) Wait() (procexec.Result, error) {
	_ = s.stdin.Close()
	timer := time.AfterFunc(closeGrace, s.cancel)
	defer timer.Stop()
	<-s.done
	s.cancel()
	return s.result, s.err
}

func (s *Session) markEOF() {
	s.mu.Lock()
	if line := bytes.TrimSpace(s.tail); len(line) > 0 {
		s.lines = append(s.lines, append([]byte(nil), line...))
	}
	s.tail = nil
	s.eof = true
	s.mu.Unlock()
	s.signal()
}

// Ended classifies a session whose child stopped answering: it waits for
// the child, then a non-zero exit is the reason exit (with the redacted
// stderr), anything else unknown_shape. A deadline or a cancel is mapped by
// Attempt.Fail, which overrides the reason.
//
// DHF-REQ: keel/requirement-235
func (s *Session) Ended(detail string) *Fail {
	res, err := s.Wait()
	if res.ExitCode != 0 || err != nil {
		if stderr := s.Stderr(); stderr != "" {
			detail += " — stderr: " + stderr
		}
		return NewFail(procexec.PreflightFailureReasonExit, fmt.Sprintf("%s (exit %d)", detail, res.ExitCode))
	}
	return NewFail(procexec.PreflightFailureReasonUnknownShape, detail)
}

// Await returns the next stdout line for a request. The end of stdout is
// classified by Ended; the end of ctx is reason timeout.
func (s *Session) Await(ctx context.Context, what string) ([]byte, error) {
	line, err := s.Next(ctx)
	if err == nil {
		return line, nil
	}
	if errors.Is(err, io.EOF) {
		return nil, s.Ended("the CLI closed stdout before answering " + what)
	}
	return nil, NewFail(procexec.PreflightFailureReasonTimeout, fmt.Sprintf("waiting for %s: %v", what, err))
}

// Stderr returns the trimmed, redacted stderr of the child so far.
func (s *Session) Stderr() string {
	return s.Redact(strings.TrimSpace(s.stderr.String()))
}

// Redact masks registered secrets and every email address in text.
func (s *Session) Redact(text string) string {
	return ScrubEmail(s.proc.RedactString(text))
}

// Elapsed is the time since the session started.
func (s *Session) Elapsed() time.Duration { return time.Since(s.start) }

var emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,24}`)

// ScrubEmail replaces every email address in text with [REDACTED:email].
//
// DHF-REQ: keel/requirement-235 (keel/ac-1139)
func ScrubEmail(text string) string {
	return emailPattern.ReplaceAllString(text, "[REDACTED:email]")
}

var versionPattern = regexp.MustCompile(`[0-9]+\.[0-9]+(?:\.[0-9]+)*`)

// Version runs `<bin> --version` with env, dir and logger, and returns the
// first dotted version number it printed. An error leaves the version empty.
//
// DHF-REQ: keel/requirement-235
func Version(ctx context.Context, bin, dir string, env *procexec.Env, logger procexec.Logger) (string, error) {
	if logsink.Absent(logger) {
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}
	out := procexec.NewCapture(64 << 10)
	proc, err := procexec.Start(ctx, procexec.Request{
		Program: bin, Args: []string{"--version"}, Dir: dir, Env: env,
		Stdout: out, Stderr: io.Discard, Logger: logger, MaxOutputBytes: 128 << 10,
	})
	if err != nil {
		return "", err
	}
	if _, err := proc.Wait(); err != nil {
		return "", err
	}
	v := versionPattern.FindString(out.String())
	if v == "" {
		return "", errors.New("keel/exec: --version printed no version")
	}
	return v, nil
}
