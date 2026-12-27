package agent_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/exec/agent"
	"github.com/david-aggeler/keel/exec/internal/permgate"
)

// TestRun_PermissionIsRequiredAndClosed: an empty or unknown Permission is
// refused naming the field, and no process starts.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1165)
func TestRun_PermissionIsRequiredAndClosed(t *testing.T) {
	for _, cli := range agentNames {
		for _, p := range []agent.Permission{"", "open"} {
			t.Run(cli+"/"+string(p), func(t *testing.T) {
				s := newStub(t, cli, defaultStub(cli), okBody(cli))
				req := validRequest(cli)
				req.Permission = p
				_, err := newAgent(cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
				if err == nil || !strings.HasPrefix(err.Error(), "keel/exec/agent:") || !strings.Contains(err.Error(), "Permission") {
					t.Fatalf("err = %v; want a keel/exec/agent: error naming Permission", err)
				}
				if s.starts(t) != 0 {
					t.Fatalf("starts = %d, want 0", s.starts(t))
				}
			})
		}
	}
}

// forceGates sets every gate to enabled for the test.
func forceGates(t *testing.T, enabled bool) {
	for _, g := range []permgate.Gate{permgate.ClaudeAuto, permgate.CodexAuto, permgate.AgyBypass} {
		t.Cleanup(permgate.Set(g, enabled))
	}
}

// TestRun_PermissionMapsToOneNativeValue: with every gate forced on, auto and
// bypass reach each CLI as its fixed native value, no argv carries a sandbox
// flag, and START carries permission and permission_native.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1165)
func TestRun_PermissionMapsToOneNativeValue(t *testing.T) {
	forceGates(t, true)
	rows := []struct {
		cli    string
		p      agent.Permission
		argv   string
		native string
	}{
		{"claude", agent.PermissionAuto, "--permission-mode auto", "auto"},
		{"claude", agent.PermissionBypass, "--permission-mode bypassPermissions", "bypassPermissions"},
		{"agy", agent.PermissionAuto, "--mode auto", "auto"},
		{"agy", agent.PermissionBypass, "--mode auto --dangerously-skip-permissions", "bypass"},
		{"codex", agent.PermissionAuto, "--approve-for-me", "--approve-for-me"},
		{"codex", agent.PermissionBypass, "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-approvals-and-sandbox"},
	}
	for _, row := range rows {
		t.Run(row.cli+"/"+string(row.p), func(t *testing.T) {
			s := newStub(t, row.cli, defaultStub(row.cli), okBody(row.cli))
			c := newCapture()
			req := validRequest(row.cli)
			req.Permission, req.Logger = row.p, c.l
			if _, err := newAgent(row.cli, agent.Config{Bin: s.bin}).Run(context.Background(), req); err != nil {
				t.Fatalf("Run: %v", err)
			}
			runs := s.runArgs(t)
			if len(runs) != 1 || !strings.Contains(" "+runs[0]+" ", " "+row.argv+" ") {
				t.Fatalf("run argv = %q; want one run carrying %q", runs, row.argv)
			}
			for _, inv := range lines(t, s.invocations) {
				for _, tok := range strings.Fields(inv) {
					if tok == "-s" || tok == "--sandbox" {
						t.Errorf("argv %q carries sandbox flag %s", inv, tok)
					}
				}
			}
			start := c.runStart(t)
			if start["permission"] != string(row.p) || start["permission_native"] != row.native {
				t.Errorf("START permission %v native %v; want %s %s", start["permission"], start["permission_native"], row.p, row.native)
			}
		})
	}
}

// TestRun_GatedMappingNotEnabledIsRefused: claude auto, codex auto and agy
// bypass forced off are refused with ErrUnsupported naming permission and
// the value, and no process starts.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1165)
func TestRun_GatedMappingNotEnabledIsRefused(t *testing.T) {
	forceGates(t, false)
	rows := []struct {
		cli string
		p   agent.Permission
	}{
		{"claude", agent.PermissionAuto},
		{"codex", agent.PermissionAuto},
		{"agy", agent.PermissionBypass},
	}
	for _, row := range rows {
		t.Run(row.cli+"/"+string(row.p), func(t *testing.T) {
			s := newStub(t, row.cli, defaultStub(row.cli), okBody(row.cli))
			req := validRequest(row.cli)
			req.Permission = row.p
			res, err := newAgent(row.cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
			if !errors.Is(err, agent.ErrUnsupported) || !strings.Contains(err.Error(), "permission") || !strings.Contains(err.Error(), string(row.p)) {
				t.Fatalf("err = %v; want ErrUnsupported naming permission %s", err, row.p)
			}
			if res != nil || s.starts(t) != 0 {
				t.Fatalf("Result %v, starts %d; want nil and 0", res, s.starts(t))
			}
		})
	}
}

// TestPermgate_CommittedDefaultsEqualTable: with no hook, each gate equals
// the enabled column of the Permission table of keel/requirement-232.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1165)
func TestPermgate_CommittedDefaultsEqualTable(t *testing.T) {
	want := map[permgate.Gate]bool{permgate.ClaudeAuto: false, permgate.CodexAuto: false, permgate.AgyBypass: false}
	for g, v := range want {
		if permgate.Committed(g) != v || permgate.Enabled(g) != v {
			t.Errorf("%s: committed %v enabled %v; want %v", g, permgate.Committed(g), permgate.Enabled(g), v)
		}
	}
}
