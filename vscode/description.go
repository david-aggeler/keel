package vscode

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DescriptionSeparator joins the segments of a rendered item description. It is
// declared once, here, because a second copy of it is a second contract: the
// VSIX composer mirrors this value and the golden fixture pins the pair.
//
// DHF-REQ: keel/requirement-139
const DescriptionSeparator = "; "

// DisplayClass names one fact class the renderer may contribute a segment for.
// The declared order of the slice below is the rendered order; no producer can
// influence it.
//
// DHF-REQ: keel/requirement-139
type DisplayClass string

// DHF-REQ: keel/requirement-139
const (
	// DisplayClassDescription selects the item's scalar Description prose
	// segment during description rendering.
	DisplayClassDescription DisplayClass = "description"
	// DisplayClassLastRun selects the formatted duration segment from
	// TestItem.LastRun during description rendering.
	DisplayClassLastRun DisplayClass = "lastRun"
	// DisplayClassDesiredState selects the key-value segments from
	// TestItem.DesiredStateRow during description rendering.
	DisplayClassDesiredState DisplayClass = "desiredState"
	// DisplayClassFindings selects non-error segments from TestItem.Findings
	// during description rendering.
	DisplayClassFindings DisplayClass = "findings"
	// DisplayClassOrdinal is a display toggle rather than a description
	// segment: it governs the ordinal prefix the consumer renders onto a
	// label, derived at render time from the item's emission index. It is
	// therefore absent from DisplayClassOrder(), and it is the one toggle whose
	// default is off — the shipped tree loses a prefix it used to show, and
	// that change is deliberate (keel/ac-562).
	//
	// DHF-REQ: keel/requirement-137
	DisplayClassOrdinal DisplayClass = "ordinal"
)

// DisplayClassOrder() is the fixed sequence the classes render in. It is the
// single statement of that order on the Go side.
//
// DHF-REQ: keel/requirement-139
func DisplayClassOrder() []DisplayClass {
	return []DisplayClass{
		DisplayClassDescription,
		DisplayClassLastRun,
		DisplayClassDesiredState,
		DisplayClassFindings,
	}
}

// DisplayConfig carries one toggle per description fact class plus the label
// ordinal toggle. It is the decoded form of the `display` block of
// .vscode/test-bridge.json. A zero DisplayConfig disables every toggle; an
// absent `display` block leaves TestBridgeConfig.Display nil, which
// TestBridgeConfig.DisplayOrDefault resolves to DefaultDisplayConfig (the four
// description classes enabled and Ordinal disabled).
//
// DHF-REQ: keel/requirement-139
type DisplayConfig struct {
	// Description controls whether RenderDescription includes
	// TestItem.Description. False omits the description segment.
	Description bool `json:"description"`
	// LastRun controls whether RenderDescription includes the formatted
	// duration from TestItem.LastRun. False omits the last-run segment.
	LastRun bool `json:"lastRun"`
	// DesiredStateRow controls whether RenderDescription includes segments
	// from TestItem.DesiredStateRow. False omits desired-state row segments.
	DesiredStateRow bool `json:"desiredState"`
	// Findings controls whether RenderDescription includes non-error entries
	// from TestItem.Findings. False omits finding segments.
	Findings bool `json:"findings"`
	// Ordinal governs the label prefix, not a description segment, and it is
	// the one toggle that defaults off.
	//
	// DHF-REQ: keel/requirement-137
	Ordinal bool `json:"ordinal"`
}

// UnmarshalJSON decodes a display block and rejects unknown keys or
// non-boolean values with a `keel/vscode:` error. Absent keys inherit
// DefaultDisplayConfig, so the four description classes default to true and
// Ordinal defaults to false. A key whose value is JSON null also keeps its
// default. A block of JSON null resets c to DefaultDisplayConfig and returns
// nil. Any other block that is not a JSON object returns the encoding/json
// error without the `keel/vscode:` prefix.
//
// DHF-REQ: keel/requirement-139
func (c *DisplayConfig) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	decoded := DefaultDisplayConfig()
	for key, value := range raw {
		target := decoded.field(DisplayClass(key))
		if target == nil {
			return fmt.Errorf("keel/vscode: unknown display class %q in test bridge config; known classes are %s", key, strings.Join(displayToggleNames(), ", "))
		}
		if err := json.Unmarshal(value, target); err != nil {
			return fmt.Errorf("keel/vscode: display class %q must be a boolean: %w", key, err)
		}
	}
	*c = decoded
	return nil
}

// field returns a pointer to the toggle the named class reads, or nil when the
// class is not one this renderer declares.
func (c *DisplayConfig) field(class DisplayClass) *bool {
	switch class {
	case DisplayClassDescription:
		return &c.Description
	case DisplayClassLastRun:
		return &c.LastRun
	case DisplayClassDesiredState:
		return &c.DesiredStateRow
	case DisplayClassFindings:
		return &c.Findings
	case DisplayClassOrdinal:
		return &c.Ordinal
	default:
		return nil
	}
}

// displayToggleNames is every toggle the display block accepts — the rendered
// description classes plus the label ordinal. It is stated over the same
// switch the decoder writes through, so a toggle cannot be accepted by one and
// unnamed by the other.
func displayToggleNames() []string {
	names := make([]string, 0, len(DisplayClassOrder())+1)
	for _, class := range DisplayClassOrder() {
		names = append(names, string(class))
	}
	return append(names, string(DisplayClassOrdinal))
}

// DefaultDisplayConfig enables every fact class and leaves the label ordinal
// off. The asymmetry is deliberate: an absent description class must not hide
// text a workspace already saw, while the ordinal prefix is the visible change
// keel/requirement-137 makes and a workspace opts back into it.
//
// DHF-REQ: keel/requirement-139, keel/requirement-137
func DefaultDisplayConfig() DisplayConfig {
	return DisplayConfig{Description: true, LastRun: true, DesiredStateRow: true, Findings: true}
}

// Enabled reports whether the named class renders under this configuration.
//
// DHF-REQ: keel/requirement-139
func (c DisplayConfig) Enabled(class DisplayClass) bool {
	switch class {
	case DisplayClassDescription:
		return c.Description
	case DisplayClassLastRun:
		return c.LastRun
	case DisplayClassDesiredState:
		return c.DesiredStateRow
	case DisplayClassFindings:
		return c.Findings
	case DisplayClassOrdinal:
		return c.Ordinal
	default:
		return false
	}
}

// RenderDescription is the canonical composition of an item's secondary text.
// It is the only place the class order, the separator, and each class's own
// format live on the Go side; the VSIX composer mirrors it and the committed
// golden fixture reds a gate when the two drift apart.
//
// It reads the item's fields by name, so the order the producer wrote them in
// the JSON object cannot reach the output.
//
// DHF-REQ: keel/requirement-139
func RenderDescription(item TestItem, display DisplayConfig) string {
	var segments []string
	for _, class := range DisplayClassOrder() {
		if !display.Enabled(class) {
			continue
		}
		segments = append(segments, classSegments(item, class)...)
	}
	return strings.Join(segments, DescriptionSeparator)
}

// HasRenderableFacts reports whether the item carries any segment that
// RenderDescription can emit, independent of DisplayConfig. It excludes
// error-severity findings and lets a caller distinguish an item with no
// renderable facts from one whose display classes are all disabled.
//
// DHF-REQ: keel/requirement-139
func HasRenderableFacts(item TestItem) bool {
	for _, class := range DisplayClassOrder() {
		if len(classSegments(item, class)) > 0 {
			return true
		}
	}
	return false
}

// classSegments renders the zero or more segments one fact class contributes.
func classSegments(item TestItem, class DisplayClass) []string {
	switch class {
	case DisplayClassDescription:
		return nonEmpty(item.Description)
	case DisplayClassLastRun:
		return nonEmpty(FormatLastRun(item.LastRun))
	case DisplayClassDesiredState:
		return desiredStateSegments(item)
	case DisplayClassFindings:
		segments := make([]string, 0, len(item.Findings))
		for _, finding := range item.Findings {
			// An error-severity finding is routed to the consumer's error
			// surface instead, so the description must not carry it too: a
			// text on both surfaces is one condition reported twice
			// (keel/ac-559).
			// DHF-REQ: keel/requirement-140
			if finding.IsError() {
				continue
			}
			segments = append(segments, nonEmpty(FormatFinding(finding))...)
		}
		return segments
	default:
		return nil
	}
}

// FormatLastRun renders the measured duration of an item's newest run. An
// absent run, or a run whose duration was never measured, renders nothing at
// all — the separator must never lead on a zero standing in for "not measured".
// A measured zero is a measurement and does render.
//
// DHF-REQ: keel/requirement-139
func FormatLastRun(last *LastRunFacts) string {
	if last == nil || last.DurationMS == nil || *last.DurationMS < 0 {
		return ""
	}
	// The arithmetic works in whole milliseconds rather than in seconds so
	// that this renderer and its VSIX mirror cannot round a boundary value
	// differently.
	durationMS := *last.DurationMS
	if durationMS > 90_000 {
		seconds := (durationMS + 500) / 1000
		return fmt.Sprintf("· last %dm %02ds", seconds/60, seconds%60)
	}
	tenths := (durationMS + 50) / 100
	return fmt.Sprintf("· last %d.%ds", tenths/10, tenths%10)
}

// FormatFinding renders one typed validation finding.
//
// DHF-REQ: keel/requirement-139
func FormatFinding(finding Finding) string {
	if finding.Rule == "" && finding.Severity == "" && finding.Message == "" {
		return ""
	}
	return finding.Rule + " " + string(finding.Severity) + ": " + finding.Message
}

// desiredStateSegments renders the typed desired-state facts of a row.
//
// A desired-state GROUP contributes nothing here on purpose. Its
// mutually_exclusive flag is a bridge input, not a rendered fact: keel's
// design_decision-5 reserves deciding a rendered state from that flag to the
// bridge, which serves the decision as reconcile_results for the consumer to
// replay verbatim. Rendering it as secondary text would put a second, weaker
// answer to the same question on the screen.
func desiredStateSegments(item TestItem) []string {
	var segments []string
	if row := item.DesiredStateRow; row != nil {
		if row.Current != "" {
			segments = append(segments, "current="+row.Current)
		}
		if row.Action != "" {
			segments = append(segments, "action="+string(row.Action))
		}
		segments = append(segments, fmt.Sprintf("active=%t", row.Active))
	}
	return segments
}

func nonEmpty(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}
