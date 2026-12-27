package agent

import "testing"

// TestMatrix_KeyedByVerifiedVersion: each committed matrix row carries the
// verified CLI version of the matrix of keel/requirement-232.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1117)
func TestMatrix_KeyedByVerifiedVersion(t *testing.T) {
	want := map[string]string{nameClaude: "2.1.352", nameCodex: "0.179.0", nameAgy: "1.6.4"}
	if len(matrix) != len(want) {
		t.Fatalf("matrix rows = %d, want %d", len(matrix), len(want))
	}
	for name, v := range want {
		if got := matrix[name].verifiedVersion; got != v {
			t.Errorf("%s verified version = %q, want %q", name, got, v)
		}
	}
}
