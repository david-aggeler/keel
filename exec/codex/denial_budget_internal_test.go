package codex

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/david-aggeler/keel/exec/internal/retention"
)

// TestDenialChargesItsOwnBytesOnly pins what one sandbox denial charges the
// output budget: the Command and Output strings it decodes, plus the Denials
// slice element that holds it. Denial.Raw aliases the event line the decoder
// already charged, so it is not charged again. The control stream is the same
// stream with the denial text replaced by text of equal length, so every other
// retained value charges the same bytes in both runs.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1152), keel/requirement-204
func TestDenialChargesItsOwnBytesOnly(t *testing.T) {
	const control = "Command passed by sandbox"
	if len(control) != len(SandboxDeniedText) {
		t.Fatalf("control text has %d bytes, want %d", len(control), len(SandboxDeniedText))
	}
	feed := func(lines []string) (*Result, int) {
		t.Helper()
		w := &eventStreamWriter{res: &Result{}, budget: retention.New(1 << 20)}
		if _, err := w.Write([]byte(strings.Join(lines, "\n") + "\n")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := w.Err(); err != nil {
			t.Fatalf("Err: %v", err)
		}
		return w.res, w.budget.Used()
	}
	controlLines := make([]string, len(deniedStream))
	for i, l := range deniedStream {
		controlLines[i] = strings.ReplaceAll(l, SandboxDeniedText, control)
	}

	denied, deniedUsed := feed(deniedStream)
	clean, cleanUsed := feed(controlLines)
	if len(denied.Denials) != 2 || len(clean.Denials) != 0 {
		t.Fatalf("Denials = %d and %d, want 2 and 0", len(denied.Denials), len(clean.Denials))
	}
	// Two denials: "touch a" and "touch b", each with the sandbox text as
	// output, and a two-element backing array for the Denials slice.
	want := 2*(len("touch a")+len(SandboxDeniedText)) + 2*int(unsafe.Sizeof(Denial{}))
	if got := deniedUsed - cleanUsed; got != want {
		t.Errorf("two denials charged %d bytes, want %d (Command + Output + slice element each; Raw aliases the charged event line)", got, want)
	}
}
