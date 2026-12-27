package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/retention"
)

// streamWriter decodes agy's NDJSON stdout incrementally.
//
// DHF-REQ: keel/requirement-233, keel/requirement-204
type streamWriter struct {
	lineDecoder
	redact  func(string) string
	logger  procexec.Logger
	onEvent func(Event)
	events  []Event
	final   resultBody
	hasRes  bool
	resSize int
	convID  string
	steps   map[int]*stepText
}

// stepText aggregates the text_delta of one step_index.
type stepText struct {
	text []byte
}

// lineDecoder splits agy's stdout into lines within budget and hands each
// complete line to consume. Both the one-shot [Run] writer and the
// [Session] writer embed it. The first error is sticky.
//
// DHF-REQ: keel/requirement-204, keel/requirement-234
type lineDecoder struct {
	budget  *retention.Budget
	consume func([]byte) error
	lines   retention.Lines
	err     error
}

func (d *lineDecoder) Write(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	n, err := d.lines.Write(d.budget, p, errors.New("keel/exec/agy: stdout line too long"), d.consume)
	d.err = err
	return n, err
}

// Err flushes a trailing partial line and returns the first decode or budget
// error.
func (d *lineDecoder) Err() error {
	if d.err == nil {
		d.err = d.lines.Flush(d.budget, d.consume)
	}
	return d.err
}

// DHF-REQ: keel/requirement-233, keel/requirement-204
func (w *streamWriter) consumeLine(line []byte) error {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	var head struct {
		Event          string          `json:"event"`
		ConversationID string          `json:"conversation_id"`
		Result         json.RawMessage `json:"result"`
		StepUpdate     json.RawMessage `json:"step_update"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return nil
	}
	if err := w.budget.Reserve(len(line) + len(head.Event)); err != nil {
		return err
	}
	raw := make([]byte, len(line))
	copy(raw, line)
	ev := Event{Type: head.Event, Raw: raw}
	var err error
	if w.events, err = retention.Append(w.budget, w.events, ev); err != nil {
		return err
	}
	if w.convID == "" {
		w.convID = head.ConversationID
	}
	switch head.Event {
	case "result":
		var body resultBody
		if err := json.Unmarshal(head.Result, &body); err != nil {
			return fmt.Errorf("keel/exec/agy: decode result event: %w", err)
		}
		size := len(body.ConversationID) + len(body.Status) + len(body.Response) + len(body.Error) +
			len(body.FinishedReason) + cap(body.StructuredOutput)
		for _, d := range body.DeniedActions {
			size += len(d.Action) + len(d.DisplayName)
		}
		if err := w.budget.Reserve(size); err != nil {
			return err
		}
		w.budget.Release(w.resSize)
		w.resSize, w.final, w.hasRes = size, body, true
		if w.convID == "" {
			w.convID = body.ConversationID
		}
	case "step_update":
		w.progress(head.StepUpdate)
	}
	if w.onEvent != nil {
		w.onEvent(ev)
	}
	return nil
}

// stepUpdate is the wire shape of a step_update event's object.
type stepUpdate struct {
	StepIndex int    `json:"step_index"`
	State     string `json:"state"`
	StepType  string `json:"step_type"`
	ToolName  string `json:"tool_name"`
	TextDelta string `json:"text_delta"`
	ToolInfo  struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"tool_info"`
}

// denyRulePrefix starts the tool error message agy 1.6.4 reports when a
// caller deny rule blocked a tool call. Such a hit is not a denied action.
const denyRulePrefix = "permission check failed"

// progress logs one `agy progress` record per step_update that reaches DONE
// or ERROR, with the text aggregated per step_index. An ERROR step logs at
// Warn; a caller deny-rule hit is one of them and never counts as a denial.
//
// DHF-REQ: keel/requirement-233
func (w *streamWriter) progress(raw json.RawMessage) {
	var su stepUpdate
	if json.Unmarshal(raw, &su) != nil {
		return
	}
	st := w.steps[su.StepIndex]
	if st == nil {
		st = &stepText{}
		w.steps[su.StepIndex] = st
	}
	if len(st.text) <= detailLimit {
		// Only the logged prefix is kept: the log trims the text anyway.
		st.text = append(st.text, su.TextDelta...)
	}
	if su.State != "DONE" && su.State != "ERROR" {
		return
	}
	attrs := []any{"step_index", su.StepIndex, "step_type", su.StepType, "state", su.State}
	if su.ToolName != "" {
		attrs = append(attrs, "tool_name", su.ToolName)
	}
	if len(st.text) > 0 {
		attrs = append(attrs, "text", trimDetail(w.redact(string(st.text))))
	}
	delete(w.steps, su.StepIndex)
	if su.State == "ERROR" {
		if msg := su.ToolInfo.Error.Message; msg != "" {
			attrs = append(attrs, "error", trimDetail(w.redact(msg)))
			if strings.HasPrefix(msg, denyRulePrefix) {
				attrs = append(attrs, "deny_rule_hit", true)
			}
		}
		w.logger.Warn("agy progress", attrs...)
		return
	}
	w.logger.Info("agy progress", attrs...)
}

// result builds the Result fields decoded from the stream.
func (w *streamWriter) result() *Result {
	res := &Result{Events: w.events, ConversationID: w.convID}
	for i := len(res.Events) - 1; i >= 0; i-- {
		if res.Events[i].Type == "result" {
			res.Final = &res.Events[i]
			break
		}
	}
	if !w.hasRes {
		return res
	}
	b := w.final
	res.Text = b.Response
	res.Status = Status(b.Status)
	res.FinishedReason = b.FinishedReason
	res.NumTurns = b.NumTurns
	res.Duration = time.Duration(b.DurationSeconds * float64(time.Second))
	res.Usage = b.Usage
	if len(b.StructuredOutput) > 0 && string(b.StructuredOutput) != "null" {
		res.StructuredOutput = b.StructuredOutput
	}
	res.Denials = b.DeniedActions
	return res
}

// failureDetail names the result's own error text for the run error.
func (w *streamWriter) failureDetail(res *Result) string {
	if !w.hasRes {
		return ""
	}
	detail := fmt.Sprintf(" (status %s", res.Status)
	if res.FinishedReason != "" {
		detail += ", finished_reason " + res.FinishedReason
	}
	if w.final.Error != "" {
		detail += ": " + trimDetail(w.redact(w.final.Error))
	}
	return detail + ")"
}

// agyAuthFailedText is the result error agy 1.6.4 reports for a run that
// has no usable login.
const agyAuthFailedText = "authentication failed or timed out"

// authFailed reports whether the last result event failed with agy's
// authentication failure.
//
// DHF-REQ: keel/requirement-235 (keel/ac-1138)
func (w *streamWriter) authFailed() bool {
	return w.hasRes && w.final.Status != string(StatusSuccess) && strings.Contains(w.final.Error, agyAuthFailedText)
}

// agyErrorPrefix starts the stderr line that carries agy's error object.
const agyErrorPrefix = "AGY_ERROR:"

// decodeCLIError decodes the last AGY_ERROR stderr line. Every field but
// status is optional. A line that does not decode, or decodes without a
// status, is logged at Warn and ignored.
//
// DHF-REQ: keel/requirement-233 (keel/ac-1124)
func decodeCLIError(stderr []byte, logger procexec.Logger, redact func(string) string) *CLIError {
	var found *CLIError
	for _, line := range bytes.Split(stderr, []byte("\n")) {
		line = bytes.TrimSpace(line)
		rest, ok := bytes.CutPrefix(line, []byte(agyErrorPrefix))
		if !ok {
			continue
		}
		var e CLIError
		if err := json.Unmarshal(bytes.TrimSpace(rest), &e); err != nil || e.Status == "" {
			reason := "no status"
			if err != nil {
				reason = err.Error()
			}
			logger.Warn("agy AGY_ERROR line does not decode; CLIError left nil",
				"reason", reason, "line", trimDetail(redact(string(line))))
			continue
		}
		found = &e
	}
	return found
}

// detailLimit is the length at which curated detail text is trimmed.
const detailLimit = 160

func trimDetail(s string) string {
	s = string(bytes.TrimSpace([]byte(s)))
	if len(s) <= detailLimit {
		return s
	}
	return s[:detailLimit] + "..."
}
