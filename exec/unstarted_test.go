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
			done := make(chan struct{}, 1)
			go func() {
				defer func() { done <- struct{}{} }()
				result, err := tc.process.Wait()
				want := procexec.Result{ExitCode: -1, StdoutBytes: -1, StderrBytes: -1}
				if result != want || err == nil || err.Error() != "keel/exec: process not started" {
					t.Errorf("Wait() = %+v, %v; want %+v and process not started", result, err, want)
				}
				if facts, ok := procexec.ResultOf(err); ok || facts != (procexec.Result{}) {
					t.Errorf("error before start carries a run: %v, %v", facts, ok)
				}
			}()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("Wait did not return within one second")
			}
		})
	}
}
