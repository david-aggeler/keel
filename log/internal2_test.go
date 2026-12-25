package log

// Second internal coverage file for keel/change_request-4 (keel/ac-37):
// build identity, multi-sink New composition, handler groups.

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestBuildIdentity(t *testing.T) {
	l, rc := newForTesting("svc")
	logBuildIdentity(l, "", "")
	rec := rc.LastRecord()
	if rec["version"] != "dev" {
		t.Errorf("empty version should log as dev, got %v", rec["version"])
	}
	if rec["git_commit"] == "" {
		t.Error("git_commit should always be populated")
	}

	logBuildIdentity(l, "v1.2.3", "abc123")
	rec = rc.LastRecord()
	if rec["version"] != "v1.2.3" || rec["git_commit"] != "abc123" {
		t.Errorf("explicit identity not honored: %v", rec)
	}

	logBuildIdentity(nil, "v1", "c") // nil logger falls back, must not panic

	if got := ResolveGitCommit("explicit"); got != "explicit" {
		t.Errorf("explicit commit should pass through, got %q", got)
	}
	// "dev" and "" resolve from build info; tests run without vcs stamping, so
	// any non-empty result is acceptable.
	if got := ResolveGitCommit("dev"); got == "" {
		t.Error("dev commit resolution returned empty")
	}
	if versionOrDev("") != "dev" || versionOrDev("v2") != "v2" {
		t.Error("versionOrDev mapping broken")
	}
}

func TestStartDailyBuildIdentityStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	startDailyBuildIdentity(ctx, Discard(), "v1", "c")
	cancel() // goroutine must exit on ctx.Done without firing
	time.Sleep(10 * time.Millisecond)

	if d := durationUntilNextBuildIdentityHeartbeat(time.Date(2026, 7, 7, 23, 59, 0, 0, time.UTC)); d <= 0 || d > 24*time.Hour {
		t.Errorf("heartbeat duration out of range: %v", d)
	}
}

func TestNewWithJSONLAndSinkHandlers(t *testing.T) {
	dir := t.TempDir()
	primary := &recordCapture{}
	file := &recordCapture{}

	// Additional handler composition branch of New.
	l, err := New(Config{
		Service:       "svc",
		Console:       ConsoleJSON,
		ConsoleWriter: primary,
		Handlers:      []slog.Handler{newTestJSONHandler(file)},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	l.Info("both sinks")
	if primary.LastRecord() == nil || file.LastRecord() == nil {
		t.Fatal("record missing from a sink")
	}

	// Text/JSONL file composition branches of New.
	for _, cfg := range []Config{
		{Service: "svc", ConsoleWriter: &recordCapture{}, TextDir: dir, JSONLDir: dir},
		{Service: "svc", ConsoleWriter: &recordCapture{}, TextDir: dir},
		{Service: "svc", ConsoleWriter: &recordCapture{}, JSONLDir: dir},
	} {
		l, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		l.Info("compose")
	}

	// WithGroup on the composed handlers.
	rc := &recordCapture{}
	lg, err := New(Config{Service: "svc", ConsoleLevel: slog.LevelDebug, Console: ConsoleHuman, ConsoleWriter: rc})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	lg.WithGroup("grp").Info("grouped", "k", "v")
	if out := rc.LastRaw(); !strings.Contains(out, "grouped") {
		t.Errorf("grouped record lost: %q", out)
	}
	lj, rcj := newForTesting("svc")
	lj.WithGroup("grp").Info("grouped", "k", "v")
	if rcj.LastRecord() == nil {
		t.Error("grouped JSON record lost")
	}
}

func newTestJSONHandler(w *recordCapture) slog.Handler {
	return slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       slog.LevelDebug,
		ReplaceAttr: replaceForKeel,
	})
}
