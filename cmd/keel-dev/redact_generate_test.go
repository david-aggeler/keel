package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestRedactGenerateReadsOnlyKeelRecords(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".logs")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data := "{\"service\":\"keel-dev\",\"msg\":\"process start /home/private\",\"elapsed_ms\":2}\n" +
		"{\"service\":\"consumer-private\",\"msg\":\"do not copy this\"}\n" +
		"{\"service\":\"keel-demo\",\"msg\":\"" + strings.Repeat("x", 65537) + "\",\"ok\":true}\n"
	if err := os.WriteFile(filepath.Join(dir, "runs.jsonl"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), nil, root)
	if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
		t.Fatalf("redact-generate: %v", err)
	}
	for _, want := range []string{"files=1", "records=3", "foreign=1", "count=2", "over_64_kib=1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %s: %s", want, out.String())
		}
	}
	path := filepath.Join(root, "internal", "redactdata", "testdata", "templates.txt")
	template, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(template, []byte("Source: .logs/*.jsonl\nRegeneration command: keel-dev testdata redact-generate\nReviewed-by:\n")) {
		t.Fatal("missing template provenance headers")
	}
	for _, private := range []string{"/home/private", "consumer-private", "do not copy", strings.Repeat("x", 30)} {
		if bytes.Contains(template, []byte(private)) {
			t.Fatal("template retained a source value")
		}
	}
}

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestRedactGenerateSkipsMalformedLines(t *testing.T) {
	for i, malformed := range []string{`{"private-content":`, `null`, `[]`, `"private-content"`, `42`, `true`, `{} {}`, ``} {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".logs")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			first := `{"service":"keel-dev","msg":"start"}`
			last := `{"service":"keel-demo","msg":"end","elapsed_ms":123}`
			path := filepath.Join(dir, "a.jsonl")
			input := first + "\n" + malformed + "\n" + `{"service":"foreign","msg":"private-content"}` + "\n" + `{"private-content":`
			for name, data := range map[string]string{"a.jsonl": input, "b.jsonl": last + "\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), nil, root)
			if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
				t.Fatalf("generation must survive malformed lines: %v", err)
			}
			for _, want := range []string{"files=2", "records=5", "foreign=1", "malformed=2", "count=2", "file=" + path + " line=2", "file=" + path + " line=4"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output missing %q: %s", want, out.String())
				}
			}
			if strings.Count(out.String(), "level=WARN") != 2 || strings.Contains(out.String(), "private-content") {
				t.Fatalf("warnings must contain locations only: %s", out.String())
			}
			data, err := os.ReadFile(filepath.Join(root, "internal", "redactdata", "testdata", "templates.txt"))
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Lengths struct{ Count, Median, P95, P99, Maximum, Over64KiB int }
				Shapes  []struct{ Service, Message string }
			}
			if err := json.Unmarshal(bytes.SplitN(data, []byte{'\n'}, 4)[3], &report); err != nil {
				t.Fatal(err)
			}
			if report.Lengths.Count != 2 || report.Lengths.Median != len(first) || report.Lengths.P95 != len(last) || report.Lengths.P99 != len(last) || report.Lengths.Maximum != len(last) || report.Lengths.Over64KiB != 0 {
				t.Fatalf("statistics must use valid own-service records: %+v", report.Lengths)
			}
			if len(report.Shapes) != 2 || report.Shapes[0].Service != "keel-demo" || report.Shapes[0].Message != "end" || report.Shapes[1].Service != "keel-dev" || report.Shapes[1].Message != "start" || bytes.Contains(data, []byte("private-content")) {
				t.Fatalf("templates must contain only valid own-service shapes: %s", data)
			}
		})
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1107
func TestRedactGenerateURLShapes(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprint(empty), func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".logs"), 0700); err != nil {
				t.Fatal(err)
			}
			input := `{"service":"keel-dev","msg":"no URLs"}`
			if !empty {
				input = `{"service":"keel-dev","msg":"connect HTTPS://planteduser:plantedpass@plantedhost.invalid:8443/plantedpath/second?token=plantedvalue&page=2#plantedfragment","nested":{"urls":["https://another:pw@other.invalid:443/a/b?page=3&token=x#f","custom://only@h/x?privatekey=v","https://h","https://name@h","https://:value@h","https://name:@h"]}}` + "\n" + `{"service":"foreign","msg":"foreign://h/a/b/c"}`
			}
			if err := os.WriteFile(filepath.Join(root, ".logs", "runs.jsonl"), []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&log, nil)), nil, root)
			run := func() []byte {
				t.Helper()
				if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
					t.Fatal(err)
				}
				b, err := os.ReadFile(filepath.Join(root, "internal", "redactdata", "testdata", "templates.txt"))
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			first := run()
			if !bytes.Equal(first, run()) {
				t.Fatal("rerun changed bytes")
			}
			var report struct {
				URLs []struct {
					Scheme, Userinfo string
					Port             bool
					Depth            int
					Keys             []string
					Fragment         bool
				} `json:"url_shapes"`
			}
			if err := json.Unmarshal(bytes.SplitN(first, []byte{'\n'}, 4)[3], &report); err != nil {
				t.Fatal(err)
			}
			if empty {
				if len(report.URLs) != 0 || !strings.Contains(log.String(), "no URLs found") {
					t.Fatalf("missing empty result/log: %s", log.String())
				}
				return
			}
			if len(report.URLs) != 6 {
				t.Fatalf("want six distinct URL shapes, got %s", first)
			}
			seen := map[string]bool{}
			for _, u := range report.URLs {
				seen[u.Userinfo] = true
				if u.Userinfo == "user-password" {
					if u.Scheme != "https" || !u.Port || u.Depth != 2 || !u.Fragment || strings.Join(u.Keys, ",") != "page,token" {
						t.Fatalf("incorrect shape: %+v", u)
					}
				}
				if u.Scheme == "<scheme>" && (u.Userinfo != "user" || strings.Join(u.Keys, ",") != "<key>") {
					t.Fatalf("incorrect placeholders: %+v", u)
				}
			}
			for _, form := range []string{"none", "user", "user-password", "token-only", "user-empty-password"} {
				if !seen[form] {
					t.Errorf("missing %s", form)
				}
			}
			for _, value := range []string{"plantedhost", "plantedpath", "planteduser", "plantedpass", "plantedvalue", "plantedfragment", "privatekey", "foreign://"} {
				if !strings.Contains(input, value) {
					t.Fatal("invalid positive control")
				}
				if bytes.Contains(first, []byte(value)) {
					t.Errorf("retained source value %s", value)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1107
func TestRedactGenerateURLBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		depth       int
		keys        string
		userinfo    string
		port        bool
		count       int
	}{
		{"ipv6", `"https://[::1]"`, 0, "", "none", false, 1},
		{"path", `"https://h/a/)"`, 2, "", "none", false, 1},
		{"query", `"https://h/?token)"`, 0, "<key>", "none", false, 1},
		{"prose", `"connect (https://[::1])"`, 0, "", "none", false, 1},
		{"apostrophe-path", `"https://h/a/'/b"`, 3, "", "none", false, 1},
		{"apostrophe-query", `"https://h/?token'=v"`, 0, "<key>", "none", false, 1},
		{"apostrophe-userinfo", `"https://alice:pa'ss@example.com/a"`, 1, "", "user-password", false, 1},
		{"quoted-prose", `"connect 'https://h/a' now"`, 1, "", "none", false, 1},
		{"number", `{"url":"https://h/a","n":1e400}`, 1, "", "none", false, 1},
		{"prose-period", `"connect (https://example.com:8443)."`, 0, "", "none", true, 1},
		{"prose-comma", `"connect (https://example.com:8443), next"`, 0, "", "none", true, 1},
		{"unicode-space", `"https://h:443 next"`, 0, "", "none", true, 1},
		{"unicode-line", `"https://h:443 next"`, 0, "", "none", true, 1},
		{"unicode-two", `"https://h:443\u00a0https://h:443/a"`, 0, "", "none", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".logs"), 0700); err != nil {
				t.Fatal(err)
			}
			input := `{"service":"keel-dev","msg":"ok","nested":` + tc.value + "}"
			if err := os.WriteFile(filepath.Join(root, ".logs", "runs.jsonl"), []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&log, nil)), nil, root)
			if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(root, "internal", "redactdata", "testdata", "templates.txt"))
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				URLs []struct {
					Scheme, Userinfo string
					Port             bool
					Depth            int
					Keys             []string
					Fragment         bool
				} `json:"url_shapes"`
			}
			if err := json.Unmarshal(bytes.SplitN(data, []byte{'\n'}, 4)[3], &report); err != nil {
				t.Fatal(err)
			}
			if len(report.URLs) != tc.count {
				t.Fatalf("unexpected URL shape count: %s", data)
			}
			u := report.URLs[0]
			if u.Scheme != "https" || u.Userinfo != tc.userinfo || u.Port != tc.port || u.Depth != tc.depth || strings.Join(u.Keys, ",") != tc.keys || u.Fragment {
				t.Fatalf("incorrect shape: %+v", u)
			}
		})
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestRedactGenerateSecretFixtures(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".logs", "runs.jsonl"), []byte(`{"service":"keel-dev","msg":"https://example.com/p?sig=synthetic"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), nil, root)
	if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "secret", "testdata", "generated.txt")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"Source:", "Regeneration command:", "Reviewed-by:", "[REDACTED", "url_shapes", "docker", "kubernetes", "q7Zx"} {
		if !bytes.Contains(first, []byte(part)) {
			t.Errorf("missing %s", part)
		}
	}
	if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("secret fixture regeneration changed bytes")
	}
}
