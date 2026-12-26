package vscode

import (
	"fmt"
	"time"
)

// VitestJSONReport is the top-level shape of `vitest run --reporter=json`.
// DHF-REQ: keel/requirement-23
type VitestJSONReport struct {
	// Success reports whether Vitest marked the overall run as passing. False
	// causes EmitVitestReportResult to emit a failed event unless every test
	// is pending.
	Success bool `json:"success"`
	// NumTotalTests is the total number of tests in the report. Zero disables
	// the all-pending skipped check in EmitVitestReportResult.
	NumTotalTests int `json:"numTotalTests"`
	// NumPassedTests is the count of passing tests reported by Vitest. Zero
	// means no passing tests were reported.
	NumPassedTests int `json:"numPassedTests"`
	// NumFailedTests is the count of failing tests reported by Vitest. Zero
	// means no failing tests were reported.
	NumFailedTests int `json:"numFailedTests"`
	// NumPendingTests is the count of pending or skipped tests reported by
	// Vitest. When positive and equal to NumTotalTests,
	// EmitVitestReportResult emits a skipped event.
	NumPendingTests int `json:"numPendingTests"`
	// TestResults lists the per-file test results in the report. A nil or
	// empty slice emits no detail events.
	TestResults []VitestTestResult `json:"testResults"`
}

// VitestTestResult is a single test file's result within a vitest report.
// DHF-REQ: keel/requirement-23
type VitestTestResult struct {
	// Status is the file-level outcome string mapped through StatusEventName.
	// An empty string maps to RunEventKindErrored.
	Status string `json:"status"`
	// Message is the file-level error or status text emitted on the file event
	// and used as a fallback by VitestFailureMessage. An empty string carries
	// no file-level message.
	Message string `json:"message"`
	// Name is the test file path normalized through NormalizeReportPath to
	// build file, suite, and test item identifiers. Entries with an empty Name
	// are skipped by EmitVitestReportDetails.
	Name string `json:"name"`
	// AssertionResults lists the leaf test outcomes inside this file. A nil or
	// empty slice produces no test or suite events and zero file duration.
	AssertionResults []VitestAssertionResult `json:"assertionResults"`
}

// VitestAssertionResult is a single assertion (leaf test) within a vitest file.
// DHF-REQ: keel/requirement-23
type VitestAssertionResult struct {
	// FullName is the full suite-qualified test name used by
	// VitestFailureMessage when FailureMessages is empty. An empty string
	// falls through to file-level diagnostics.
	FullName string `json:"fullName"`
	// AncestorTitles lists enclosing describe-block titles rolled up into
	// suite events by EmitVitestReportDetails. A nil or empty slice emits no
	// suite rollups.
	AncestorTitles []string `json:"ancestorTitles"`
	// Status is the assertion outcome string mapped through StatusEventName.
	// An empty string maps to RunEventKindErrored.
	Status string `json:"status"`
	// Title is the leaf test title slugged with StableTitleSlug to form the
	// test item identifier. An empty string slugs to "unnamed".
	Title string `json:"title"`
	// Duration is the assertion execution time in milliseconds, rounded up to
	// whole milliseconds. Zero or negative values clamp to 0 milliseconds.
	Duration float64 `json:"duration"`
	// FailureMessages holds failure diagnostics for the assertion; projectors
	// surface the first entry as the event message. A nil or empty slice
	// produces an empty failure message on the leaf event.
	FailureMessages []string `json:"failureMessages"`
}

// EmitVitestReportResult projects the top-level pass/fail/skip outcome of a
// vitest report onto the selected item id.
//
// DHF-REQ: keel/requirement-23
func EmitVitestReportResult(id string, report VitestJSONReport, write RunEventSink, start time.Time) {
	duration := VitestDurationMS(report, start)
	switch {
	case report.NumTotalTests > 0 && report.NumPendingTests == report.NumTotalTests:
		write(RunEvent{Event: RunEventKindSkipped, TestID: id, Message: "Vitest reported all selected tests pending", DurationMS: duration})
	case report.Success:
		write(RunEvent{Event: RunEventKindPassed, TestID: id, DurationMS: duration})
	default:
		write(RunEvent{Event: RunEventKindFailed, TestID: id, Message: VitestFailureMessage(report), DurationMS: duration})
	}
}

// EmitVitestReportDetails projects a vitest report into per-file, per-suite,
// and per-test run events.
//
// DHF-REQ: keel/requirement-23
func EmitVitestReportDetails(repo string, report VitestJSONReport, write RunEventSink) {
	for _, result := range report.TestResults {
		rel := NormalizeReportPath(repo, result.Name)
		if rel == "" {
			continue
		}
		fileID := TestItemID("vitest", "file", "", rel, "")
		fileDuration := VitestFileDurationMS(result)
		write(RunEvent{Event: StatusEventName(result.Status), TestID: fileID, Message: result.Message, DurationMS: fileDuration})

		suiteRollups := map[string]RunEvent{}
		titleSeen := map[string]int{}
		for _, assertion := range result.AssertionResults {
			slug := StableTitleSlug(assertion.Title)
			titleSeen[slug]++
			if titleSeen[slug] > 1 {
				slug = fmt.Sprintf("%s-%d", slug, titleSeen[slug])
			}
			testID := TestItemID("vitest", "test", "", rel, slug)
			event := StatusEventName(assertion.Status)
			message := ""
			if len(assertion.FailureMessages) > 0 {
				message = assertion.FailureMessages[0]
			}
			duration := floatDurationMillis(assertion.Duration)
			write(RunEvent{Event: event, TestID: testID, Message: message, DurationMS: duration})

			for _, ancestor := range assertion.AncestorTitles {
				suiteID := TestItemID("vitest", "suite", "", rel, StableTitleSlug(ancestor))
				rollup := suiteRollups[suiteID]
				rollup.TestID = suiteID
				rollup.Event = MergeStatusEvent(rollup.Event, event)
				rollup.DurationMS += duration
				suiteRollups[suiteID] = rollup
			}
		}
		for _, rollup := range suiteRollups {
			write(rollup)
		}
	}
}

// VitestFileDurationMS sums the assertion durations in a vitest file result.
// DHF-REQ: keel/requirement-23
func VitestFileDurationMS(result VitestTestResult) int64 {
	var total int64
	for _, assertion := range result.AssertionResults {
		total += floatDurationMillis(assertion.Duration)
	}
	return total
}

// VitestDurationMS sums every assertion duration in a vitest report,
// falling back to wall-clock elapsed when the report carries no durations.
// DHF-REQ: keel/requirement-23
func VitestDurationMS(report VitestJSONReport, start time.Time) int64 {
	var total float64
	for _, result := range report.TestResults {
		for _, assertion := range result.AssertionResults {
			total += assertion.Duration
		}
	}
	if total > 0 {
		return floatDurationMillis(total)
	}
	return time.Since(start).Milliseconds()
}

// VitestFailureMessage extracts the most specific failure message from a vitest
// report.
// DHF-REQ: keel/requirement-23
func VitestFailureMessage(report VitestJSONReport) string {
	for _, result := range report.TestResults {
		for _, assertion := range result.AssertionResults {
			if assertion.Status != "failed" {
				continue
			}
			if len(assertion.FailureMessages) > 0 {
				return assertion.FailureMessages[0]
			}
			if assertion.FullName != "" {
				return assertion.FullName
			}
		}
		if result.Message != "" {
			return result.Message
		}
	}
	return "Vitest failed"
}
