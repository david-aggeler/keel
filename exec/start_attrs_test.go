package exec_test

import (
	"context"
	"log/slog"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-239 (keel/ac-1179, keel/ac-1180)
func TestCallerStartAttributes(t *testing.T) {
	req := procexec.Request{Program: "sh", Args: []string{"-c", "exit 0"},
		StartAttrs: []any{"capabilities", "cost_report,turn_limit", "note", "ghp_" + strings.Repeat("a", 36)}}
	start, end := runLifecycle(t, req)
	for _, record := range []map[string]any{start, end} {
		if record["capabilities"] != "cost_report,turn_limit" || record["note"] != "[REDACTED:github_token]" {
			t.Fatalf("attributes: %#v", record)
		}
	}
	for _, tc := range []struct {
		attrs []any
		names string
	}{
		{[]any{"odd"}, "odd length"},
		{[]any{7, "value"}, "must be a string"},
		{[]any{"exit_code", 0}, `reserved key "exit_code"`},
	} {
		req.StartAttrs = tc.attrs
		spawned := false
		req.Configure = func(_cmd *exec.Cmd) { spawned = true }
		_, err := procexec.Start(context.Background(), req)
		if err == nil || !strings.HasPrefix(err.Error(), "keel/exec:") || !strings.Contains(err.Error(), tc.names) || spawned {
			t.Fatalf("attributes %v: err=%v configured=%v, want an error naming %q", tc.attrs, err, spawned, tc.names)
		}
	}
	typ := reflect.TypeOf((*procexec.Logger)(nil)).Elem()
	if _, ok := typ.MethodByName("Warn"); !ok {
		t.Fatal("Logger.Warn is absent")
	}
	if !reflect.TypeOf((*slog.Logger)(nil)).Implements(typ) || !reflect.TypeOf((*logging.Logger)(nil)).Implements(typ) {
		t.Fatal("logger compatibility")
	}
}

// Compile-time proof that both loggers satisfy exec.Logger, Warn included.
// DHF-TEST: keel/requirement-239 (keel/ac-1180)
var (
	_ procexec.Logger = (*slog.Logger)(nil)
	_ procexec.Logger = (*logging.Logger)(nil)
)
