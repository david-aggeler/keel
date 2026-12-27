package agentrecord

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// CheckReplayTests checks that every committed case directory
// testdata/recorded/<cli>/<case>/ has a replay test: a _test.go file directly
// in the adapter package exec/<cli> that names the case directory as the
// quoted Go string "<case>". files are the module-relative slash paths of the
// tracked tree, root the module root. The error names every <cli>/<case>
// that no such file names.
//
// DHF-REQ: keel/requirement-238 (keel/ac-1187)
func CheckReplayTests(root string, files []string) error {
	prefix := RecordedDir + "/"
	caseDirs := map[string]bool{}
	tests := map[string][]string{}
	for _, f := range files {
		if rel, ok := strings.CutPrefix(f, prefix); ok {
			if dir, _ := path.Split(rel); strings.Count(dir, "/") == 2 {
				caseDirs[strings.TrimSuffix(dir, "/")] = true
			}
			continue
		}
		dir, name := path.Split(f)
		if cli, ok := strings.CutPrefix(strings.TrimSuffix(dir, "/"), "exec/"); ok && !strings.Contains(cli, "/") && strings.HasSuffix(name, "_test.go") {
			tests[cli] = append(tests[cli], f)
		}
	}
	sources := map[string]string{}
	var problems []string
	for cli, list := range tests {
		var b strings.Builder
		for _, f := range list {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", f, err))
				continue
			}
			b.Write(data)
			b.WriteByte('\n')
		}
		sources[cli] = b.String()
	}
	dirs := make([]string, 0, len(caseDirs))
	for d := range caseDirs {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		cli, name, _ := strings.Cut(d, "/")
		if !strings.Contains(sources[cli], `"`+name+`"`) {
			problems = append(problems, fmt.Sprintf("%s: no test in exec/%s names this recorded case", d, cli))
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		return errors.New("keel/agentrecord: recorded fixture replay check failed:\n  " + strings.Join(problems, "\n  "))
	}
	return nil
}
