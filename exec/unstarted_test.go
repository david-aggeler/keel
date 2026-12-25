package exec_test

import (
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-TEST: keel/requirement-218, keel/ac-1088
func TestWaitProcessNotStarted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		process *procexec.Process
	}{{"nil", nil}, {"zero", &procexec.Process{}}} {
		t.Run(tc.name, func(t *testing.T) {
			type waitOutcome struct {
				result procexec.Result
				err    error
			}
			// The goroutine only sends; every assertion runs on the test
			// goroutine, so a Wait that outlives the timeout cannot report
			// on a test that already finished.
			done := make(chan waitOutcome, 1)
			go func() {
				result, err := tc.process.Wait()
				done <- waitOutcome{result, err}
			}()
			var got waitOutcome
			select {
			case got = <-done:
			case <-time.After(time.Second):
				t.Fatal("Wait did not return within one second")
			}
			want := procexec.Result{ExitCode: -1, StdoutBytes: -1, StderrBytes: -1}
			if got.result != want || got.err == nil || got.err.Error() != "keel/exec: process not started" {
				t.Errorf("Wait() = %+v, %v; want %+v and process not started", got.result, got.err, want)
			}
			if facts, ok := procexec.ResultOf(got.err); ok || facts != (procexec.Result{}) {
				t.Errorf("error before start carries a run: %v, %v", facts, ok)
			}
		})
	}
}
