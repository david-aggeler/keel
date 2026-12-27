package agent_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/exec/agent"
)

// TestRun_GatedFieldWithoutCapabilityIsRefused: a gated field set on an
// agent that lacks its capability is refused with ErrUnsupported naming the
// capability, and no process starts.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1116)
func TestRun_GatedFieldWithoutCapabilityIsRefused(t *testing.T) {
	gated := []struct {
		capability string
		set        func(*agent.Request)
	}{
		{"turn_limit", func(r *agent.Request) { r.MaxTurns = 3 }},
		{"tool_allow_list", func(r *agent.Request) { r.AllowedTools = []string{"Read"} }},
		{"resume", func(r *agent.Request) { r.Resume = "session-1" }},
		{"structured_output", func(r *agent.Request) { r.JSONSchema = `{"type":"object"}` }},
	}
	for _, cli := range agentNames {
		a := newAgent(cli, agent.Config{})
		for _, g := range gated {
			if a.Capabilities().Has(agent.Capability(g.capability)) {
				continue
			}
			t.Run(cli+"/"+g.capability, func(t *testing.T) {
				s := newStub(t, cli, defaultStub(cli), okBody(cli))
				req := validRequest(cli)
				g.set(&req)
				res, err := newAgent(cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
				if !errors.Is(err, agent.ErrUnsupported) || !strings.Contains(err.Error(), g.capability) {
					t.Fatalf("err = %v; want ErrUnsupported naming %s", err, g.capability)
				}
				if res != nil || s.starts(t) != 0 {
					t.Fatalf("Result %v, starts %d; want nil and 0", res, s.starts(t))
				}
			})
		}
	}
	// Every gated field is refused on at least one agent; resume on all.
	for _, cli := range agentNames {
		if newAgent(cli, agent.Config{}).Capabilities().Has(agent.CapabilityResume) {
			t.Errorf("%s declares resume; Request.Resume must be refused everywhere", cli)
		}
	}
}

// TestRun_RefusalOrder: an undeclared capability is reported before a
// missing required field, and a missing required field before a Permission
// that is not enabled.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1116, keel/ac-1186, keel/ac-1165)
func TestRun_RefusalOrder(t *testing.T) {
	s := newStub(t, "codex", defaultStub("codex"), okBody("codex"))
	a := agent.NewCodex(agent.Config{Bin: s.bin})
	// Undeclared turn_limit, empty Prompt and the gated codex auto together.
	_, err := a.Run(context.Background(), agent.Request{MaxTurns: 2, Permission: agent.PermissionAuto, Timeout: time.Minute})
	if !errors.Is(err, agent.ErrUnsupported) || !strings.Contains(err.Error(), "turn_limit") {
		t.Fatalf("err = %v; want the turn_limit refusal first", err)
	}
	// Empty Prompt and the gated codex auto: the field error first.
	_, err = a.Run(context.Background(), agent.Request{Permission: agent.PermissionAuto, Timeout: time.Minute})
	if err == nil || errors.Is(err, agent.ErrUnsupported) || !strings.Contains(err.Error(), "Prompt") {
		t.Fatalf("err = %v; want the Prompt refusal, not ErrUnsupported", err)
	}
	if s.starts(t) != 0 {
		t.Fatalf("starts = %d, want 0", s.starts(t))
	}
}

// TestRun_TimeoutAndMaxTurnsAreRequired: a Timeout of 0 or less, and a
// MaxTurns of 0 or less on claude, are refused naming the field.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1186)
func TestRun_TimeoutAndMaxTurnsAreRequired(t *testing.T) {
	rows := []struct {
		cli      string
		maxTurns int
		timeout  time.Duration
		field    string
	}{
		{"claude", 4, 0, "Timeout"},
		{"codex", 0, 0, "Timeout"},
		{"agy", 0, -time.Second, "Timeout"},
		{"claude", 0, time.Minute, "MaxTurns"},
		{"claude", -1, time.Minute, "MaxTurns"},
	}
	for _, row := range rows {
		t.Run(row.cli+"/"+row.field, func(t *testing.T) {
			s := newStub(t, row.cli, defaultStub(row.cli), okBody(row.cli))
			req := validRequest(row.cli)
			req.MaxTurns, req.Timeout = row.maxTurns, row.timeout
			_, err := newAgent(row.cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
			if err == nil || !strings.HasPrefix(err.Error(), "keel/exec/agent:") || !strings.Contains(err.Error(), row.field) {
				t.Fatalf("err = %v; want a keel/exec/agent: error naming %s", err, row.field)
			}
			if errors.Is(err, agent.ErrUnsupported) {
				t.Fatalf("err = %v is ErrUnsupported; want a field error", err)
			}
			if s.starts(t) != 0 {
				t.Fatalf("starts = %d, want 0", s.starts(t))
			}
		})
	}
}

// TestRun_EmptyPromptIsRefused: an empty Prompt is refused naming Prompt.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1173)
func TestRun_EmptyPromptIsRefused(t *testing.T) {
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			s := newStub(t, cli, defaultStub(cli), okBody(cli))
			req := validRequest(cli)
			req.Prompt = ""
			_, err := newAgent(cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
			if err == nil || !strings.HasPrefix(err.Error(), "keel/exec/agent:") || !strings.Contains(err.Error(), "Prompt") {
				t.Fatalf("err = %v; want a keel/exec/agent: error naming Prompt", err)
			}
			if s.starts(t) != 0 {
				t.Fatalf("starts = %d, want 0", s.starts(t))
			}
		})
	}
}
