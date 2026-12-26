package vscode

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var ansiEscapePattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
var playwrightProgressLinePattern = regexp.MustCompile(`\[[0-9]+/[0-9]+\]\s+\[([^\]]+)\]\s+›\s+(.+\.(?:spec|test)\.tsx?):[0-9]+:[0-9]+\s+›\s+(.+)$`)
var playwrightListResultLinePattern = regexp.MustCompile(`^([✓✘×-])\s+[0-9]+\s+\[([^\]]+)\]\s+›\s+(.+\.(?:spec|test)\.tsx?):[0-9]+:[0-9]+\s+›\s+(.+)\s+\(([^)]+)\)$`)

// PlaywrightJSONReport is the top-level shape of `playwright test --reporter=json`.
// DHF-REQ: keel/requirement-23
type PlaywrightJSONReport struct {
	// Stats holds the run-level test outcome counts reported by Playwright. A
	// zero value reports zero expected, skipped, unexpected, and flaky tests.
	Stats PlaywrightStats `json:"stats"`
	// Suites holds the top-level suite tree of executed specs. A nil or empty
	// slice emits no per-test or per-file detail events.
	Suites []PlaywrightSuite `json:"suites"`
	// Errors holds top-level run errors such as global setup failures. A
	// non-empty slice causes EmitPlaywrightReportResult and
	// EmitPlaywrightReportDetails to emit a failed event.
	Errors []PlaywrightError `json:"errors"`
}

// PlaywrightStats is the run-level tally in a Playwright report.
// DHF-REQ: keel/requirement-23
type PlaywrightStats struct {
	// Expected is the count of tests that matched their expected outcome. Zero
	// means no expected passes were reported.
	Expected int `json:"expected"`
	// Skipped is the count of skipped tests. EmitPlaywrightReportResult emits
	// a skipped event when Skipped is positive, Expected and Unexpected are
	// zero, the report has no Errors and the run error is nil.
	Skipped int `json:"skipped"`
	// Unexpected is the count of failing tests whose outcome was unexpected. A
	// non-zero value causes EmitPlaywrightReportResult to emit a failed event.
	Unexpected int `json:"unexpected"`
	// Flaky is the count of tests that failed initially and passed on retry.
	// Zero means no flaky tests were reported.
	Flaky int `json:"flaky"`
}

// PlaywrightSuite is a (possibly nested) suite node in a Playwright report.
// DHF-REQ: keel/requirement-23
type PlaywrightSuite struct {
	// Title is the suite label reported by Playwright. An empty string means
	// the suite has no title.
	Title string `json:"title"`
	// File is the spec file path associated with the suite. An empty string
	// inherits the enclosing suite's file path during projection.
	File string `json:"file"`
	// Specs lists the leaf specs directly inside this suite. A nil or empty
	// slice contributes no direct spec events.
	Specs []PlaywrightSpec `json:"specs"`
	// Suites lists nested child suites traversed recursively during
	// projection. A nil or empty slice ends recursion for this branch.
	Suites []PlaywrightSuite `json:"suites"`
}

// PlaywrightSpec is a single spec (test title) within a suite.
// DHF-REQ: keel/requirement-23
type PlaywrightSpec struct {
	// Title is the human-readable test title. StableTitleSlug turns it into
	// the identifier segment of the VS Code test item (lowercased, runs of
	// other characters joined by one dash). An empty string slugs to
	// "unnamed".
	Title string `json:"title"`
	// Tests lists the per-project executions of this spec. A nil or empty
	// slice produces no test events.
	Tests []PlaywrightTest `json:"tests"`
}

// PlaywrightTest is a per-project execution of a spec.
// DHF-REQ: keel/requirement-23
type PlaywrightTest struct {
	// ProjectName names the Playwright project that ran this test. When
	// non-empty and different from the target project, projectors skip this
	// entry; an empty string matches any target project.
	ProjectName string `json:"projectName"`
	// Status is the Playwright aggregate test outcome string (for example
	// "expected", "unexpected", "flaky", or "skipped"). An empty string means
	// Playwright omitted the aggregate status.
	Status string `json:"status"`
	// Results lists the individual attempt results for this test. A nil or
	// empty slice produces no result events for the test.
	Results []PlaywrightResult `json:"results"`
}

// PlaywrightResult is a single attempt's result for a test.
// DHF-REQ: keel/requirement-23
type PlaywrightResult struct {
	// Status is the attempt outcome string mapped through StatusEventName (for
	// example "passed", "failed", or "skipped"). An empty string maps to
	// RunEventKindErrored.
	Status string `json:"status"`
	// Duration is the attempt execution time in milliseconds. In
	// EmitPlaywrightReportResult the durations of all results are summed;
	// when the sum is not positive, that function uses the wall-clock time
	// since its start argument instead.
	Duration int64 `json:"duration"`
	// Error is the primary failure diagnostic for the attempt. A nil pointer
	// causes failure lookup to check Errors next.
	Error *PlaywrightError `json:"error"`
	// Errors lists all failure diagnostics recorded for the attempt. A nil or
	// empty slice contributes no diagnostics when Error is also nil.
	Errors []PlaywrightError `json:"errors"`
	// Attachments lists files recorded during the attempt. A nil or empty
	// slice emits no artifact events.
	Attachments []PlaywrightAttachment `json:"attachments"`
	// Stdout lists captured standard output chunks emitted as output events.
	// A nil or empty slice emits no stdout events.
	Stdout []PlaywrightOutputEntry `json:"stdout"`
	// Stderr lists captured standard error chunks emitted as output events. A
	// nil or empty slice emits no stderr events.
	Stderr []PlaywrightOutputEntry `json:"stderr"`
}

// PlaywrightError is a Playwright error with an optional source location.
// DHF-REQ: keel/requirement-23
type PlaywrightError struct {
	// Message is the failure text reported by Playwright. An empty string is
	// skipped when searching for a failure diagnostic.
	Message string `json:"message"`
	// Location is the optional source position where the error occurred. A nil
	// pointer leaves RunEvent.Location nil.
	Location *PlaywrightLocation `json:"location"`
}

// PlaywrightLocation is a source position reported by Playwright.
// DHF-REQ: keel/requirement-23
type PlaywrightLocation struct {
	// File is the source file path reported by Playwright; relative paths are
	// joined against the repository root. An empty string leaves
	// RunLocation.URI empty.
	File string `json:"file"`
	// Line is the 1-based source line number reported by Playwright. Values of
	// 1 or less normalize to zero-based line 0.
	Line int `json:"line"`
	// Column is the 1-based source column number reported by Playwright.
	// Values of 1 or less normalize to zero-based column 0.
	Column int `json:"column"`
}

// PlaywrightAttachment is a run byproduct (trace, screenshot, video, report).
// DHF-REQ: keel/requirement-23
type PlaywrightAttachment struct {
	// Name is the human-readable attachment label, copied verbatim to
	// RunArtifact.Name and used as the prefix of the event Message
	// ("<Name>: <Path>"). An empty Name stays empty: the artifact has no name
	// and the message starts with ": ".
	Name string `json:"name"`
	// ContentType is the MIME media type used, together with Path, to classify
	// the artifact kind. The first match wins: a ContentType containing "zip"
	// or a Path ending in ".zip" is "trace", an "image/" type is
	// "screenshot", a "video/" type is "video", a Path ending in ".html" is
	// "report", and anything else is "other".
	ContentType string `json:"contentType"`
	// Path is the attachment file path copied to RunArtifact.URI. Attachments
	// with an empty Path are skipped by EmitPlaywrightReportResult.
	Path string `json:"path"`
}

// PlaywrightOutputEntry is one captured stdout/stderr chunk.
// DHF-REQ: keel/requirement-23
type PlaywrightOutputEntry struct {
	// Text is one captured output chunk. Entries containing only whitespace
	// are skipped by EmitPlaywrightReportResult.
	Text string `json:"text"`
}

// PlaywrightProgressObserver watches a Playwright child process's live `list`
// reporter output and emits test_started plus live leaf results, de-duplicating
// against the final JSON-report projection.
// DHF-REQ: keel/requirement-23
type PlaywrightProgressObserver struct {
	project string
	write   RunEventSink
	started map[string]bool
	final   map[string]bool
}

// NewPlaywrightProgressObserver constructs a progress observer for one project.
//
// DHF-REQ: keel/requirement-23
func NewPlaywrightProgressObserver(project string, write RunEventSink) *PlaywrightProgressObserver {
	return &PlaywrightProgressObserver{
		project: project,
		write:   write,
		started: map[string]bool{},
		final:   map[string]bool{},
	}
}

// Observe consumes one line of child output on a named stream, emitting
// test_started / live leaf results parsed from the Playwright list reporter.
//
// DHF-REQ: keel/requirement-23
func (o *PlaywrightProgressObserver) Observe(stream, text string) {
	if !strings.HasSuffix(stream, "_stdout") && stream != "stdout" {
		return
	}
	if id, ok := playwrightStartedTestIDFromLine(o.project, text); ok && !o.started[id] {
		o.started[id] = true
		o.write(RunEvent{Event: RunEventKindTestStarted, TestID: id})
	}
	if event, ok := playwrightLiveResultEventFromLine(o.project, text); ok && !o.final[event.TestID] {
		o.final[event.TestID] = true
		o.write(event)
	}
}

// WrapSink wraps a writer so terminal leaf events for this
// project are recorded, suppressing a final passed/skipped that a live result
// already reported.
//
// DHF-REQ: keel/requirement-23
func (o *PlaywrightProgressObserver) WrapSink(write RunEventSink) RunEventSink {
	return func(event RunEvent) {
		if strings.HasPrefix(event.TestID, "playwright::test::"+o.project+"::") && IsTerminalRunEvent(event.Event) {
			if o.final[event.TestID] && (event.Event == RunEventKindPassed || event.Event == RunEventKindSkipped) {
				return
			}
			o.final[event.TestID] = true
		}
		write(event)
	}
}

// EmitUnreportedStartedAsSkipped emits a skipped event for every item that
// started but never received a leaf result in the JSON report.
//
// DHF-REQ: keel/requirement-23
func (o *PlaywrightProgressObserver) EmitUnreportedStartedAsSkipped() {
	ids := make([]string, 0, len(o.started))
	for id := range o.started {
		if !o.final[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		o.final[id] = true
		o.write(RunEvent{
			Event:   RunEventKindSkipped,
			TestID:  id,
			Message: "Playwright started this item but did not include a leaf result in the JSON report",
		})
	}
}

func playwrightStartedTestIDFromLine(project, line string) (string, bool) {
	clean := strings.TrimSpace(ansiEscapePattern.ReplaceAllString(line, ""))
	match := playwrightProgressLinePattern.FindStringSubmatch(clean)
	if match == nil {
		return "", false
	}
	lineProject := match[1]
	if project != "" && lineProject != project {
		return "", false
	}
	file := filepath.ToSlash(match[2])
	title := match[3]
	if idx := strings.LastIndex(title, " › "); idx >= 0 {
		title = title[idx+len(" › "):]
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return "", false
	}
	return TestItemID("playwright", "test", lineProject, file, StableTitleSlug(title)), true
}

func playwrightLiveResultEventFromLine(project, line string) (RunEvent, bool) {
	clean := strings.TrimSpace(ansiEscapePattern.ReplaceAllString(line, ""))
	match := playwrightListResultLinePattern.FindStringSubmatch(clean)
	if match == nil {
		return RunEvent{}, false
	}
	var eventName RunEventKind
	switch match[1] {
	case "✓":
		eventName = RunEventKindPassed
	case "-":
		eventName = RunEventKindSkipped
	default:
		return RunEvent{}, false
	}
	lineProject := match[2]
	if project != "" && lineProject != project {
		return RunEvent{}, false
	}
	file := filepath.ToSlash(match[3])
	title := match[4]
	if idx := strings.LastIndex(title, " › "); idx >= 0 {
		title = title[idx+len(" › "):]
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return RunEvent{}, false
	}
	duration, ok := ParsePlaywrightListDurationMS(match[5])
	if !ok {
		return RunEvent{}, false
	}
	return RunEvent{
		Event:      eventName,
		TestID:     TestItemID("playwright", "test", lineProject, file, StableTitleSlug(title)),
		DurationMS: duration,
	}, true
}

// normalizePlaywrightReportPath resolves a Playwright-reported spec path to a
// module-relative path without imposing any consumer-specific source layout.
//
// DHF-REQ: keel/requirement-23
func normalizePlaywrightReportPath(repo, path string) string {
	return NormalizeReportPath(repo, path)
}

// EmitPlaywrightReportResult projects the top-level pass/fail/skip outcome of a
// Playwright report onto the selected item id, surfacing captured output and
// attachments as run events.
//
// DHF-REQ: keel/requirement-23
func EmitPlaywrightReportResult(repo, id, project string, report PlaywrightJSONReport, runErr error, write RunEventSink, start time.Time) {
	results := collectPlaywrightResults(project, report.Suites)
	for _, result := range results {
		for _, out := range result.Stdout {
			if strings.TrimSpace(out.Text) != "" {
				write(RunEvent{Event: RunEventKindOutput, TestID: id, Message: strings.TrimRight(out.Text, "\r\n")})
			}
		}
		for _, out := range result.Stderr {
			if strings.TrimSpace(out.Text) != "" {
				write(RunEvent{Event: RunEventKindOutput, TestID: id, Message: strings.TrimRight(out.Text, "\r\n")})
			}
		}
		for _, attachment := range result.Attachments {
			if attachment.Path == "" {
				continue
			}
			write(RunEvent{
				Event:   RunEventKindArtifact,
				TestID:  id,
				Message: fmt.Sprintf("%s: %s", attachment.Name, attachment.Path),
				Artifact: &RunArtifact{
					Name: attachment.Name,
					URI:  attachment.Path,
					Kind: playwrightArtifactKind(attachment),
				},
			})
		}
	}
	duration := playwrightDurationMillis(results, start)
	if report.Stats.Unexpected == 0 && len(report.Errors) == 0 && runErr == nil {
		if report.Stats.Skipped > 0 && report.Stats.Expected == 0 {
			write(RunEvent{Event: RunEventKindSkipped, TestID: id, Message: "Playwright reported all selected tests skipped", DurationMS: duration})
			return
		}
		write(RunEvent{Event: RunEventKindPassed, TestID: id, DurationMS: duration})
		return
	}
	message, location := playwrightFailureDiagnostic(repo, report, results)
	if message == "Playwright failed" && runErr != nil {
		message = runErr.Error()
	}
	write(RunEvent{Event: RunEventKindFailed, TestID: id, Message: message, Location: location, DurationMS: duration})
}

// EmitPlaywrightReportDetails projects a Playwright report into per-test,
// per-file, and per-project run events.
//
// DHF-REQ: keel/requirement-23
func EmitPlaywrightReportDetails(repo, project string, report PlaywrightJSONReport, write RunEventSink) {
	projectID := "playwright::project::" + project
	var projectEvent RunEventKind
	var projectDuration int64
	fileRollups := map[string]RunEvent{}
	var walk func([]PlaywrightSuite, string)
	walk = func(suites []PlaywrightSuite, inheritedFile string) {
		for _, suite := range suites {
			file := inheritedFile
			if suite.File != "" {
				file = normalizePlaywrightReportPath(repo, suite.File)
			}
			for _, spec := range suite.Specs {
				testID := TestItemID("playwright", "test", project, file, StableTitleSlug(spec.Title))
				var event RunEventKind
				var duration int64
				seen := false
				var message string
				var location *RunLocation
				for _, test := range spec.Tests {
					if project != "" && test.ProjectName != "" && test.ProjectName != project {
						continue
					}
					for _, result := range test.Results {
						seen = true
						resultEvent := StatusEventName(result.Status)
						event = MergeStatusEvent(event, resultEvent)
						duration += result.Duration
						if resultEvent == RunEventKindFailed && message == "" {
							message, location = playwrightFailureDiagnostic(repo, PlaywrightJSONReport{}, []PlaywrightResult{result})
						}
					}
				}
				if file != "" && seen {
					write(RunEvent{Event: event, TestID: testID, Message: message, Location: location, DurationMS: duration})
					fileID := TestItemID("playwright", "file", project, file, "")
					rollup := fileRollups[fileID]
					rollup.TestID = fileID
					rollup.Event = MergeStatusEvent(rollup.Event, event)
					rollup.DurationMS += duration
					fileRollups[fileID] = rollup
					projectEvent = MergeStatusEvent(projectEvent, event)
					projectDuration += duration
				}
			}
			walk(suite.Suites, file)
		}
	}
	walk(report.Suites, "")
	for _, rollup := range fileRollups {
		write(rollup)
	}
	if len(report.Errors) > 0 {
		message, location := playwrightFailureDiagnostic(repo, report, nil)
		write(RunEvent{Event: RunEventKindFailed, TestID: projectID, Message: message, Location: location, DurationMS: projectDuration})
		return
	}
	if projectEvent != "" {
		write(RunEvent{Event: projectEvent, TestID: projectID, DurationMS: projectDuration})
	}
}

// EmitPlaywrightReportDetailsFromFile reads a Playwright JSON report from disk
// and projects its detail events.
//
// DHF-REQ: keel/requirement-23
func EmitPlaywrightReportDetailsFromFile(repo, project, path string, write RunEventSink) error {
	if path == "" {
		return errors.New("keel/vscode: missing Playwright JSON report path")
	}
	body, err := os.ReadFile(path) //nolint:gosec // path is generated by the devtool under the repo-local log directory.
	if err != nil {
		return err
	}
	var report PlaywrightJSONReport
	if err := json.Unmarshal(body, &report); err != nil {
		return err
	}
	EmitPlaywrightReportDetails(repo, project, report, write)
	return nil
}

func collectPlaywrightResults(project string, suites []PlaywrightSuite) []PlaywrightResult {
	var results []PlaywrightResult
	var walk func([]PlaywrightSuite)
	walk = func(suites []PlaywrightSuite) {
		for _, suite := range suites {
			for _, spec := range suite.Specs {
				for _, test := range spec.Tests {
					if project != "" && test.ProjectName != "" && test.ProjectName != project {
						continue
					}
					results = append(results, test.Results...)
				}
			}
			walk(suite.Suites)
		}
	}
	walk(suites)
	return results
}

func playwrightFailureDiagnostic(repo string, report PlaywrightJSONReport, results []PlaywrightResult) (string, *RunLocation) {
	for _, result := range results {
		if result.Error != nil && result.Error.Message != "" {
			return result.Error.Message, normalizePlaywrightLocation(repo, result.Error.Location)
		}
		for _, err := range result.Errors {
			if err.Message != "" {
				return err.Message, normalizePlaywrightLocation(repo, err.Location)
			}
		}
	}
	for _, err := range report.Errors {
		if err.Message != "" {
			return err.Message, normalizePlaywrightLocation(repo, err.Location)
		}
	}
	return "Playwright failed", nil
}

func normalizePlaywrightLocation(repo string, location *PlaywrightLocation) *RunLocation {
	if location == nil {
		return nil
	}
	uri := location.File
	if uri != "" && !filepath.IsAbs(uri) {
		uri = filepath.Join(repo, filepath.FromSlash(uri))
	}
	return &RunLocation{
		URI:    uri,
		Line:   max(location.Line-1, 0),
		Column: max(location.Column-1, 0),
	}
}

func playwrightDurationMillis(results []PlaywrightResult, start time.Time) int64 {
	var total int64
	for _, result := range results {
		total += result.Duration
	}
	if total > 0 {
		return total
	}
	return time.Since(start).Milliseconds()
}

func playwrightArtifactKind(attachment PlaywrightAttachment) string {
	switch {
	case strings.Contains(attachment.ContentType, "zip") || strings.HasSuffix(attachment.Path, ".zip"):
		return "trace"
	case strings.HasPrefix(attachment.ContentType, "image/"):
		return "screenshot"
	case strings.HasPrefix(attachment.ContentType, "video/"):
		return "video"
	case strings.HasSuffix(attachment.Path, ".html"):
		return "report"
	default:
		return "other"
	}
}
