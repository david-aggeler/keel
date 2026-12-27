package agentrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// readmeLines are the provenance lines testdata/recorded/README.md carries.
var readmeLines = []string{"Source:", "Regeneration command:", "Reviewed-by:"}

// CheckFiles checks the fixture set: files are the module-relative slash
// paths of the tracked tree, root the module root. Every case directory has a
// complete manifest and the stream files of its kind, each JSONL line is
// valid JSON, the README carries its provenance lines, the keel/redact
// default rules and the home path, host name, user name and temporary
// directory of this box find
// nothing in any file, and every planted case of
// keel/requirement-238 has a directory. The error names every defect.
//
// DHF-REQ: keel/requirement-238 (keel/ac-1158, keel/ac-1159)
func CheckFiles(root string, files []string) error {
	prefix := RecordedDir + "/"
	caseFiles := map[string]map[string]bool{}
	var problems []string
	readme := false
	box := boxLiterals()
	for _, f := range files {
		if !strings.HasPrefix(f, prefix) {
			continue
		}
		rel := strings.TrimPrefix(f, prefix)
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if kinds := Findings(data, box); len(kinds) > 0 {
			problems = append(problems, fmt.Sprintf("%s: redact.Default() finds %s", rel, strings.Join(kinds, ", ")))
		}
		if rel == "README.md" {
			readme = true
			for _, want := range readmeLines {
				if !hasLinePrefix(data, want) {
					problems = append(problems, "README.md: no "+want+" line")
				}
			}
			continue
		}
		dir, name := path.Split(rel)
		dir = strings.TrimSuffix(dir, "/")
		if strings.Count(dir, "/") != 1 {
			problems = append(problems, rel+": not under <cli>/<case>/")
			continue
		}
		if caseFiles[dir] == nil {
			caseFiles[dir] = map[string]bool{}
		}
		caseFiles[dir][name] = true
		if trimmed := bytes.TrimRight(data, "\n"); strings.HasSuffix(name, ".jsonl") && len(trimmed) > 0 {
			for i, line := range bytes.Split(trimmed, []byte("\n")) {
				if !json.Valid(line) {
					problems = append(problems, fmt.Sprintf("%s/%s line %d: not valid JSON", dir, name, i+1))
				}
			}
		}
	}
	if !readme {
		problems = append(problems, "README.md: missing")
	}
	dirs := make([]string, 0, len(caseFiles))
	for d := range caseFiles {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		problems = append(problems, checkCase(root, d, caseFiles[d])...)
	}
	for _, c := range cases {
		if caseFiles[c.CLI+"/"+c.Name] == nil {
			problems = append(problems, fmt.Sprintf("%s/%s: planted case has no directory under %s", c.CLI, c.Name, RecordedDir))
		}
	}
	if len(problems) > 0 {
		return errors.New("keel/agentrecord: recorded fixture check failed:\n  " + strings.Join(problems, "\n  "))
	}
	return nil
}

func checkCase(root, dir string, present map[string]bool) []string {
	if !present["manifest.json"] {
		return []string{dir + ": missing manifest.json"}
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(RecordedDir), filepath.FromSlash(dir), "manifest.json"))
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", dir, err)}
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return []string{fmt.Sprintf("%s: manifest.json: %v", dir, err)}
	}
	var problems []string
	for key, v := range map[string]string{"cli": m.CLI, "cli_version": m.CLIVersion, "case": m.Case, "recorded_at": m.RecordedAt,
		"source": m.Source, "regeneration_command": m.RegenerationCommand, "reviewed_by": m.ReviewedBy} {
		if strings.TrimSpace(v) == "" {
			problems = append(problems, dir+": manifest.json "+key+" is empty")
		}
	}
	sort.Strings(problems)
	if m.CLI+"/"+m.Case != dir && m.CLI != "" && m.Case != "" {
		problems = append(problems, dir+": manifest.json names "+m.CLI+"/"+m.Case)
	}
	want, ok := streamFiles[m.Kind]
	if !ok {
		return append(problems, fmt.Sprintf("%s: manifest.json kind %q is not run, exchange or commands", dir, m.Kind))
	}
	for _, f := range want {
		if !present[f] {
			problems = append(problems, dir+": missing "+f)
		}
	}
	return problems
}

func hasLinePrefix(data []byte, prefix string) bool {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return true
		}
	}
	return false
}

// genericTempDirs are system temporary directories every box has. They
// identify no host, so they are never a host-identity literal.
var genericTempDirs = map[string]bool{"/": true, "/tmp": true, "/var/tmp": true, "/private/tmp": true, "/dev/shm": true}

// boxLiterals are the home path, host name, user name and temporary
// directory of the running box. The temporary directory counts only when it
// is specific to this box: with TMPDIR unset or set to a generic system path
// such as /tmp, the fixture check and the second pass give the same result.
func boxLiterals() []Literal {
	tmp := os.TempDir()
	l := appendTempLiteral(nil, tmp)
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		l = appendTempLiteral(l, resolved)
	}
	if home, err := os.UserHomeDir(); err == nil {
		l = append(l, Literal{home, "<home>"})
	}
	if host, err := os.Hostname(); err == nil {
		l = append(l, Literal{host, "<host>"})
	}
	if u, err := user.Current(); err == nil {
		l = append(l, Literal{u.Username, "<user>"})
	}
	return l
}

func appendTempLiteral(l []Literal, dir string) []Literal {
	dir = filepath.Clean(dir)
	if genericTempDirs[dir] {
		return l
	}
	for _, have := range l {
		if have.Value == dir {
			return l
		}
	}
	return append(l, Literal{dir, "<tmp>"})
}
