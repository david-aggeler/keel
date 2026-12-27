//go:build unix

package agy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/internal/permgate"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

func startSession(t *testing.T, bin string) *agy.Session {
	t.Helper()
	s, err := agy.StartSession(context.Background(), agy.SessionRequest{Mode: agy.ModeAcceptEdits, Bin: bin})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	t.Cleanup(func() { s.Cancel(); _, _ = s.Close() })
	return s
}

func send(t *testing.T, s *agy.Session, prompt string) (agy.TurnResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.Send(ctx, prompt)
}

// Two Sends: the stub reads exactly two user lines, argv has stream-json
// input and no -p, and each Send returns its own result.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1126)
func TestSessionSendWritesOneLinePerTurn(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "first", 10, 1, 1, "")),
		emit(sessionResult("SUCCESS", "second", 20, 2, 2, "")),
	}})
	s := startSession(t, stub.bin)
	tr1, err := send(t, s, "a")
	if err != nil {
		t.Fatalf("Send a: %v", err)
	}
	tr2, err := send(t, s, "b")
	if err != nil {
		t.Fatalf("Send b: %v", err)
	}
	if tr1.Text != "first" || tr2.Text != "second" || tr1.Status != agy.StatusSuccess {
		t.Fatalf("turns = %+v, %+v; want first and second", tr1, tr2)
	}
	want := []string{`{"event":"user","message":{"content":"a"}}`, `{"event":"user","message":{"content":"b"}}`}
	if got := stub.lines(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("stdin lines = %q, want %q", got, want)
	}
	argv := stub.argv(t)
	if !containsSeq(argv, "--input-format", "stream-json") || !containsSeq(argv, "--output-format", "stream-json") ||
		!contains(argv, "--disable-slash-commands") || !containsSeq(argv, "--mode", "accept-edits") || contains(argv, "-p") {
		t.Fatalf("argv = %q", argv)
	}
	if s.ConversationID() != "conv-s" {
		t.Errorf("ConversationID = %q, want conv-s", s.ConversationID())
	}
}

// An empty prompt is refused without a stdin write.
//
// DHF-TEST: keel/requirement-234
func TestSessionSendRefusesEmptyPrompt(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{})
	s := startSession(t, stub.bin)
	if _, err := send(t, s, ""); err == nil || !strings.Contains(err.Error(), "prompt is empty") || errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("err = %v, want the keel/exec/agy: prompt is empty refusal on an open session", err)
	}
	if _, err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if n := len(stub.lines(t)); n != 0 {
		t.Fatalf("stub read %d lines, want 0", n)
	}
}

// A second Send while the first turn has no result is refused at once and
// writes nothing.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1127)
func TestSessionRefusesConcurrentSend(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		readyStep + "\nwhile [ ! -e \"$dir/release\" ]; do sleep 0.01; done\n" + emit(sessionResult("SUCCESS", "one", 1, 1, 1, "")),
	}})
	ready := stub.makeReady(t)
	s := startSession(t, stub.bin)
	type outcome struct {
		tr  agy.TurnResult
		err error
	}
	first := make(chan outcome, 1)
	go func() {
		tr, err := send(t, s, "one")
		first <- outcome{tr, err}
	}()
	waitReady(t, ready)
	began := time.Now()
	if _, err := send(t, s, "two"); err == nil || !strings.Contains(err.Error(), "outstanding") {
		t.Fatalf("second Send err = %v, want a refusal naming the outstanding turn", err)
	}
	if elapsed := time.Since(began); elapsed > time.Second {
		t.Errorf("second Send took %s, want an immediate refusal", elapsed)
	}
	if err := os.WriteFile(filepath.Join(stub.dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := <-first
	if got.err != nil || got.tr.Text != "one" {
		t.Fatalf("first Send = %+v, %v", got.tr, got.err)
	}
	if n := len(stub.lines(t)); n != 1 {
		t.Fatalf("stub read %d lines, want 1", n)
	}
}

// A turn with a new denied action fails; the next turn, whose cumulative
// denials did not grow, succeeds.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1128)
func TestSessionNewDenialFailsTurnOnly(t *testing.T) {
	denied := `,"denied_actions":[{"action":"command","display_name":"Bash"}]`
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "", 10, 1, 1, denied)),
		emit(sessionResult("SUCCESS", "ok", 20, 2, 2, denied)),
	}})
	s := startSession(t, stub.bin)
	tr1, err := send(t, s, "one")
	if err == nil || len(tr1.NewDenials) != 1 || tr1.NewDenials[0] != (agy.Denial{Action: "command", DisplayName: "Bash"}) {
		t.Fatalf("turn 1 = %+v, %v; want an error with one new denial", tr1, err)
	}
	if tr1.SessionEnded {
		t.Fatal("turn 1 ended the session")
	}
	tr2, err := send(t, s, "two")
	if err != nil || len(tr2.NewDenials) != 0 {
		t.Fatalf("turn 2 = %+v, %v; want success with no new denial", tr2, err)
	}
}

// The recorded multi-turn s09 shape: turn 1 SUCCESS ok, turn 2 ERROR that
// repeats the turn-1 response and usage. Turn 2 ends the session; the third
// Send writes nothing and returns ErrSessionClosed.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1129)
func TestSessionErrorResultEndsSession(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "ok", 100, 1, 1, "")),
		emit(sessionResult("ERROR", "ok", 100, 1, 1, `,"error":"invalid input line"`)),
	}, exit: 1})
	s := startSession(t, stub.bin)
	if _, err := send(t, s, "one"); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	tr2, err := send(t, s, "two")
	if err == nil || !tr2.SessionEnded || tr2.Text != "" || tr2.StructuredOutput != nil || tr2.UsageDelta != (agy.Usage{}) {
		t.Fatalf("turn 2 = %+v, %v; want an ended session with empty Text and zero UsageDelta", tr2, err)
	}
	if tr2.Status != agy.StatusError {
		t.Errorf("turn 2 Status = %s, want ERROR", tr2.Status)
	}
	if _, err := send(t, s, "three"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("third Send err = %v, want agy.ErrSessionClosed", err)
	}
	if n := len(stub.lines(t)); n != 2 {
		t.Fatalf("stub read %d lines, want 2", n)
	}
}

// Cumulative usage 100 then 250 and num_turns 1 then 3 give deltas 100, 150
// and 1, 2; duration 1.5 s then 4 s gives 1.5 s and 2.5 s.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1130)
func TestSessionDeltasFromCumulativeCounters(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "a", 100, 1, 1.5, "")),
		emit(sessionResult("SUCCESS", "b", 250, 3, 4, "")),
	}})
	s := startSession(t, stub.bin)
	tr1, err := send(t, s, "one")
	if err != nil {
		t.Fatal(err)
	}
	tr2, err := send(t, s, "two")
	if err != nil {
		t.Fatal(err)
	}
	if tr1.UsageDelta.InputTokens != 100 || tr2.UsageDelta.InputTokens != 150 {
		t.Errorf("UsageDelta input = %d, %d; want 100, 150", tr1.UsageDelta.InputTokens, tr2.UsageDelta.InputTokens)
	}
	if tr1.TurnsDelta != 1 || tr2.TurnsDelta != 2 {
		t.Errorf("TurnsDelta = %d, %d; want 1, 2", tr1.TurnsDelta, tr2.TurnsDelta)
	}
	if tr1.DurationDelta != 1500*time.Millisecond || tr2.DurationDelta != 2500*time.Millisecond {
		t.Errorf("DurationDelta = %s, %s; want 1.5s, 2.5s", tr1.DurationDelta, tr2.DurationDelta)
	}
	if tr2.Usage.InputTokens != 250 {
		t.Errorf("turn 2 Usage input = %d, want the cumulative 250", tr2.Usage.InputTokens)
	}
}

// After two SUCCESS turns Close closes stdin; the stub sees EOF and exits 0.
// No TurnResult field carries an exit code.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1131)
func TestSessionCloseReturnsExitCode(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "a", 1, 1, 1, "")),
		emit(sessionResult("SUCCESS", "b", 2, 2, 2, "")),
	}})
	s := startSession(t, stub.bin)
	for _, p := range []string{"one", "two"} {
		if _, err := send(t, s, p); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Close()
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if res.Process.ExitCode != 0 || res.UnexpectedResult != nil {
		t.Fatalf("SessionResult = %+v, want exit 0 and no unexpected result", res)
	}
	if stub.read(t, "eof") != "eof\n" {
		t.Fatal("stub saw no stdin EOF")
	}
	typ := reflect.TypeOf(agy.TurnResult{})
	for i := 0; i < typ.NumField(); i++ {
		if name := typ.Field(i).Name; strings.Contains(strings.ToLower(name), "exit") || typ.Field(i).Type == reflect.TypeOf(procexec.Result{}) {
			t.Errorf("TurnResult has field %s; a turn never carries the exit code", name)
		}
	}
	again, err := s.Close()
	if err != nil || again.Process.ExitCode != 0 {
		t.Errorf("second Close = %+v, %v; want the stored result", again, err)
	}
}

// A result with no turn outstanding is recorded as UnexpectedResult; the
// stub then exits 1 and Close fails.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1132)
func TestSessionUnexpectedResult(t *testing.T) {
	extra := sessionResult("ERROR", "", 0, 1, 1, `,"error":"interrupted","finished_reason":"interrupted"`)
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "only", 1, 1, 1, "")) + "\n" + emit(extra),
	}, exit: 1})
	s := startSession(t, stub.bin)
	tr, err := send(t, s, "one")
	if err != nil || tr.Text != "only" {
		t.Fatalf("turn = %+v, %v", tr, err)
	}
	res, err := s.Close()
	if err == nil {
		t.Fatal("Close returned nil error for exit 1")
	}
	if res.Process.ExitCode != 1 || res.UnexpectedResult == nil || string(res.UnexpectedResult.Raw) != extra {
		t.Fatalf("SessionResult = %+v, want exit 1 and the unsolicited result", res)
	}
	if tr.Text != "only" || tr.Status != agy.StatusSuccess {
		t.Errorf("returned TurnResult changed: %+v", tr)
	}
}

// A print_timeout turn reports SUCCESS with finished_reason print_timeout:
// the turn fails and the session stays open.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1175)
func TestSessionPrintTimeoutFailsTurnOnly(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "partial", 10, 1, 1, `,"finished_reason":"print_timeout"`)),
		emit(sessionResult("SUCCESS", "done", 20, 2, 2, "")),
	}})
	s := startSession(t, stub.bin)
	tr1, err := send(t, s, "one")
	if err == nil || tr1.FinishedReason != "print_timeout" || tr1.SessionEnded {
		t.Fatalf("turn 1 = %+v, %v; want an error, print_timeout, session open", tr1, err)
	}
	if !strings.Contains(err.Error(), "print_timeout") {
		t.Errorf("err = %v, want it to name print_timeout", err)
	}
	if _, err := send(t, s, "two"); err != nil {
		t.Fatalf("turn 2: %v", err)
	}
}

// A new two-turn session: turn 1 deltas equal the reported counters, turn 2
// deltas are the differences. SessionRequest has no ConversationID field.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1176)
func TestSessionFirstTurnDeltasFromZero(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "a", 40, 1, 1, "")),
		emit(sessionResult("SUCCESS", "b", 90, 2, 2, "")),
	}})
	s := startSession(t, stub.bin)
	tr1, err := send(t, s, "one")
	if err != nil {
		t.Fatal(err)
	}
	tr2, err := send(t, s, "two")
	if err != nil {
		t.Fatal(err)
	}
	if tr1.TurnsDelta != 1 || tr1.UsageDelta != (agy.Usage{InputTokens: 40, OutputTokens: 1, TotalTokens: 41}) {
		t.Errorf("turn 1 deltas = %d, %+v", tr1.TurnsDelta, tr1.UsageDelta)
	}
	if tr2.TurnsDelta != 1 || tr2.UsageDelta != (agy.Usage{InputTokens: 50, TotalTokens: 50}) {
		t.Errorf("turn 2 deltas = %d, %+v", tr2.TurnsDelta, tr2.UsageDelta)
	}
	typ := reflect.TypeOf(agy.SessionRequest{})
	for i := 0; i < typ.NumField(); i++ {
		if name := strings.ToLower(typ.Field(i).Name); strings.Contains(name, "conversation") || strings.Contains(name, "resume") {
			t.Errorf("SessionRequest has field %s; resume is parked", typ.Field(i).Name)
		}
	}
}

// Cancel while Send waits: SIGTERM reaches the stub, the Send fails with
// ErrSessionClosed, and a later Send writes nothing.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionCancelDuringSend(t *testing.T) {
	interrupted := sessionResult("ERROR", "", 0, 1, 1, `,"error":"interrupted","finished_reason":"interrupted"`)
	stub := writeSessionStub(t, sessionScript{
		turns: []string{readyStep + "\n" + hangStep},
		trap:  emit(interrupted) + "; exit 1",
	})
	ready := stub.makeReady(t)
	s := startSession(t, stub.bin)
	done := make(chan error, 1)
	go func() {
		_, err := send(t, s, "one")
		done <- err
	}()
	waitReady(t, ready)
	s.Cancel()
	if err := <-done; !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("Send err = %v, want agy.ErrSessionClosed", err)
	}
	if _, err := send(t, s, "two"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("later Send err = %v, want agy.ErrSessionClosed", err)
	}
	res, _ := s.Close()
	if !stub.pidGone(t) {
		t.Fatal("stub process remains after Cancel and Close")
	}
	if stub.read(t, "signals") != "SIGTERM\n" {
		t.Fatalf("stub signals = %q, want SIGTERM", stub.read(t, "signals"))
	}
	if n := len(stub.lines(t)); n != 1 {
		t.Fatalf("stub read %d lines, want 1", n)
	}
	if res.UnexpectedResult == nil || string(res.UnexpectedResult.Raw) != interrupted {
		t.Errorf("UnexpectedResult = %+v, want the interrupted result agy wrote on SIGTERM", res.UnexpectedResult)
	}
}

// A Send whose ctx deadline passes cancels the session. The stub signals
// readiness before it reads stdin; the 200 ms deadline starts after that.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionSendDeadlineCancelsSession(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{
		atStart: readyStep,
		turns:   []string{hangStep},
		trap:    "exit 1",
	})
	ready := stub.makeReady(t)
	s := startSession(t, stub.bin)
	waitReady(t, ready)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := s.Send(ctx, "one"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send err = %v, want context.DeadlineExceeded", err)
	}
	if _, err := send(t, s, "two"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("later Send err = %v, want agy.ErrSessionClosed", err)
	}
	_, _ = s.Close()
	if stub.read(t, "signals") != "SIGTERM\n" {
		t.Fatalf("stub signals = %q, want SIGTERM", stub.read(t, "signals"))
	}
}

// stdout closes and the stub exits 1 before the turn's result: Send names
// the missing result and the session is ended.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionEOFBeforeResult(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		`printf '%s\n' '{"event":"init","conversation_id":"c"}'; exec >&-; exit 1`,
	}})
	s := startSession(t, stub.bin)
	_, err := send(t, s, "one")
	if err == nil || !strings.Contains(err.Error(), "no result event") || !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("Send err = %v, want an error naming the missing result", err)
	}
	if _, err := send(t, s, "two"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("later Send err = %v, want agy.ErrSessionClosed", err)
	}
	res, err := s.Close()
	if err == nil || res.Process.ExitCode != 1 {
		t.Fatalf("Close = %+v, %v; want exit 1 and an error", res, err)
	}
}

// StartSession runs Preflight: a signed-out agy is refused with
// exec.ErrAuthFailed and no session start.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1178)
func TestStartSessionRefusesSignedOut(t *testing.T) {
	pre := commandsStub(t, "auth_failure")
	stub := writeSessionStub(t, sessionScript{pre: &pre})
	_, err := agy.StartSession(context.Background(), agy.SessionRequest{Mode: agy.ModeAcceptEdits, Bin: stub.bin})
	if !errors.Is(err, procexec.ErrAuthFailed) {
		t.Fatalf("err = %v, want exec.ErrAuthFailed", err)
	}
	if n := stub.starts(t); n != 0 {
		t.Fatalf("session started %d times, want 0", n)
	}
	for _, a := range strings.Split(stub.read(t, "invocations"), "\n") {
		if strings.Contains(a, "--input-format") {
			t.Fatalf("stub recorded a session start: %q", a)
		}
	}
}

// An empty Mode is refused before any process starts.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1178)
func TestStartSessionRefusesEmptyMode(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{})
	_, err := agy.StartSession(context.Background(), agy.SessionRequest{Bin: stub.bin})
	if err == nil || !strings.HasPrefix(err.Error(), "keel/exec/agy:") || !strings.Contains(err.Error(), "Mode") {
		t.Fatalf("err = %v, want a keel/exec/agy: error naming Mode", err)
	}
	if n := stub.invocations(t); n != 0 {
		t.Fatalf("stub ran %d times, want 0", n)
	}
}

// ModeBypass with the gate off is refused with ErrModeNotVerified and no
// start; with the gate on the session argv carries the bypass mapping.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1178)
func TestStartSessionBypassGate(t *testing.T) {
	t.Run("gate not enabled", func(t *testing.T) {
		defer permgate.Set(permgate.AgyBypass, false)()
		stub := writeSessionStub(t, sessionScript{})
		_, err := agy.StartSession(context.Background(), agy.SessionRequest{Mode: agy.ModeBypass, Bin: stub.bin})
		if !errors.Is(err, agy.ErrModeNotVerified) {
			t.Fatalf("err = %v, want agy.ErrModeNotVerified", err)
		}
		if n := stub.starts(t); n != 0 {
			t.Fatalf("session started %d times, want 0", n)
		}
	})
	t.Run("gate enabled", func(t *testing.T) {
		defer permgate.Set(permgate.AgyBypass, true)()
		stub := writeSessionStub(t, sessionScript{})
		s, err := agy.StartSession(context.Background(), agy.SessionRequest{Mode: agy.ModeBypass, Bin: stub.bin})
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		if _, err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if argv := stub.argv(t); !containsSeq(argv, "--mode", "auto", "--dangerously-skip-permissions") {
			t.Fatalf("argv = %q, want --mode auto --dangerously-skip-permissions", argv)
		}
	})
}

// The optional fields map to their flags, as in Run.
//
// DHF-TEST: keel/requirement-234
func TestStartSessionOptionalArgs(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{})
	s, err := agy.StartSession(context.Background(), agy.SessionRequest{
		Mode: agy.ModeAuto, Bin: stub.bin, Model: "gemini-4-hydrogen-low", Effort: "low", JSONSchema: `{"type":"object"}`, AllowedTools: []string{"read_file"},
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if _, err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	argv := stub.argv(t)
	for _, seq := range [][]string{{"--model", "gemini-4-hydrogen-low"}, {"--effort", "low"}, {"--json-schema", `{"type":"object"}`}, {"--settings", `{"permissions":{"allow":["read_file"]}}`}} {
		if !containsSeq(argv, seq...) {
			t.Errorf("argv %q lacks %q", argv, seq)
		}
	}
}

// The recorded agy 1.6.4 session (testdata/recorded/agy/session): turn 1
// SUCCESS "OK\n"; turn 2 SUCCESS with one denied Bash action, which fails
// the turn and leaves the session open. Expected values are read off the
// recording by hand.
//
// DHF-TEST: keel/requirement-234, keel/requirement-238 (keel/ac-1187)
func TestReplay_Session(t *testing.T) {
	caseDir := recordedCase(t, "session")
	data, err := os.ReadFile(filepath.Join(caseDir, "stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Split the recording after the first result: turn 1 replays the lines
	// up to it, turn 2 the rest.
	all := strings.SplitAfter(strings.TrimSuffix(string(data), "\n"), "\n")
	cut := -1
	for i, line := range all {
		if strings.HasPrefix(line, `{"event":"result"`) {
			cut = i + 1
			break
		}
	}
	if cut < 0 || cut == len(all) {
		t.Fatalf("recording has no first-turn result followed by a second turn")
	}
	dir := t.TempDir()
	turn1, turn2 := filepath.Join(dir, "turn1"), filepath.Join(dir, "turn2")
	if err := os.WriteFile(turn1, []byte(strings.Join(all[:cut], "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(turn2, []byte(strings.Join(all[cut:], "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := writeSessionStub(t, sessionScript{turns: []string{
		"cat " + preflightstub.Quote(turn1),
		"cat " + preflightstub.Quote(turn2) + "\ncat " + preflightstub.Quote(filepath.Join(caseDir, "stderr.txt")) + " >&2",
	}})
	s := startSession(t, stub.bin)
	tr1, err := send(t, s, "Reply with exactly: OK")
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if tr1.Text != "OK\n" || tr1.TurnsDelta != 1 || tr1.UsageDelta.InputTokens != 12728 || tr1.UsageDelta.TotalTokens != 12750 {
		t.Fatalf("turn 1 = %+v", tr1)
	}
	tr2, err := send(t, s, "write a file, then run it")
	if err == nil || tr2.SessionEnded {
		t.Fatalf("turn 2 = %+v, %v; want a failed turn in an open session", tr2, err)
	}
	if len(tr2.NewDenials) != 1 || tr2.NewDenials[0] != (agy.Denial{Action: "command", DisplayName: "Bash"}) {
		t.Fatalf("turn 2 NewDenials = %+v", tr2.NewDenials)
	}
	// Cumulative 17364 input tokens after turn 2, 12728 after turn 1.
	if tr2.TurnsDelta != 1 || tr2.UsageDelta.InputTokens != 17364-12728 || tr2.Usage.InputTokens != 17364 {
		t.Fatalf("turn 2 deltas = %d, %+v", tr2.TurnsDelta, tr2.UsageDelta)
	}
	if s.ConversationID() != "<id>" {
		t.Errorf("ConversationID = %q, want the recorded placeholder", s.ConversationID())
	}
	res, err := s.Close()
	if err != nil || res.Process.ExitCode != 0 {
		t.Fatalf("Close = %+v, %v; want the recorded exit 0", res, err)
	}
}

// An ERROR result that arrives while no turn is outstanding ends the
// session: a later Send returns ErrSessionClosed and writes nothing, and the
// result is the session's UnexpectedResult.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1129, keel/ac-1132)
func TestSessionUnsolicitedErrorEndsSession(t *testing.T) {
	unsolicited := sessionResult("ERROR", "", 0, 0, 0, `,"error":"interrupted","finished_reason":"interrupted"`)
	stub := writeSessionStub(t, sessionScript{atStart: emit(unsolicited), exit: 1})
	seen := make(chan struct{})
	s, err := agy.StartSession(context.Background(), agy.SessionRequest{
		Mode: agy.ModeAcceptEdits, Bin: stub.bin,
		OnEvent: func(ev agy.Event) {
			if ev.Type == "result" {
				close(seen)
			}
		},
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	t.Cleanup(func() { s.Cancel(); _, _ = s.Close() })
	select {
	case <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("the unsolicited result never arrived")
	}
	if _, err := send(t, s, "one"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("Send err = %v, want agy.ErrSessionClosed", err)
	}
	// The ERROR itself closed stdin: the stub reaches EOF before Close.
	deadline := time.Now().Add(10 * time.Second)
	for stub.read(t, "eof") == "" {
		if time.Now().After(deadline) {
			t.Fatal("the stub never saw stdin EOF before Close")
		}
		time.Sleep(10 * time.Millisecond)
	}
	res, _ := s.Close()
	if n := len(stub.lines(t)); n != 0 {
		t.Fatalf("stub read %d lines, want 0", n)
	}
	if res.UnexpectedResult == nil || string(res.UnexpectedResult.Raw) != unsolicited {
		t.Fatalf("UnexpectedResult = %+v, want the unsolicited ERROR result", res.UnexpectedResult)
	}
}

// agy writes the turn's closing result with no trailing newline and exits:
// the result still closes the turn.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1126)
func TestSessionResultWithoutTrailingNewline(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		"printf '%s' " + preflightstub.Quote(sessionResult("SUCCESS", "last", 5, 1, 1, "")) + "\nexit 0",
	}})
	s := startSession(t, stub.bin)
	tr, err := send(t, s, "one")
	if err != nil || tr.Text != "last" || tr.Status != agy.StatusSuccess {
		t.Fatalf("turn = %+v, %v; want SUCCESS with Text last", tr, err)
	}
	res, err := s.Close()
	if err != nil || res.Process.ExitCode != 0 || res.UnexpectedResult != nil {
		t.Fatalf("Close = %+v, %v; want exit 0 and no unexpected result", res, err)
	}
}

// A Send whose ctx has already ended is refused without a stdin write, and
// the session stays open for the next turn.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionSendWithEndedContextWritesNothing(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("SUCCESS", "after", 1, 1, 1, "")),
	}})
	s := startSession(t, stub.bin)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tr, err := s.Send(ctx, "dropped")
	if !errors.Is(err, context.Canceled) || errors.Is(err, agy.ErrSessionClosed) || tr.SessionEnded {
		t.Fatalf("Send = %+v, %v; want context.Canceled with the session open", tr, err)
	}
	tr, err = send(t, s, "kept")
	if err != nil || tr.Text != "after" {
		t.Fatalf("next Send = %+v, %v; want SUCCESS after", tr, err)
	}
	if _, err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	want := []string{`{"event":"user","message":{"content":"kept"}}`}
	if got := stub.lines(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("stdin lines = %q, want %q", got, want)
	}
	if stub.read(t, "signals") != "" {
		t.Fatalf("stub signals = %q, want none", stub.read(t, "signals"))
	}
}

// After the session ended, a Send whose ctx has also ended, or whose prompt
// is empty, still returns agy.ErrSessionClosed and writes nothing.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1129)
func TestSessionSendAfterEndReturnsSessionClosed(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{turns: []string{
		emit(sessionResult("ERROR", "", 0, 0, 0, `,"error":"boom"`)),
	}})
	s := startSession(t, stub.bin)
	if _, err := send(t, s, "one"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("ERROR turn err = %v, want agy.ErrSessionClosed", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Send(ctx, "two"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("Send with an ended ctx after the end: err = %v, want agy.ErrSessionClosed", err)
	}
	if _, err := send(t, s, ""); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("Send with an empty prompt after the end: err = %v, want agy.ErrSessionClosed", err)
	}
	_, _ = s.Close()
	want := []string{`{"event":"user","message":{"content":"one"}}`}
	if got := stub.lines(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("stdin lines = %q, want %q", got, want)
	}
}

// agy prints a credential to stderr and exits while a turn is outstanding:
// the Send error is redacted.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionEOFErrorRedactsStderr(t *testing.T) {
	const token = "tok-7c1d9e2f4a"
	stub := writeSessionStub(t, sessionScript{turns: []string{
		`printf '%s\n' 'Authorization: Bearer ` + token + `' >&2; exec >&-; exit 1`,
	}})
	s := startSession(t, stub.bin)
	_, err := send(t, s, "one")
	if err == nil || !errors.Is(err, agy.ErrSessionClosed) || !strings.Contains(err.Error(), "Authorization: Bearer") {
		t.Fatalf("Send err = %v, want ErrSessionClosed with the stderr context", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("Send err leaks the token: %v", err)
	}
}

// Close while a turn is outstanding: Close ends the session and closes
// stdin, and the queued turn finishes first. The stub signals readiness,
// blocks on stdin until Close's EOF, then answers SUCCESS. The turn keeps
// its outcome (nil error, its Text) and carries SessionEnded true, since
// the session ended during the turn.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1131)
func TestSessionCloseDuringTurnMarksSessionEnded(t *testing.T) {
	stub := writeSessionStub(t, sessionScript{
		turns: []string{readyStep + "\n    read -r _ || true\n    " + emit(sessionResult("SUCCESS", "drained", 4, 1, 1, ""))},
	})
	ready := stub.makeReady(t)
	s := startSession(t, stub.bin)
	type outcome struct {
		tr  agy.TurnResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		tr, err := send(t, s, "one")
		done <- outcome{tr, err}
	}()
	waitReady(t, ready)
	closed := make(chan error, 1)
	go func() {
		_, err := s.Close()
		closed <- err
	}()
	got := <-done
	if got.err != nil {
		t.Fatalf("Send err = %v, want nil for the drained SUCCESS turn", got.err)
	}
	if got.tr.Text != "drained" || got.tr.Status != agy.StatusSuccess {
		t.Fatalf("TurnResult = %+v, want the drained SUCCESS response", got.tr)
	}
	if !got.tr.SessionEnded {
		t.Fatal("TurnResult.SessionEnded = false, want true: Close ended the session during the turn")
	}
	if err := <-closed; err != nil {
		t.Fatalf("Close err = %v, want nil", err)
	}
	if _, err := send(t, s, "two"); !errors.Is(err, agy.ErrSessionClosed) {
		t.Fatalf("later Send err = %v, want agy.ErrSessionClosed", err)
	}
	if n := len(stub.lines(t)); n != 1 {
		t.Fatalf("stub read %d lines, want 1", n)
	}
}
