package vscode

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// runEventSources is the closed run-event source value set. It carries two
// axes, which is the cost design_decision-14 accepted rather than designed
// around: "vscode" and "external" name which producer normalized the events,
// and "editor" names the surface that initiated the run. A bridge run that
// declares no initiating surface keeps stamping "vscode", so a stream written
// by an older producer stays importable.
//
// DHF-REQ: keel/requirement-36
var runEventSources = map[RunEventSource]struct{}{
	RunEventSourceVSCode:   {},
	RunEventSourceExternal: {},
	RunEventSourceEditor:   {},
}

// IsRunEventSource reports whether source is one of the closed run-event
// source values. It is the single producer-side answer to that question, so a
// validator elsewhere in the module cannot drift from the stamper's value set.
//
// DHF-REQ: keel/requirement-36
func IsRunEventSource(source RunEventSource) bool {
	_, ok := runEventSources[source]
	return ok
}

var artifactKinds = map[string]struct{}{
	"log":        {},
	"trace":      {},
	"screenshot": {},
	"video":      {},
	"coverage":   {},
	"report":     {},
	"other":      {},
}

// EventStamper applies producer-owned fields (Version, Time, RunID, Source,
// and Workspace) to each RunEvent and demotes events with an unknown Event
// kind, negative DurationMS, unknown Artifact.Kind, or unknown non-empty
// Source to a RunEventKindOutput event. It does not validate artifact URIs;
// ImportExternalRun handles artifact URI checks.
//
// DHF-REQ: keel/requirement-23, keel/requirement-34
type EventStamper struct {
	// Now supplies the timestamp converted to UTC for RunEvent.Time. When nil,
	// Stamp uses time.Now().UTC().
	Now func() time.Time
	// RunID is stamped onto RunEvent.RunID when non-empty. An empty string
	// preserves the input event's RunID on valid events and leaves it empty on
	// demoted events.
	RunID string
	// Source is stamped onto RunEvent.Source when non-empty and must belong to
	// IsRunEventSource. An empty string preserves the input event's Source on
	// valid events.
	Source RunEventSource
	// Workspace is stamped onto RunEvent.Workspace when non-empty. An empty
	// string preserves the input event's Workspace on valid events and leaves
	// it empty on demoted events.
	Workspace string
	// Logf receives the diagnostic message whenever Stamp demotes an invalid
	// event. A nil function disables diagnostic logging.
	Logf func(string)
}

// Stamp returns event with version/time/run/source/workspace applied. Invalid
// producer events are demoted to an output event and logged when Logf is set.
func (s EventStamper) Stamp(event RunEvent) RunEvent {
	if !IsRunEvent(event.Event) {
		return s.invalid(event, fmt.Sprintf("invalid run event %q", event.Event))
	}
	if event.DurationMS < 0 {
		return s.invalid(event, "duration_ms must be non-negative")
	}
	if event.Artifact != nil {
		if _, ok := artifactKinds[event.Artifact.Kind]; !ok {
			return s.invalid(event, fmt.Sprintf("invalid artifact kind %q", event.Artifact.Kind))
		}
	}

	event.Version = 1
	if s.Now != nil {
		event.Time = s.Now().UTC()
	} else {
		event.Time = time.Now().UTC()
	}
	if s.RunID != "" {
		event.RunID = s.RunID
	}
	if s.Source != "" {
		event.Source = s.Source
	}
	if s.Workspace != "" {
		event.Workspace = s.Workspace
	}
	if _, ok := runEventSources[event.Source]; event.Source != "" && !ok {
		return s.invalid(event, fmt.Sprintf("invalid run-event source %q", event.Source))
	}
	return event
}

func (s EventStamper) invalid(event RunEvent, message string) RunEvent {
	if s.Logf != nil {
		s.Logf(message)
	}
	out := RunEvent{Event: RunEventKindOutput, Message: message}
	out.Version = 1
	if s.Now != nil {
		out.Time = s.Now().UTC()
	} else {
		out.Time = time.Now().UTC()
	}
	out.RunID = s.RunID
	out.Source = recoverySource(s.Source)
	out.Workspace = s.Workspace
	if event.TestID != "" {
		out.TestID = event.TestID
	}
	return out
}

func recoverySource(source RunEventSource) RunEventSource {
	if source == "" {
		return ""
	}
	if _, ok := runEventSources[source]; ok {
		return source
	}
	return RunEventSourceVSCode
}

func sanitizeArtifactURI(workspace string, artifact *RunArtifact) (RunArtifact, bool, string) {
	if artifact == nil {
		return RunArtifact{}, true, ""
	}
	out := *artifact
	parsed, err := url.Parse(out.URI)
	if err != nil {
		return out, false, "artifact.uri is not parseable"
	}
	if parsed.Scheme != "file" {
		return out, false, "artifact.uri must use file scheme"
	}
	path := parsed.Path
	if path == "" {
		return out, false, "artifact.uri file path is empty"
	}
	cleanWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return out, false, "workspace path is not absolute"
	}
	cleanPath, err := filepath.Abs(filepath.FromSlash(path))
	if err != nil {
		return out, false, "artifact.uri path is not absolute"
	}
	rel, err := filepath.Rel(cleanWorkspace, cleanPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return out, false, "artifact.uri points outside workspace"
	}
	return out, true, ""
}

// typedFactTokens maps a key=value token that must never appear in a discovery
// item's prose channel to the typed wire field that carries the fact instead.
// The set is stated as tokens rather than as a regular expression so a
// diagnostic can name the exact string it found.
//
// DHF-REQ: keel/requirement-138
var typedFactTokens = []struct {
	token string
	field string
}{
	{"mutually_exclusive=", "desired_state_group.mutually_exclusive"},
	{"current=", "desired_state_row.current"},
	{"action=", "desired_state_row.action"},
	{"active=", "desired_state_row.active"},
}

// ValidateItemDescription refuses a discovery item whose Description re-encodes
// a typed fact as key=value prose, and names both the token it found and the
// typed field that should have carried it.
//
// The refusal sits at the producer boundary on purpose. A de-duplicating
// heuristic in the consumer would have to match on prose, which is the failure
// mode keel/requirement-138 exists to escape: the reference consumer was found
// emitting current=, action=, active= and mutually_exclusive= as text with the
// typed fields absent, and the record forbidding it did not stop it.
//
// DHF-REQ: keel/requirement-138
func ValidateItemDescription(item TestItem) error {
	for _, fact := range typedFactTokens {
		if !strings.Contains(item.Description, fact.token) {
			continue
		}
		return fmt.Errorf("keel/vscode: discovery item %q re-encodes a typed fact as prose: description carries %q, which belongs in the typed field %q", item.ID, fact.token, fact.field)
	}
	return nil
}
