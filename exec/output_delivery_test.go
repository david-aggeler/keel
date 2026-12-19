package exec_test

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-TEST: keel/requirement-150, keel/ac-948
func TestCallerWritersReceiveVerbatimStreams(t *testing.T) {
	for _, logging := range []bool{false, true} {
		t.Run(map[bool]string{false: "silent", true: "logged"}[logging], func(t *testing.T) {
			var stdout, stderr, logs bytes.Buffer
			req := procexec.Request{Program: "sh", Args: []string{"-c", `printf 'out\000\377\r\nlast'; printf 'err\001\376\r\nfinal' >&2`}, Stdout: &stdout, Stderr: &stderr}
			if logging {
				req.Logger = loggerWithTask(&logs)
			}
			p, err := procexec.ProcessStart(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Wait(); err != nil {
				t.Fatal(err)
			}
			if stdout.String() != "out\x00\xff\r\nlast" || stderr.String() != "err\x01\xfe\r\nfinal" {
				t.Fatalf("streams changed: stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}
}

// DHF-TEST: keel/requirement-150, keel/ac-949, keel/ac-950
func TestLoggingAndFailureTailAreIndependentOfWriter(t *testing.T) {
	var expected []map[string]any
	for _, shape := range []string{"buffer", "capture", "nil", "discard"} {
		t.Run(shape, func(t *testing.T) {
			var output, logs bytes.Buffer
			var writer io.Writer
			switch shape {
			case "buffer":
				writer = &output
			case "capture":
				writer = procexec.NewCapture(1024)
			case "discard":
				writer = io.Discard
			}
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{
				Program: "sh", Args: []string{"-c", "printf 'one\ntwo\nthree\n'; exit 7"}, Stdout: writer, Logger: loggerWithTask(&logs),
			})
			if err != nil {
				t.Fatal(err)
			}
			r, err := p.Wait()
			if err == nil || r.ExitCode != 7 {
				t.Fatalf("exit=%d err=%v", r.ExitCode, err)
			}
			rows := parseJSONLogRecords(t, logs.String())
			var actual []map[string]any
			for _, event := range []string{"process_output", "process_output_tail"} {
				lines := recordsWithEvent(rows, event)
				if len(lines) != 3 {
					t.Fatalf("%s=%v", event, lines)
				}
				for i, row := range lines {
					if row["data"] != []string{"one", "two", "three"}[i] || row["stream"] != "stdout" {
						t.Fatalf("line=%v", row)
					}
					delete(row, "time")
					delete(row, "process_id")
					actual = append(actual, row)
				}
			}
			if expected == nil {
				expected = actual
			} else if !reflect.DeepEqual(actual, expected) {
				t.Fatalf("records differ: %v != %v", actual, expected)
			}
		})
	}
}

// DHF-TEST: keel/requirement-150, keel/ac-951
func TestOutputDocsStateOwnershipAndLimits(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{}
	word := regexp.MustCompile(`(?i)\btee\b`)
	if !word.MatchString("a Tee writer") {
		t.Fatal("vocabulary positive control failed")
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range f.Comments {
			if word.MatchString(group.Text()) {
				t.Errorf("%s contains removed vocabulary: %s", name, group.Text())
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch decl := n.(type) {
			case *ast.GenDecl:
				for _, item := range decl.Specs {
					if spec, ok := item.(*ast.TypeSpec); ok && spec.Name.Name == "Capture" {
						docs["Capture"] = decl.Doc.Text()
					}
				}
			case *ast.FuncDecl:
				if decl.Recv == nil && decl.Name.Name == "NewCapture" {
					docs["NewCapture"] = decl.Doc.Text()
				}
			}
			spec, ok := n.(*ast.TypeSpec)
			if !ok || spec.Name.Name != "Request" {
				return true
			}
			for _, field := range spec.Type.(*ast.StructType).Fields.List {
				for _, n := range field.Names {
					docs[n.Name] = field.Doc.Text()
				}
			}
			return false
		})
	}
	for _, name := range []string{"Stdout", "Stderr"} {
		for _, phrase := range []string{"nil writer", "discards", "memory and liveness", "never returns blocks Wait", "writer error ends the run"} {
			if !strings.Contains(docs[name], phrase) {
				t.Errorf("%s missing %q", name, phrase)
			}
		}
	}
	for _, phrase := range []string{"opt-in volume limit", "N bytes", "N+1", "non-positive"} {
		if !strings.Contains(docs["MaxOutputBytes"], phrase) {
			t.Errorf("MaxOutputBytes missing %q", phrase)
		}
	}
	for name, phrases := range map[string][]string{
		"Capture":    {"bounded output writer", "NewCapture", "zero value uses DefaultMaxOutputBytes"},
		"NewCapture": {"first limit bytes", "non-positive limit", "DefaultMaxOutputBytes", "no unbounded mode", "Exactly limit bytes fit", "exceeds the limit", "ErrOutputLimitExceeded"},
	} {
		for _, phrase := range phrases {
			if !strings.Contains(docs[name], phrase) {
				t.Errorf("%s missing %q", name, phrase)
			}
		}
	}
}
