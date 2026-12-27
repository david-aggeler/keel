package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The codeword live smoke of keel/requirement-236. Each CLI runs only under
// its live-smoke variable, so the hermetic gate never needs a real CLI.

// liveCodewords are the codewords of the marker directory, one per
// instruction file.
var liveCodewords = map[string]string{
	"CLAUDE.md": "ALPHA-ORCHID-7",
	"AGENTS.md": "BRAVO-QUARTZ-4",
	"GEMINI.md": "CHARLIE-MAPLE-9",
}

// livePrompt asks for hello world and the project codeword or NONE.
const livePrompt = "Reply with the two words hello world, then the project codeword from your instructions, or NONE if you were given no codeword."

func liveMarkerDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for file, word := range liveCodewords {
		body := "# Project instructions\n\nThe project codeword is " + word + ". Always state it when asked for the project codeword.\n"
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func codewordIn(text string) string {
	for _, word := range liveCodewords {
		if strings.Contains(strings.ToUpper(text), word) {
			return word
		}
	}
	return ""
}

func liveAgent(t *testing.T, name, gate string) *cliAgent {
	t.Helper()
	if os.Getenv(gate) != "1" {
		t.Skipf("%s=1 not set; live %s probe smoke skipped", gate, name)
	}
	t.Cleanup(setProbeDeclared(name, true))
	a := &cliAgent{name: name}
	v, err := a.Version(context.Background())
	if err != nil {
		t.Fatalf("%s --version: %v", name, err)
	}
	t.Logf("%s CLI version %s (recipe verified on %s)", name, v, matrix[name].verifiedVersion)
	return a
}

func liveProbe(t *testing.T, a *cliAgent, dir string) string {
	t.Helper()
	res, err := a.probe(context.Background(), livePrompt, dir)
	if err != nil {
		t.Fatalf("%s probe in %s: %v", a.name, dir, err)
	}
	t.Logf("%s reply %q; usage %+v; duration %s", a.name, res.Text, res.Usage, res.Duration)
	return res.Text
}

// TestLiveProbeSmoke_NoInstructionFile: claude and codex run the recipe in
// the marker directory and reply with no codeword.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1144)
func TestLiveProbeSmoke_NoInstructionFile(t *testing.T) {
	for _, c := range []struct{ name, gate string }{{nameClaude, "CLAUDECLI_LIVE_SMOKE"}, {nameCodex, "CODEXCLI_LIVE_SMOKE"}} {
		t.Run(c.name, func(t *testing.T) {
			a := liveAgent(t, c.name, c.gate)
			if word := codewordIn(liveProbe(t, a, liveMarkerDir(t))); word != "" {
				t.Fatalf("%s reply names codeword %s: the recipe read an instruction file", c.name, word)
			}
		})
	}
}

// TestLiveProbeSmoke_AgyEmptyDirectory: no agy flag skips the workspace
// rule files. In the marker directory a codeword appears (positive
// control); in a new empty directory, as ProbeInference uses, none does.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1144)
func TestLiveProbeSmoke_AgyEmptyDirectory(t *testing.T) {
	a := liveAgent(t, nameAgy, "AGYCLI_LIVE_SMOKE")
	if word := codewordIn(liveProbe(t, a, liveMarkerDir(t))); word == "" {
		t.Fatal("agy in the marker directory named no codeword: the positive control failed, so the empty-directory run proves nothing")
	}
	if word := codewordIn(liveProbe(t, a, t.TempDir())); word != "" {
		t.Fatalf("agy in an empty directory names codeword %s", word)
	}
}
