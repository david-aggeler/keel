package codex

import (
	procexec "github.com/david-aggeler/keel/exec"
	"reflect"
	"testing"
)

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestAdapterProcessFacts(t *testing.T) {
	r, err := runCodexStub(t, []string{`{"type":"result","is_error":false}`}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Process.ExitCode != r.ExitCode || r.Process.StdoutBytes <= 0 || len(r.Process.Facts()) != 5 {
		t.Fatalf("process = %+v", r.Process)
	}
	r, err = runCodexStub(t, []string{`{"type":"result","is_error":false}`}, 3)
	f, ok := procexec.FactsOf(err)
	if !ok || f["exit_code"] != 3 {
		t.Fatal(f, ok, err)
	}
	if r != nil && !reflect.DeepEqual(f, r.Process.Facts()) {
		t.Fatal(f, r.Process)
	}
	_, err = runCodexStub(t, nil, 3)
	if f, ok := procexec.FactsOf(err); !ok || f["exit_code"] != 3 {
		t.Fatal(f, ok, err)
	}
}
