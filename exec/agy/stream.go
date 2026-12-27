package agy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/retention"
)

// streamWriter decodes agy's NDJSON stdout incrementally.
//
// DHF-REQ: keel/requirement-233, keel/requirement-204
type streamWriter struct {
	redact  func(string) string
	logger  procexec.Logger
	budget  *retention.Budget
	onEvent func(Event)
	lines   retention.Lines
	events  []Event
	final   resultBody
	hasRes  bool
	resSize int
	convID  string
	steps   map[int]*stepText
	err     error
}

// stepText aggregates the text_delta of one step_index.
type stepText struct {
	text []byte
}

func (w *streamWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.lines.Write(w.budget, p, fmt.Errorf("line too long"), w.consumeLine)
	w.err = err
	return n, err
}

// Err flushes a trailing partial line and returns the first decode or budget
// error.
func (w *streamWriter) Err() error {
	if w.err == nil {
		w.err = w.lines.Flush(w.budget, w.consumeLine)
	}
	return w.err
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
			return fmt.Errorf("decode result event: %w", err)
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

// progress is the curated progress log of one step_update.
func (w *streamWriter) progress(raw json.RawMessage) {}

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

func (w *streamWriter) authFailed() bool { return false }

// decodeCLIError decodes the AGY_ERROR stderr line.
func decodeCLIError(stderr []byte, logger procexec.Logger, redact func(string) string) *CLIError {
	return nil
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
