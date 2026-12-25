package replicate_test

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/worktree"
	"github.com/david-aggeler/keel/worktree/replicate"
	"gopkg.in/yaml.v3"
)

// DHF-TEST: keel/requirement-157 (keel/ac-650)
func TestResolvePresetsExpandSymmetrically(t *testing.T) {
	items, err := (replicate.Config{
		Presets: []replicate.Preset{replicate.PresetClaude, replicate.PresetCodex},
	}).Resolve()
	if err != nil {
		t.Fatalf("resolve presets: %v", err)
	}
	want := []worktree.ReplicateItem{
		{Pattern: ".claude/**", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".mcp.json", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".codex/**", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".agents/**", Mode: worktree.ReplicateModeCopy},
	}
	if !sameItems(items, want) {
		t.Fatalf("resolved items = %#v, want %#v", items, want)
	}
}

func TestResolveEmptyConfigReturnsNoItems(t *testing.T) {
	items, err := (replicate.Config{}).Resolve()
	if err != nil {
		t.Fatalf("resolve empty config: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("empty config items = %#v, want none", items)
	}
}

func TestResolveCustomEntriesDefaultCopyAndAllowExplicitLink(t *testing.T) {
	items, err := (replicate.Config{
		Custom: []replicate.Entry{
			{Pattern: "keel-client.local.yaml"},
			{Pattern: ".devtools/", Mode: worktree.ReplicateModeLink},
		},
	}).Resolve()
	if err != nil {
		t.Fatalf("resolve custom entries: %v", err)
	}
	want := []worktree.ReplicateItem{
		{Pattern: "keel-client.local.yaml", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".devtools/", Mode: worktree.ReplicateModeLink},
	}
	if !sameItems(items, want) {
		t.Fatalf("resolved items = %#v, want %#v", items, want)
	}
}

func TestConfigDecodesCustomShortAndLongYAMLForms(t *testing.T) {
	var cfg replicate.Config
	if err := yaml.Unmarshal([]byte(`
custom:
  - keel-client.local.yaml
  - pattern: .devtools/
    mode: link
`), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	items, err := cfg.Resolve()
	if err != nil {
		t.Fatalf("resolve decoded config: %v", err)
	}
	want := []worktree.ReplicateItem{
		{Pattern: "keel-client.local.yaml", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".devtools/", Mode: worktree.ReplicateModeLink},
	}
	if !sameItems(items, want) {
		t.Fatalf("resolved items = %#v, want %#v", items, want)
	}
}

func TestResolveRejectsUnknownPresetNamingValue(t *testing.T) {
	_, err := (replicate.Config{Presets: []replicate.Preset{"cursor"}}).Resolve()
	if err == nil || !strings.Contains(err.Error(), "cursor") {
		t.Fatalf("unknown preset err = %v, want error naming preset", err)
	}
}

func TestResolveRejectsUnknownCustomModeNamingPattern(t *testing.T) {
	_, err := (replicate.Config{
		Custom: []replicate.Entry{{Pattern: ".devtools/", Mode: "hard-link"}},
	}).Resolve()
	if err == nil || !strings.Contains(err.Error(), ".devtools/") {
		t.Fatalf("unknown mode err = %v, want error naming pattern", err)
	}
}

// DHF-TEST: keel/requirement-157 (keel/ac-652)
func TestResolveRejectsLinkModeForPresetCoveredPattern(t *testing.T) {
	for _, pattern := range []string{".claude/**", ".claude/settings.local.json", ".mcp.json", ".codex/config.toml"} {
		t.Run(pattern, func(t *testing.T) {
			_, err := (replicate.Config{
				Presets: []replicate.Preset{replicate.PresetClaude, replicate.PresetCodex},
				Custom:  []replicate.Entry{{Pattern: pattern, Mode: worktree.ReplicateModeLink}},
			}).Resolve()
			if err == nil || !strings.Contains(err.Error(), pattern) {
				t.Fatalf("preset-covered link err = %v, want error naming %q", err, pattern)
			}
		})
	}
}

// DHF-TEST: keel/requirement-157 (keel/ac-665)
func TestResolveRejectsLinkModeForPatternCoveringPresetExpansion(t *testing.T) {
	for _, pattern := range []string{"**", "*", ".", "*.json", ".mcp.*", ".[m]cp.json"} {
		t.Run(pattern, func(t *testing.T) {
			items, err := (replicate.Config{
				Presets: []replicate.Preset{replicate.PresetClaude, replicate.PresetCodex},
				Custom:  []replicate.Entry{{Pattern: pattern, Mode: worktree.ReplicateModeLink}},
			}).Resolve()
			if err == nil || !strings.Contains(err.Error(), pattern) {
				t.Fatalf("preset-covering link err = %v, want error naming %q", err, pattern)
			}
			for _, item := range items {
				if item.Pattern == pattern && item.Mode == worktree.ReplicateModeLink {
					t.Fatalf("resolved items include link-mode custom item %#v after validation failure", item)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-157 (keel/ac-665)
func TestResolveAllowsLinkModeForPatternOutsidePresetExpansion(t *testing.T) {
	items, err := (replicate.Config{
		Presets: []replicate.Preset{replicate.PresetClaude, replicate.PresetCodex},
		Custom:  []replicate.Entry{{Pattern: "docs/**", Mode: worktree.ReplicateModeLink}},
	}).Resolve()
	if err != nil {
		t.Fatalf("resolve outside-preset link pattern: %v", err)
	}
	want := []worktree.ReplicateItem{
		{Pattern: ".claude/**", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".mcp.json", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".codex/**", Mode: worktree.ReplicateModeCopy},
		{Pattern: ".agents/**", Mode: worktree.ReplicateModeCopy},
		{Pattern: "docs/**", Mode: worktree.ReplicateModeLink},
	}
	if !sameItems(items, want) {
		t.Fatalf("resolved items = %#v, want %#v", items, want)
	}
}

func sameItems(got, want []worktree.ReplicateItem) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
