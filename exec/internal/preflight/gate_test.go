package preflight

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

func capture(t *testing.T) (*logging.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &buf, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, &buf
}

// TestGateDecide_RefusalOrder pins the shared order: a failed login, an
// applicable exhausted window and an unlisted model are known refusals and
// win over a non-verdict, also with the opt-out set.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163, keel/ac-1164)
func TestGateDecide_RefusalOrder(t *testing.T) {
	nonVerdict := &procexec.PreflightError{Reason: procexec.PreflightFailureReasonDecode, CLIVersion: "1.0", Duration: time.Second}
	full := procexec.LimitWindow{Name: "primary", UsedFraction: 1}
	ok := procexec.PreflightResult{Auth: procexec.AuthStateOK, CLIVersion: "1.0", ModelListed: true}
	failed := ok
	failed.Auth = procexec.AuthStateFailed
	unlisted := ok
	unlisted.Model, unlisted.ModelListed = "m", false
	for _, tc := range []struct {
		name  string
		res   procexec.PreflightResult
		facts Facts
		err   error
		allow bool
		want  error
	}{
		{"auth before window", failed, Facts{Exhausted: []procexec.LimitWindow{full}}, nonVerdict, true, procexec.ErrAuthFailed},
		{"window before model", unlisted, Facts{Exhausted: []procexec.LimitWindow{full}, Catalog: []string{"a"}, CatalogRead: true}, nil, false, procexec.ErrLimitReached},
		{"model before non-verdict", unlisted, Facts{Catalog: []string{"a", "b"}, CatalogRead: true}, nonVerdict, true, procexec.ErrModelNotListed},
		{"non-verdict refuses", ok, Facts{}, nonVerdict, false, procexec.ErrPreflightFailed},
		{"opt-out starts", ok, Facts{}, nonVerdict, true, nil},
		{"verdict ok", ok, Facts{Catalog: []string{"a"}, CatalogRead: true}, nil, false, nil},
		{"unlisted but catalog unread", unlisted, Facts{}, nil, false, nil},
		{"unlisted in an empty read catalog", unlisted, Facts{CatalogRead: true}, nil, false, procexec.ErrModelNotListed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := Gate{Prefix: "keel/exec/test", VerifiedVersion: "1.0", AllowInconclusive: tc.allow}
			err := g.Decide(tc.res, tc.facts, tc.err)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Decide = %v, want %v", err, tc.want)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "keel/exec/test: ") {
				t.Errorf("err %q lacks the adapter prefix", err)
			}
		})
	}
	other := errors.New("keel/exec/test: preflight: start: missing")
	if err := (Gate{Prefix: "keel/exec/test", AllowInconclusive: true}).Decide(procexec.PreflightResult{}, Facts{}, other); err != other {
		t.Errorf("Decide(start error) = %v, want it returned as is", err)
	}
}

// TestGateDecide_EmptyCatalogMessage: the refusal of a model against an
// empty read catalog says the catalog is empty, not an empty list.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1136)
func TestGateDecide_EmptyCatalogMessage(t *testing.T) {
	g := Gate{Prefix: "keel/exec/test", VerifiedVersion: "1.0"}
	res := procexec.PreflightResult{CLIVersion: "1.0", Auth: procexec.AuthStateOK, Model: "m"}
	err := g.Decide(res, Facts{CatalogRead: true}, nil)
	if !errors.Is(err, procexec.ErrModelNotListed) || !strings.Contains(err.Error(), "the catalog is empty") || strings.Contains(err.Error(), "listed models: :") {
		t.Fatalf("Decide = %v; want ErrModelNotListed saying the catalog is empty", err)
	}
}

// TestGateDecide_RefusalLogsOneError: every refusal writes one Error record
// naming its reason; a start that may proceed writes none.
//
// DHF-TEST: keel/requirement-235
func TestGateDecide_RefusalLogsOneError(t *testing.T) {
	ok := procexec.PreflightResult{Auth: procexec.AuthStateOK, CLIVersion: "1.0", ModelListed: true}
	failed := ok
	failed.Auth = procexec.AuthStateFailed
	unlisted := ok
	unlisted.Model, unlisted.ModelListed = "m", false
	for _, tc := range []struct {
		reason string
		res    procexec.PreflightResult
		facts  Facts
		err    error
	}{
		{"auth_failed", failed, Facts{}, nil},
		{"limit_reached", ok, Facts{Exhausted: []procexec.LimitWindow{{Name: "primary", UsedFraction: 1}}}, nil},
		{"model_not_listed", unlisted, Facts{CatalogRead: true}, nil},
		{"decode", ok, Facts{}, &procexec.PreflightError{Reason: procexec.PreflightFailureReasonDecode}},
		{"", ok, Facts{}, nil},
	} {
		t.Run("reason "+tc.reason, func(t *testing.T) {
			l, buf := capture(t)
			_ = Gate{Prefix: "keel/exec/test", VerifiedVersion: "1.0", Logger: l}.Decide(tc.res, tc.facts, tc.err)
			got := strings.Count(buf.String(), `"msg":"preflight refused the run"`)
			want := 1
			if tc.reason == "" {
				want = 0
			}
			if got != want || tc.reason != "" && !strings.Contains(buf.String(), `"reason":"`+tc.reason+`"`) {
				t.Errorf("refusal records = %d, want %d naming %q: %s", got, want, tc.reason, buf.String())
			}
		})
	}
}

// TestGateDecide_WarnRecords: the opt-out Warn names the reason, and an
// unverified version names both versions.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1164, keel/ac-1171)
func TestGateDecide_WarnRecords(t *testing.T) {
	logger, buf := capture(t)
	g := Gate{Prefix: "p", VerifiedVersion: "1.0", AllowInconclusive: true, Logger: logger}
	res := procexec.PreflightResult{Auth: procexec.AuthStateUnknown, CLIVersion: "2.0", Model: "m"}
	if err := g.Decide(res, Facts{Catalog: []string{"a"}, CatalogRead: true}, &procexec.PreflightError{Reason: procexec.PreflightFailureReasonTimeout}); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	out := buf.String()
	for _, want := range []string{`"msg":"cli_version_unverified"`, `"installed_version":"2.0"`, `"verified_version":"1.0"`, `"reason":"timeout"`} {
		if !strings.Contains(out, want) {
			t.Errorf("records %s lack %s", out, want)
		}
	}
	if err := (Gate{Prefix: "p", VerifiedVersion: "1.0"}).Decide(procexec.PreflightResult{Auth: procexec.AuthStateFailed}, Facts{}, nil); err == nil || !strings.Contains(err.Error(), "login refused") {
		t.Errorf("failed login without detail: %v", err)
	}
}

// TestLimitAndExhausted: the fullest applicable window is the snapshot; an
// inapplicable window never refuses.
//
// DHF-TEST: keel/requirement-235
func TestLimitAndExhausted(t *testing.T) {
	windows := []procexec.LimitWindow{{Name: "a", UsedFraction: 0.5}, {Name: "b", Scope: "x", UsedFraction: 1}, {Name: "c", UsedFraction: 0.7, Window: time.Hour}}
	account := func(w procexec.LimitWindow) bool { return w.Scope == "" }
	got := Limit(windows, account)
	if !got.Reported || got.UsedFraction != 0.7 || got.Window != time.Hour {
		t.Errorf("Limit = %+v, want c", got)
	}
	if got := Limit(windows, func(procexec.LimitWindow) bool { return false }); got.Reported {
		t.Errorf("Limit with none applicable = %+v, want unreported", got)
	}
	if ex := Exhausted(windows, account); len(ex) != 0 {
		t.Errorf("Exhausted = %+v, want none", ex)
	}
	if ex := Exhausted(windows, func(procexec.LimitWindow) bool { return true }); len(ex) != 1 || ex[0].Name != "b" {
		t.Errorf("Exhausted = %+v, want b", ex)
	}
}

// TestScrubEmail removes every address.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1139)
func TestScrubEmail(t *testing.T) {
	if got := ScrubEmail("for a.b@example.invalid and c@d.org"); got != "for [REDACTED:email] and [REDACTED:email]" {
		t.Errorf("ScrubEmail = %q", got)
	}
}

func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stub")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSession_EdgeCases: a last line with no newline, an early exit, a
// child that ignores the stdin close, and the output bound.
//
// DHF-TEST: keel/requirement-235
func TestSession_EdgeCases(t *testing.T) {
	ctx := context.Background()
	old := closeGrace
	closeGrace = 100 * time.Millisecond
	defer func() { closeGrace = old }()
	t.Run("unterminated last line then EOF", func(t *testing.T) {
		s, err := StartSession(ctx, procexec.Request{Program: script(t, "printf 'one\\n\\ntwo'\n")})
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for {
			line, err := s.Next(ctx)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(line))
		}
		if strings.Join(lines, ",") != "one,two" {
			t.Errorf("lines = %q, want one, two", lines)
		}
		if res, _ := s.Wait(); res.ExitCode != 0 || s.Elapsed() <= 0 {
			t.Errorf("exit %d elapsed %s", res.ExitCode, s.Elapsed())
		}
		if err := s.Send(map[string]any{"after": "exit"}); err == nil {
			t.Error("Send after exit succeeded")
		}
	})
	t.Run("ignores stdin close", func(t *testing.T) {
		s, err := StartSession(ctx, procexec.Request{Program: script(t, "trap '' TERM; echo 'secret@example.org' >&2; exec sleep 30\n")})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		began := time.Now()
		_, _ = s.Wait()
		if time.Since(began) > 10*time.Second {
			t.Errorf("Wait took %s", time.Since(began))
		}
		if strings.Contains(s.Stderr(), "secret@example.org") {
			t.Errorf("Stderr = %q, want the address masked", s.Stderr())
		}
	})
	t.Run("context ends Next", func(t *testing.T) {
		s, err := StartSession(ctx, procexec.Request{Program: script(t, "exec sleep 30\n")})
		if err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := s.Next(short); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Next = %v, want deadline", err)
		}
		_, _ = s.Wait()
	})
	t.Run("output bound", func(t *testing.T) {
		s, err := StartSession(ctx, procexec.Request{Program: script(t, "head -c 17000000 /dev/zero | tr '\\0' 'x'\n")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Wait(); !errors.Is(err, ErrSessionOverflow) {
			t.Errorf("Wait = %v, want ErrSessionOverflow", err)
		}
	})
	t.Run("start failure", func(t *testing.T) {
		if _, err := StartSession(ctx, procexec.Request{Program: filepath.Join(t.TempDir(), "missing")}); err == nil {
			t.Error("StartSession of a missing program succeeded")
		}
	})
	t.Run("request that cannot be encoded", func(t *testing.T) {
		s, err := StartSession(ctx, procexec.Request{Program: script(t, "cat > /dev/null\n")})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Send(map[string]any{"bad": make(chan int)}); err == nil {
			t.Error("Send of a channel succeeded")
		}
		_, _ = s.Wait()
	})
}

// TestVersion parses the first dotted number and reports a missing one.
//
// DHF-TEST: keel/requirement-235
func TestVersion(t *testing.T) {
	ctx := context.Background()
	if v, err := Version(ctx, script(t, "echo 'codex-cli 0.179.0'\n"), "", nil, nil); err != nil || v != "0.179.0" {
		t.Errorf("Version = %q, %v", v, err)
	}
	if _, err := Version(ctx, script(t, "echo 'no number'\n"), "", nil, nil); err == nil {
		t.Error("Version without a number succeeded")
	}
	if _, err := Version(ctx, script(t, "exit 3\n"), "", nil, nil); err == nil {
		t.Error("Version with exit 3 succeeded")
	}
	if _, err := Version(ctx, filepath.Join(t.TempDir(), "missing"), "", nil, nil); err == nil {
		t.Error("Version of a missing program succeeded")
	}
}
