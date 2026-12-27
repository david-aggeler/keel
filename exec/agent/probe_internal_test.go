package agent

import "testing"

// TestProbeRequests_UseInferenceProbeTimeout: every recipe passes
// InferenceProbeTimeout as the native Timeout, the native NewEnv profile and
// Config.Bin.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1143)
func TestProbeRequests_UseInferenceProbeTimeout(t *testing.T) {
	a := &cliAgent{cfg: Config{Bin: "/stub/bin"}}
	c := a.claudeProbeRequest("p", "/d", nil)
	x := a.codexProbeRequest("p", "/d", "/f", nil)
	g := a.agyProbeRequest("p", "/d", nil)
	if c.Timeout != InferenceProbeTimeout || x.Timeout != InferenceProbeTimeout || g.Timeout != InferenceProbeTimeout {
		t.Fatalf("Timeouts = %s, %s, %s; want %s each", c.Timeout, x.Timeout, g.Timeout, InferenceProbeTimeout)
	}
	if c.Bin != "/stub/bin" || x.Bin != "/stub/bin" || g.Bin != "/stub/bin" {
		t.Fatalf("Bins = %q, %q, %q; want Config.Bin", c.Bin, x.Bin, g.Bin)
	}
	if c.Env == nil || x.Env == nil || g.Env == nil {
		t.Fatal("a recipe has no Env; want the native NewEnv profile")
	}
	if c.AllowInconclusivePreflight || x.AllowInconclusivePreflight || g.AllowInconclusivePreflight {
		t.Fatal("a recipe allows an inconclusive Preflight; there is no opt-out")
	}
}

// TestSetProbeDeclared_Restores: the hook restores the state before the
// call, and forcing false removes a declared member.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1141)
func TestSetProbeDeclared_Restores(t *testing.T) {
	a := &cliAgent{name: nameAgy}
	restoreOuter := setProbeDeclared(nameAgy, true)
	if !a.Capabilities().Has(CapabilityInferenceProbe) {
		t.Fatal("forced true: inference_probe missing")
	}
	restoreInner := setProbeDeclared(nameAgy, false)
	if a.Capabilities().Has(CapabilityInferenceProbe) {
		t.Fatal("forced false: inference_probe present")
	}
	restoreInner()
	if !a.Capabilities().Has(CapabilityInferenceProbe) {
		t.Fatal("inner restore: want the outer true again")
	}
	restoreOuter()
	if _, set := probeOverride(nameAgy); set {
		t.Fatal("outer restore left an override")
	}
	if got, want := a.Capabilities().List(), matrix[nameAgy].caps.List(); len(got) != len(want) {
		t.Fatalf("Capabilities = %v, want the committed row %v", got, want)
	}
}
