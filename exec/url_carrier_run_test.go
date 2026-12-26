package exec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/secret"
)

// childLines returns the data of every child line record of stream stdout in
// JSON records.
func childLines(t *testing.T, records string) []string {
	t.Helper()
	var lines []string
	for _, raw := range strings.Split(records, "\n") {
		if raw == "" {
			continue
		}
		var r map[string]any
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("record %q: %v", raw, err)
		}
		if r["stream"] == "stdout" {
			if data, ok := r["data"].(string); ok {
				lines = append(lines, data)
			}
		}
	}
	return lines
}

// The run A/B paragraph of keel/ac-1101: a logger registration and a run
// secret mask the same set for each carrier, and the run leaves the parent
// logger unchanged.
//
// DHF-TEST: keel/requirement-209, keel/requirement-210, keel/requirement-211, keel/ac-1101
func TestURLCarrierSetInLoggerAndRun(t *testing.T) {
	dbRaw := "postgres://app:" + "pw-7f3a9c@db.internal:5432/orders_9c1?sslmode=disable"
	apiRaw := "https://api.example.com/v1?page=2&key=k-live-abcdef0123456789&sig=s-zyxwvu98765"
	u, err := secret.ParseURL(dbRaw)
	if err != nil {
		t.Fatal(err)
	}
	m, err := u.WithMaskedAuthority("orders-db", secret.New("k-test-0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	d := m.WithMaskedQuery()
	s, err := secret.ParseURL(apiRaw)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := s.WithSecretQueryKeys("key")
	if err != nil {
		t.Fatal(err)
	}
	const (
		query = "query=sslmode=disable"
		path  = "path=/orders_9c1"
		key   = "echo k-live-abcdef0123456789"
		sig   = "echo s-zyxwvu98765"
	)
	for _, tc := range []struct {
		name               string
		u                  secret.URL
		raw                string
		maskQuery, maskKey bool
	}{
		{"u", u, dbRaw, false, false},
		{"d", d, dbRaw, true, false},
		{"s", s, apiRaw, false, false},
		{"sd", sd, apiRaw, false, true},
	} {
		for _, run := range []string{"A", "B"} {
			t.Run(tc.name+"/"+run, func(t *testing.T) {
				var logs bytes.Buffer
				l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs, ConsoleLevel: slog.LevelDebug})
				if err != nil {
					t.Fatal(err)
				}
				seen := filepath.Join(t.TempDir(), "db_url")
				script := `printf '%s\n' "$1" "$2" "$3" "$4"`
				req := procexec.Request{Program: "/bin/sh", Args: []string{"-c", script, "stub", query, path, key, sig}, Logger: l}
				if run == "A" {
					if err := l.RegisterSecretURL("db", tc.u); err != nil {
						t.Fatal(err)
					}
				} else {
					// The stub first records the exact value of DB_URL.
					req.Args = []string{"-c", `printf '%s' "$DB_URL" > "$5"; ` + script, "stub", query, path, key, sig, seen}
					req.Env = procexec.NewEnv().SetSecretURL("DB_URL", tc.u)
				}
				p, err := procexec.Start(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.Wait(); err != nil {
					t.Fatal(err)
				}
				if run == "B" {
					got, err := os.ReadFile(seen)
					if err != nil || string(got) != tc.raw {
						t.Fatalf("child DB_URL = %q, %v; want the raw URL", got, err)
					}
				}
				lines := childLines(t, logs.String())
				if len(lines) != 4 {
					t.Fatalf("child line records %q, want 4", lines)
				}
				if masked := lines[0] != query; masked != tc.maskQuery {
					t.Errorf("query line %q: masked=%v, want %v", lines[0], masked, tc.maskQuery)
				}
				if lines[1] != path {
					t.Errorf("path line %q changed", lines[1])
				}
				if masked := lines[2] != key; masked != tc.maskKey {
					t.Errorf("key line %q: masked=%v, want %v", lines[2], masked, tc.maskKey)
				}
				if lines[3] != sig {
					t.Errorf("sig line %q changed", lines[3])
				}
				if run == "B" {
					for _, line := range []string{query, path, key, sig} {
						if got := l.Redactor().RedactString(line); got != line {
							t.Errorf("parent logger masks %q as %q after the run", line, got)
						}
					}
				}
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
