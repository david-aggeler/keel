package agentrecord

import (
	"strings"
	"testing"
)

// replayTree returns completeTree plus one adapter test file per CLI that
// names every planted case of that CLI as a quoted case directory.
func replayTree() map[string]string {
	tree := completeTree()
	named := map[string][]string{}
	for _, c := range Cases() {
		named[c.CLI] = append(named[c.CLI], `"`+c.Name+`"`)
	}
	for cli, names := range named {
		tree["exec/"+cli+"/replay_test.go"] = "package x\n\nvar cases = []string{" + strings.Join(names, ", ") + "}\n"
	}
	return tree
}

// Every planted case named by a test file of its adapter package: the check
// passes.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1187)
func TestCheckReplayTestsAcceptsNamedCases(t *testing.T) {
	root := t.TempDir()
	if err := CheckReplayTests(root, writeTree(t, root, replayTree())); err != nil {
		t.Fatalf("every case named, check refused: %v", err)
	}
}

// A planted case that no test file of its adapter package names fails the
// check, which names it as <cli>/<case>. A name in another adapter's
// package, or in a non-test file of the right package, does not count.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1187)
func TestCheckReplayTestsNamesEachUnreplayedCase(t *testing.T) {
	for _, name := range plantedCaseNames {
		t.Run(name, func(t *testing.T) {
			cli, caseName, _ := strings.Cut(name, "/")
			tree := replayTree()
			file := "exec/" + cli + "/replay_test.go"
			tree[file] = strings.ReplaceAll(tree[file], `"`+caseName+`"`, `"other"`)
			// The name in a sibling adapter or in production code is no
			// replay test of this adapter.
			tree["exec/"+cli+"/replay.go"] = "package x\n\nconst c = \"" + caseName + "\"\n"
			for _, other := range []string{"claude", "codex", "agy"} {
				if other != cli {
					tree["exec/"+other+"/extra_test.go"] = "package x\n\nconst c = \"" + caseName + "\"\n"
				}
			}
			root := t.TempDir()
			err := CheckReplayTests(root, writeTree(t, root, tree))
			if err == nil || !strings.Contains(err.Error(), name+": no test in exec/"+cli+" names this recorded case") {
				t.Fatalf("unreplayed %s not named: %v", name, err)
			}
		})
	}
}

// Two unreplayed cases are both named in one error.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1187)
func TestCheckReplayTestsNamesEveryUnreplayedCase(t *testing.T) {
	tree := replayTree()
	delete(tree, "exec/agy/replay_test.go")
	root := t.TempDir()
	err := CheckReplayTests(root, writeTree(t, root, tree))
	if err == nil {
		t.Fatal("no agy replay test, check passed")
	}
	for _, c := range Cases() {
		if c.CLI == "agy" && !strings.Contains(err.Error(), "agy/"+c.Name+": no test") {
			t.Errorf("agy/%s not named: %v", c.Name, err)
		}
	}
}
