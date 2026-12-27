package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agent"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// TestRun_StartCarriesCapabilities: the START record of the run process
// carries the declared capabilities, sorted and comma-separated.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1118)
func TestRun_StartCarriesCapabilities(t *testing.T) {
	want := map[string]string{
		"claude": "auth_preflight,cost_report,denial_report,graceful_cancel,limit_telemetry,quota_preflight,tool_allow_list,turn_limit",
		"codex":  "auth_preflight,denial_report,graceful_cancel,quota_preflight",
		"agy":    "denial_report,graceful_cancel,multi_turn,quota_preflight,structured_output,tool_allow_list",
	}
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			s := newStub(t, cli, defaultStub(cli), okBody(cli))
			c := newCapture()
			req := validRequest(cli)
			req.Logger = c.l
			a := newAgent(cli, agent.Config{Bin: s.bin})
			if _, err := a.Run(context.Background(), req); err != nil {
				t.Fatalf("Run: %v", err)
			}
			start := c.runStart(t)
			if start["capabilities"] != want[cli] {
				t.Errorf("START capabilities = %v, want %s", start["capabilities"], want[cli])
			}
			var names []string
			for _, x := range a.Capabilities().List() {
				names = append(names, string(x))
			}
			if strings.Join(names, ",") != want[cli] {
				t.Errorf("List() = %v, want %s", names, want[cli])
			}
		})
	}
}

// versionStub writes a stub that prints `9.9.9 (stub)` for --version.
func versionStub(t *testing.T, dir, cli string) string {
	t.Helper()
	path := filepath.Join(dir, cli)
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + preflightstub.Quote(filepath.Join(dir, "invocations")) + "\n" +
		"if [ \"$1\" = \"--version\" ]; then echo '9.9.9 (stub)'; exit 0; fi\nexit 3\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAgent_NameAndVersion: Name returns the CLI name, Version returns the
// printed version through one keel/exec run logged to Config.Logger, and an
// empty Config.Bin resolves the CLI's own name on PATH.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1173)
func TestAgent_NameAndVersion(t *testing.T) {
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			bin := versionStub(t, t.TempDir(), cli)
			c := newCapture()
			a := newAgent(cli, agent.Config{Bin: bin, Logger: c.l})
			if a.Name() != cli {
				t.Errorf("Name() = %q, want %q", a.Name(), cli)
			}
			v, err := a.Version(context.Background())
			if err != nil || v != "9.9.9" {
				t.Fatalf("Version() = %q, %v; want 9.9.9", v, err)
			}
			var starts, ends int
			for _, r := range c.c.Records() {
				switch r["event_type"] {
				case "process_start":
					starts++
				case "process_end":
					ends++
				}
			}
			if starts != 1 || ends != 1 {
				t.Errorf("START %d END %d; want one pair", starts, ends)
			}
		})
		t.Run(cli+"/path", func(t *testing.T) {
			dir := t.TempDir()
			versionStub(t, dir, cli)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			v, err := newAgent(cli, agent.Config{}).Version(context.Background())
			if err != nil || v != "9.9.9" {
				t.Fatalf("Version() = %q, %v; want 9.9.9 from the PATH stub", v, err)
			}
			if n := len(lines(t, filepath.Join(dir, "invocations"))); n != 1 {
				t.Errorf("PATH stub invocations = %d, want 1", n)
			}
		})
	}
}

// TestAgent_PreflightDelegates: the facade Preflight is the native Preflight
// with Config.Bin and the Request's Model.
//
// DHF-TEST: keel/requirement-232
func TestAgent_PreflightDelegates(t *testing.T) {
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			s := newStub(t, cli, defaultStub(cli), okBody(cli))
			pf, err := newAgent(cli, agent.Config{Bin: s.bin}).Preflight(context.Background(), agent.Request{Model: "keel-no-such-model"})
			if err != nil {
				t.Fatalf("Preflight: %v", err)
			}
			if pf.Auth != procexec.AuthStateOK || pf.Model != "keel-no-such-model" || pf.ModelListed || pf.CatalogSize == 0 {
				t.Errorf("Preflight = %+v; want auth ok, the unlisted model and a catalog", pf)
			}
			if len(s.runArgs(t)) != 0 {
				t.Errorf("Preflight started a run: %v", s.runArgs(t))
			}
		})
	}
}

// TestRun_UnverifiedVersionFacadeLeg: facade leg of keel/ac-1171. A stub
// whose --version differs from the verified version and an unlisted model:
// facade Run logs exactly one cli_version_unverified, starts one --version
// and one run, and Result.Preflight.ModelListed is false. With the verified
// version, the same model is refused with ErrModelNotListed.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1171)
func TestRun_UnverifiedVersionFacadeLeg(t *testing.T) {
	installed := map[string][2]string{
		"claude": {"2.1.400 (Claude Code)", "2.1.400"},
		"codex":  {"codex-cli 0.180.1", "0.180.1"},
		"agy":    {"1.7.0", "1.7.0"},
	}
	verified := map[string]string{"claude": "2.1.352", "codex": "0.179.0", "agy": "1.6.4"}
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			st := defaultStub(cli)
			st.VersionLine = installed[cli][0]
			s := newStub(t, cli, st, okBody(cli))
			c := newCapture()
			req := validRequest(cli)
			req.Model, req.Logger = "keel-no-such-model", c.l
			res, err := newAgent(cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			var warns []map[string]any
			for _, r := range c.c.Records() {
				if r["level"] == "WARN" && r["msg"] == "cli_version_unverified" {
					warns = append(warns, r)
				}
			}
			if len(warns) != 1 || warns[0]["installed_version"] != installed[cli][1] || warns[0]["verified_version"] != verified[cli] {
				t.Errorf("cli_version_unverified = %v; want one naming %s and %s", warns, installed[cli][1], verified[cli])
			}
			if s.versionStarts(t) != 1 || len(s.runArgs(t)) != 1 || res.Preflight.ModelListed {
				t.Errorf("--version starts %d, runs %d, ModelListed %v; want 1, 1, false", s.versionStarts(t), len(s.runArgs(t)), res.Preflight.ModelListed)
			}
			control := newStub(t, cli, defaultStub(cli), okBody(cli))
			_, err = newAgent(cli, agent.Config{Bin: control.bin}).Run(context.Background(), req)
			if !errors.Is(err, procexec.ErrModelNotListed) || len(control.runArgs(t)) != 0 {
				t.Fatalf("verified version: err = %v, runs %d; want ErrModelNotListed and 0", err, len(control.runArgs(t)))
			}
		})
	}
}
