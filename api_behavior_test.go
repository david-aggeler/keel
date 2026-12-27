package keel_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/cli"
	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/secret"
	"github.com/david-aggeler/keel/term"
	"github.com/david-aggeler/keel/testbridge"
	"github.com/david-aggeler/keel/vscode"
)

// DHF-TEST: keel/requirement-33, keel/ac-1080
func TestPublicDefaultsAreIndependent(t *testing.T) {
	for name, fn := range map[string]any{"term.DefaultSize": term.DefaultSize, "vscode.DisplayClassOrder": vscode.DisplayClassOrder} {
		t.Run(name, func(t *testing.T) {
			f := reflect.ValueOf(fn)
			if f.Kind() != reflect.Func {
				t.Fatalf("%s is %s, want function", name, f.Kind())
			}
			first := f.Call(nil)[0]
			before := f.Call(nil)[0].Interface()
			// A non-slice result is returned by value, so a caller cannot
			// mutate the default through it; only a shared slice can leak.
			if first.Kind() == reflect.Slice {
				if first.Len() == 0 {
					t.Fatal("default list is empty")
				}
				first.Index(0).Set(reflect.Zero(first.Type().Elem()))
			}
			if got := f.Call(nil)[0].Interface(); !reflect.DeepEqual(got, before) {
				t.Fatalf("default changed: %v -> %v", before, got)
			}
		})
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1081
func TestPublicErrorPointers(t *testing.T) {
	errorType := reflect.TypeFor[error]()
	for _, typ := range []reflect.Type{reflect.TypeFor[logging.OperationalError](), reflect.TypeFor[cli.UsageError](), reflect.TypeFor[testbridge.RunError]()} {
		if typ.Implements(errorType) {
			t.Errorf("%s implements error as a value", typ)
		}
		ptr := reflect.PointerTo(typ)
		if !ptr.Implements(errorType) {
			t.Errorf("%s does not implement error", ptr)
		}
		method, ok := ptr.MethodByName("ExitCode")
		if !ok || method.Type.NumOut() != 1 || method.Type.Out(0).Kind() != reflect.Int {
			t.Errorf("%s needs ExitCode() int", ptr)
		}
	}
	if reflect.TypeOf(cli.NewUsageError("bad flag")).Kind() != reflect.Pointer {
		t.Error("NewUsageError must return a pointer")
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1079
func TestPublicVocabularyTypes(t *testing.T) {
	for _, tc := range []struct {
		typ         reflect.Type
		field, want string
	}{
		{reflect.TypeFor[procexec.Result](), "KillReason", "KillReason"},
		{reflect.TypeFor[vscode.RunEvent](), "Event", "RunEventKind"},
		{reflect.TypeFor[vscode.RunEvent](), "Source", "RunEventSource"},
		{reflect.TypeFor[vscode.EventStamper](), "Source", "RunEventSource"},
		{reflect.TypeFor[vscode.Finding](), "Severity", "FindingSeverity"},
		{reflect.TypeFor[vscode.Condition](), "Kind", "ConditionKind"},
		{reflect.TypeFor[vscode.ReconcileResult](), "State", "ReconcileState"},
		{reflect.TypeFor[vscode.TestItem](), "Kind", "TestItemKind"},
		{reflect.TypeFor[vscode.DesiredStateRowFacts](), "Action", "DesiredStateAction"},
		{reflect.TypeFor[vscode.DesiredStateRow](), "Action", "DesiredStateAction"},
		{reflect.TypeFor[vscode.DesiredStateRow](), "Status", "DesiredStateStatus"},
	} {
		f, ok := tc.typ.FieldByName(tc.field)
		if !ok || f.Type.Name() != tc.want || f.Type.Kind() != reflect.String {
			t.Errorf("%s.%s: want named string %s, got %v", tc.typ, tc.field, tc.want, f.Type)
		}
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1079
func TestWireVocabularyConstants(t *testing.T) {
	for _, tc := range []struct {
		value any
		wire  string
	}{
		{vscode.RunEventKindRunStarted, "run_started"}, {vscode.RunEventKindTestStarted, "test_started"},
		{vscode.RunEventKindOutput, "output"}, {vscode.RunEventKindPassed, "passed"},
		{vscode.RunEventKindFailed, "failed"}, {vscode.RunEventKindErrored, "errored"},
		{vscode.RunEventKindCancelled, "cancelled"}, {vscode.RunEventKindSkipped, "skipped"},
		{vscode.RunEventKindCleared, "cleared"}, {vscode.RunEventKindArtifact, "artifact"},
		{vscode.RunEventKindRunFinished, "run_finished"},
		{vscode.RunEventSourceVSCode, "vscode"}, {vscode.RunEventSourceExternal, "external"}, {vscode.RunEventSourceEditor, "editor"},
		{vscode.FindingSeverityError, "error"}, {vscode.FindingSeverityWarning, "warning"},
		{vscode.ConditionKindParseError, "parse_error"}, {vscode.ConditionKindPrerequisiteUnsatisfied, "prerequisite_unsatisfied"},
		{vscode.DesiredStateStatusSatisfied, "satisfied"}, {vscode.DesiredStateStatusBlocked, "blocked"}, {vscode.DesiredStateStatusReconcilable, "reconcilable"},
		{vscode.DesiredStateActionReuse, "reuse"}, {vscode.DesiredStateActionManualSetupRequired, "manual_setup_required"},
		{vscode.DesiredStateActionReconcile, "reconcile"}, {vscode.DesiredStateActionReconcileDuringRun, "reconcile_during_run"},
		{vscode.ReconcileStatePassed, "passed"}, {vscode.ReconcileStateSkipped, "skipped"},
		{vscode.TestItemKindRoot, "root"}, {vscode.TestItemKindLane, "lane"}, {vscode.TestItemKindPackage, "package"},
		{vscode.TestItemKindFile, "file"}, {vscode.TestItemKindSuite, "suite"}, {vscode.TestItemKindTest, "test"},
		{vscode.TestItemKindProject, "project"}, {vscode.TestItemKindGroup, "group"}, {vscode.TestItemKindMaintenance, "maintenance"},
		{procexec.KillReasonWriterError, "writer_error"}, {procexec.KillReasonOutputLimit, "output_limit"}, {procexec.KillReasonContextCancel, "context_cancel"},
	} {
		encoded, err := json.Marshal(tc.value)
		if err != nil || string(encoded) != `"`+tc.wire+`"` {
			t.Errorf("%T: wire=%s want %q, err=%v", tc.value, encoded, tc.wire, err)
		}
	}
	if reflect.TypeOf(vscode.IsRunEvent) != reflect.TypeFor[func(vscode.RunEventKind) bool]() {
		t.Errorf("wrong signature: %T", vscode.IsRunEvent)
	}
	if reflect.TypeOf(vscode.IsTerminalRunEvent) != reflect.TypeFor[func(vscode.RunEventKind) bool]() {
		t.Errorf("wrong signature: %T", vscode.IsTerminalRunEvent)
	}
	if reflect.TypeOf(vscode.IsRunEventSource) != reflect.TypeFor[func(vscode.RunEventSource) bool]() {
		t.Errorf("wrong signature: %T", vscode.IsRunEventSource)
	}
	if reflect.TypeOf(vscode.IsFindingSeverity) != reflect.TypeFor[func(vscode.FindingSeverity) bool]() {
		t.Errorf("wrong signature: %T", vscode.IsFindingSeverity)
	}
	if reflect.TypeOf(vscode.IsConditionKind) != reflect.TypeFor[func(vscode.ConditionKind) bool]() {
		t.Errorf("wrong signature: %T", vscode.IsConditionKind)
	}
	if reflect.TypeOf(vscode.IsDesiredStateAction) != reflect.TypeFor[func(vscode.DesiredStateAction) bool]() {
		t.Errorf("wrong signature: %T", vscode.IsDesiredStateAction)
	}
	if reflect.TypeOf(vscode.StatusEventName) != reflect.TypeFor[func(string) vscode.RunEventKind]() {
		t.Errorf("wrong signature: %T", vscode.StatusEventName)
	}
	if reflect.TypeOf(vscode.MergeStatusEvent) != reflect.TypeFor[func(vscode.RunEventKind, vscode.RunEventKind) vscode.RunEventKind]() {
		t.Errorf("wrong signature: %T", vscode.MergeStatusEvent)
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1080, keel/ac-1081, keel/ac-1085
func TestPublicSourceInvariants(t *testing.T) {
	consumer := regexp.MustCompile("(?i)open" + "brain")
	recordRef := regexp.MustCompile("(?i)open" + "brain/[a-z_]+-[0-9]+")
	for _, dir := range []string{".", "cli", "exec", "exec/agy", "exec/claude", "exec/codex", "lock", "log", "log/logtest", "log/otel", "log/recent", "log/retention", "redact", "redact/redacttest", "secret", "secret/secretcheck", "term", "testbridge", "vscode", "worktree", "worktree/replicate"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for lineNo, line := range strings.Split(string(data), "\n") {
				if strings.Contains(line, "DHF-REQ:") || strings.Contains(line, "DHF-TEST:") {
					continue
				}
				if consumer.MatchString(recordRef.ReplaceAllString(line, "")) {
					t.Errorf("%s:%d names a consumer", file, lineNo+1)
				}
			}
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, data, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					if d.Tok != token.VAR {
						continue
					}
					for _, spec := range d.Specs {
						for _, name := range spec.(*ast.ValueSpec).Names {
							if ast.IsExported(name.Name) && !strings.HasPrefix(name.Name, "Err") && !(dir == "." && name.Name == "BuildNumber") && !(dir == "vscode" && name.Name == "SchemaFS") {
								t.Errorf("%s: exported mutable variable %s", file, name.Name)
							}
						}
					}
				case *ast.FuncDecl:
					if d.Name.Name != "Error" || d.Recv == nil {
						continue
					}
					if r, ok := d.Recv.List[0].Type.(*ast.Ident); ok && ast.IsExported(r.Name) {
						t.Errorf("%s: %s.Error needs pointer receiver", file, r.Name)
					}
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1082, keel/ac-1087
func TestLoggerRedactionAndColorContract(t *testing.T) {
	for _, policy := range []term.ColorPolicy{term.ColorAlways, term.ColorNever} {
		t.Run(policyName(policy), func(t *testing.T) {
			var buf bytes.Buffer
			cfg := logging.Config{Service: "api-contract"}
			v := reflect.ValueOf(&cfg).Elem()
			for name, value := range map[string]any{"Color": policy, "Console": logging.Console(cli.ModeHuman), "ConsoleWriter": &buf} {
				f := v.FieldByName(name)
				if !f.IsValid() {
					t.Fatalf("missing Config.%s", name)
				}
				f.Set(reflect.ValueOf(value))
			}
			logger, err := logging.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := logger.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := logger.RegisterSecret("canary", secret.New("canary-api-0123456789")); err != nil {
				t.Fatal(err)
			}
			if got := logger.Redactor().RedactString("prefix canary-api-0123456789 suffix"); strings.Contains(got, "canary-api-0123456789") {
				t.Fatalf("registered secret visible: %q", got)
			}
			logger.Info("colored record")
			if got := strings.Contains(buf.String(), "\x1b["); got != (policy == term.ColorAlways) {
				t.Fatalf("color present=%v for policy %v: %q", got, policy, buf.String())
			}
		})
	}
	for _, mode := range []cli.Mode{cli.ModeHuman, cli.ModeAI, cli.ModeJSON} {
		var buf bytes.Buffer
		cfg := logging.Config{Console: logging.Console(mode)}
		reflect.ValueOf(&cfg).Elem().FieldByName("ConsoleWriter").Set(reflect.ValueOf(&buf))
		logger, err := logging.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		logger.Info("mode record")
		if err := logger.Close(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "mode record") {
			t.Errorf("mode %q lost record", mode)
		}
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1087
func TestConsoleOfEveryCLIModeIsAConsoleConstant(t *testing.T) {
	// The expected constant per mode comes from ac-1087: each cli.Mode value
	// converts to the log.Console constant of the same name. A conversion
	// that yields any other value would fall through to the human sink, so
	// the mapping is asserted by identity, not by rendered output.
	want := map[cli.Mode]logging.Console{
		cli.ModeHuman: logging.ConsoleHuman,
		cli.ModeAI:    logging.ConsoleAI,
		cli.ModeJSON:  logging.ConsoleJSON,
	}
	for mode, console := range want {
		if got := logging.Console(mode); got != console {
			t.Errorf("logging.Console(%q) = %q, want constant %q", mode, got, console)
		}
	}
}

// DHF-TEST: keel/requirement-33, keel/ac-1085
func TestEmptyServiceNamesLogFilesAfterKeel(t *testing.T) {
	dir := t.TempDir()
	before := time.Now().Format("2006-01-02")
	logger, err := logging.New(logging.Config{TextDir: dir, JSONLDir: dir, Console: logging.ConsoleNone})
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("empty service record")
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	after := time.Now().Format("2006-01-02")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	// Each sink stamps its own date, so across midnight the pair may split
	// between the two days; accept each file against either date.
	accepted := func(name, ext string) bool {
		return name == "keel-"+before+ext || name == "keel-"+after+ext
	}
	var jsonl, text int
	for _, name := range names {
		switch {
		case accepted(name, ".jsonl"):
			jsonl++
		case accepted(name, ".log"):
			text++
		}
	}
	if len(names) != 2 || jsonl != 1 || text != 1 {
		t.Fatalf("log files for empty Service = %v, want keel-<date>.jsonl and keel-<date>.log with date %s or %s", names, before, after)
	}
}

func policyName(p term.ColorPolicy) string {
	if p == term.ColorAlways {
		return "always"
	}
	return "never"
}

// DHF-TEST: keel/requirement-33, keel/ac-1086
func TestProviderNamedSignatures(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("testbridge", "testbridge.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"DesiredStateRowReconciler": "ReconcileDesiredStateRow", "Runner": "Run", "DesiredStateProvider": "DesiredState"}
	for _, decl := range f.Decls {
		d, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range d.Specs {
			s, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			methodName, ok := want[s.Name.Name]
			if !ok {
				continue
			}
			iface, ok := s.Type.(*ast.InterfaceType)
			if !ok {
				t.Fatalf("%s is not an interface", s.Name.Name)
			}
			for _, field := range iface.Methods.List {
				if len(field.Names) == 0 || field.Names[0].Name != methodName {
					continue
				}
				method := field.Type.(*ast.FuncType)
				for _, list := range []*ast.FieldList{method.Params, method.Results} {
					if list == nil {
						continue
					}
					for _, field := range list.List {
						if len(field.Names) == 0 || field.Names[0].Name == "_" {
							t.Errorf("%s.%s has unnamed parameter or result", s.Name.Name, methodName)
						}
					}
				}
				delete(want, s.Name.Name)
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("missing provider methods: %v", want)
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1016
func TestKillReasonFactsRemainStrings(t *testing.T) {
	result := procexec.Result{KillReason: "output_limit", ExitCode: -1}
	if got, ok := result.Facts()["kill_reason"].(string); !ok || got != "output_limit" {
		t.Fatalf("kill_reason must be string output_limit: %v", result.Facts())
	}
	encoded, err := json.Marshal(result.Facts())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(encoded, []byte(`"kill_reason":"output_limit"`)) {
		t.Fatalf("wire facts: %s", encoded)
	}
}
