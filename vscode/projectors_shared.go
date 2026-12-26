package vscode

import (
	"math"
	"path/filepath"
	"strings"
)

// TestItemID assembles a VS Code test item id from its framework, kind,
// namespace, module-relative path, and title slug parts. It is the single
// source of truth for the id shape shared by test discovery and the result
// projectors, so a discovered item and a projected result address the same
// tree node byte-for-byte.
//
// DHF-REQ: keel/requirement-23
func TestItemID(framework, kind, namespace, rel, slug string) string {
	parts := []string{framework, kind}
	if namespace != "" {
		parts = append(parts, namespace)
	}
	parts = append(parts, rel)
	if slug != "" {
		parts = append(parts, slug)
	}
	return strings.Join(parts, "::")
}

// StableTitleSlug lowercases a test title and collapses every run of
// non-alphanumeric characters into a single dash, yielding a deterministic id
// segment. Empty results fall back to "unnamed".
//
// DHF-REQ: keel/requirement-23
func StableTitleSlug(title string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "unnamed"
	}
	return out
}

// StatusEventName maps a framework-reported status string to the neutral
// run-event verb emitted on the wire.
//
// DHF-REQ: keel/requirement-23, keel/requirement-116
func StatusEventName(status string) RunEventKind {
	switch status {
	case "passed", "pass", "expected":
		return RunEventKindPassed
	case "failed", "fail", "unexpected":
		return RunEventKindFailed
	case "skipped", "skip", "pending":
		return RunEventKindSkipped
	default:
		return RunEventKindErrored
	}
}

// MergeStatusEvent combines two run-event kinds for suite, file, and project
// rollups. It returns next when current is empty, otherwise prefers
// RunEventKindFailed over RunEventKindPassed and falls back to
// RunEventKindSkipped. Any other kind, such as RunEventKindErrored or
// RunEventKindCancelled, is not ranked: once current is set, such an input
// does not survive the merge (keel/issue-326).
//
// DHF-REQ: keel/requirement-23
func MergeStatusEvent(current, next RunEventKind) RunEventKind {
	if current == "" {
		return next
	}
	if current == RunEventKindFailed || next == RunEventKindFailed {
		return RunEventKindFailed
	}
	if current == RunEventKindPassed || next == RunEventKindPassed {
		return RunEventKindPassed
	}
	return RunEventKindSkipped
}

// floatDurationMillis rounds a fractional-millisecond duration up to whole
// milliseconds, clamping non-positive values to zero.
//
// DHF-REQ: keel/requirement-23
func floatDurationMillis(duration float64) int64 {
	if duration <= 0 {
		return 0
	}
	return int64(math.Ceil(duration))
}

// IsTerminalRunEvent reports whether a run-event verb is a terminal leaf
// outcome (as opposed to a lifecycle marker like test_started or output).
//
// DHF-REQ: keel/requirement-23
func IsTerminalRunEvent(event RunEventKind) bool {
	switch event {
	case RunEventKindPassed, RunEventKindFailed, RunEventKindSkipped, RunEventKindCancelled, RunEventKindErrored:
		return true
	default:
		return false
	}
}

// stringInSlice reports whether target is present in values.
func stringInSlice(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// NormalizeReportPath resolves a framework-reported test file path to a clean,
// forward-slashed, module-relative path, leaving already-relative paths intact.
//
// DHF-REQ: keel/requirement-23
func NormalizeReportPath(repo, path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		rel, err := filepath.Rel(repo, clean)
		if err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(clean)
}
