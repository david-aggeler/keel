package claude

import (
	"errors"
	"strings"
	"testing"
	"unsafe"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/retention"
)

// DHF-TEST: keel/requirement-204, keel/ac-937, keel/ac-938
func TestDecoderAggregateCapacityAtRetentionBoundaries(t *testing.T) {
	const limit = 4096
	budget := retention.New(limit)
	w := &claudeStreamWriter{budget: budget}
	stderr := procexec.NewCapture(limit)
	capture := &retention.CaptureWriter{Budget: budget, Capture: stderr}
	highWater := 0
	check := func(lineCapacity int) {
		t.Helper()
		// Observe actual backing storage, independently of reservation counters.
		// resultRaw aliases an event; the typed result and denial inputs do not.
		got := lineCapacity + cap(stderr.Bytes()) + cap(w.events)*int(unsafe.Sizeof(Event{}))
		for _, ev := range w.events {
			got += len(ev.Type) + cap(ev.Raw)
		}
		got += len(w.result.Type) + len(w.result.Result) + cap(w.result.PermissionDenials)*int(unsafe.Sizeof(Denial{}))
		for _, denial := range w.result.PermissionDenials {
			got += len(denial.ToolName) + len(denial.ToolUseID) + cap(denial.ToolInput)
		}
		highWater = max(highWater, got)
		if got > limit {
			t.Fatalf("retained capacity=%d exceeds budget=%d (line capacity=%d)", got, limit, lineCapacity)
		}
	}
	// Wrap the decoder's actual consume boundary to include its borrowed line,
	// before Lines releases that temporary reservation. Both a complete event
	// and an EOF-flushed terminal event retain independent denial allocations.
	var lines retention.Lines
	consume := func(p []byte) error {
		err := w.consumeLine(p)
		check(cap(p))
		return err
	}
	denial := `{"tool_name":"Read","tool_use_id":"id","tool_input":null}`
	event := `{"type":"result","result":"ok","permission_denials":[` + strings.TrimSuffix(strings.Repeat(denial+",", 8), ",") + `]}`
	for _, chunk := range []string{event + "\n", event[:20], event[20:]} {
		if _, err := lines.Write(budget, []byte(chunk), errors.New("line too long"), consume); err != nil {
			t.Fatal(err)
		}
	}
	if err := lines.Flush(budget, consume); err != nil {
		t.Fatal(err)
	}
	check(0)
	// Grow stderr in small writes, sampling every retained-capacity change,
	// until the shared budget refuses growth after terminal EOF flush.
	for range limit + 1 {
		_, err := capture.Write([]byte("e"))
		check(0)
		if err != nil {
			if !errors.Is(err, procexec.ErrOutputLimitExceeded) {
				t.Fatal(err)
			}
			t.Logf("aggregate retained-capacity high water=%d budget=%d", highWater, limit)
			return
		}
	}
	t.Fatal("stderr never exhausted the shared budget")
}
