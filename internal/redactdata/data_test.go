package redactdata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestCommittedTemplatesAndHeaderControls(t *testing.T) {
	paths, err := filepath.Glob("testdata/templates*.txt")
	if err != nil || len(paths) == 0 {
		t.Fatalf("missing committed templates: %v", err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateTemplate(path, data); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		for i, header := range []string{"Source:", "Regeneration command:", "Reviewed-by:"} {
			copyLines := append([]string(nil), lines...)
			copyLines = append(copyLines[:i], copyLines[i+1:]...)
			assertRejectedCopy(t, strings.Join(copyLines, "\n"), header)
		}
		lines[2] = "Reviewed-by:"
		assertRejectedCopy(t, strings.Join(lines, "\n"), "Reviewed-by:")
	}
}

// These controls exercise the same validator as the committed-template gate.
// The engine's Check and its live rule-table comparison are separate units.
// DHF-TEST: keel/requirement-216
func TestPrivacyControls(t *testing.T) {
	for _, value := range []string{
		"consumer-product", "person@example.test", "host.internal", "host.private",
		"/home/person", "/Users/person", "/projects/person",
		"12345678-1234-1234-1234-123456789abc", "abcdef01234567",
	} {
		t.Run(value, func(t *testing.T) {
			data := strings.Replace(string(committedTemplates), `"message": "`, `"message": "`+value+` `, 1)
			line := strings.Count(strings.SplitN(data, `"message":`, 2)[0], "\n") + 1
			reason := "forbidden private shape"
			if value == "consumer-product" {
				reason = "word outside allowlist"
			}
			assertRejectedCopy(t, data, fmt.Sprintf(":%d: %s", line, reason))
		})
	}
	assertRejectedCopy(t, strings.Replace(string(committedTemplates), "Source: .logs/*.jsonl", "Source: /projects/private", 1), "provenance")
}

// DHF-TEST: keel/requirement-216
func TestPrivacyRejectsUnmatchedDecodedText(t *testing.T) {
	for _, value := range []string{`张三`, `\u5f20\u4e09`, `start张三`, `start\u200bend`, `12345`, `<start>`, `start/end`} {
		t.Run(value, func(t *testing.T) {
			data := strings.Replace(string(committedTemplates), `"message": "`, `"message": "`+value, 1)
			line := strings.Count(strings.SplitN(data, `"message":`, 2)[0], "\n") + 1
			assertRejectedCopy(t, data, fmt.Sprintf(":%d: word outside allowlist", line))
		})
	}
}

// DHF-TEST: keel/requirement-216
func TestPrivacyRejectsUnknownNumericFields(t *testing.T) {
	for _, anchor := range []string{`"files":`, `"median":`, `"service":`, `"kind":`} {
		t.Run(anchor, func(t *testing.T) {
			data := strings.Replace(string(committedTemplates), anchor, "\"data\": 123456789012,\n"+anchor, 1)
			line := strings.Count(strings.SplitN(data, `"data": 123456789012`, 2)[0], "\n") + 1
			assertRejectedCopy(t, data, fmt.Sprintf(":%d: invalid template JSON", line))
		})
	}
}

// DHF-TEST: keel/requirement-216
func TestPrivacyRejectsUnconsumedReviewerText(t *testing.T) {
	for _, suffix := range []string{" 张三", "\u200b", "\t", " /", " 12345", "\r"} {
		t.Run(fmt.Sprintf("%q", suffix), func(t *testing.T) {
			lines := strings.Split(string(committedTemplates), "\n")
			lines[2] += suffix
			assertRejectedCopy(t, strings.Join(lines, "\n"), ":3:")
		})
	}
	for _, header := range []string{
		"Reviewed-by: agent:codex 2026-99-20 keel/change_request-346",
		"Reviewed-by: agent:unknown 2026-12-20 keel/change_request-346",
		"Reviewed-by: agent:codex 2026-12-20 keel/change_request-999",
	} {
		lines := strings.Split(string(committedTemplates), "\n")
		lines[2] = header
		assertRejectedCopy(t, strings.Join(lines, "\n"), ":3:")
	}
}

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestCollectRequiresStringMessage(t *testing.T) {
	for _, value := range []string{"null", "42", "true", "{}", "[]", `""`} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.jsonl")
			input := "{\"service\":\"foreign\"}\n{\"service\":\"keel-dev\",\"msg\":" + value + "}\n"
			if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			report, err := Collect(context.Background(), dir)
			if value == `""` {
				if err != nil || report.Lengths.Count != 1 || len(report.Shapes) != 1 || report.Shapes[0].Message != "" {
					t.Fatalf("empty string message: %+v, %v", report, err)
				}
			} else if err == nil || err.Error() != "keel/internal/redactdata: "+path+":2: missing string msg" {
				t.Fatalf("wanted safe located message rejection, got %v", err)
			}
		})
	}
}

func assertRejectedCopy(t *testing.T, data, diagnostic string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "templates.txt")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	copyData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = ValidateTemplate(path, copyData)
	if err == nil || !strings.Contains(err.Error(), path+":") || !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("wanted located rejection for %q, got %v", diagnostic, err)
	}
}

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestGenerateWithoutLogsIsDeterministic(t *testing.T) {
	t.Chdir(t.TempDir()) // No .logs, template directory or repository available.
	a, err := Generate(417)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(417)
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("seeded fixtures differ: %v", err)
	}
	c, err := Generate(418)
	if err != nil || reflect.DeepEqual(a, c) {
		t.Fatalf("seed does not select synthetic values: %v", err)
	}
	if len(a.Records) == 0 || len(a.ChildLines) == 0 {
		t.Fatal("templates did not generate records and child lines")
	}
	for _, line := range a.ChildLines {
		var data []byte
		for _, write := range line.Writes {
			data = append(data, write...)
		}
		if len(line.Spans) == 0 {
			t.Fatalf("%s has no planted span", line.Name)
		}
		for _, span := range line.Spans {
			if span.Start < 0 || span.End > len(data) || span.Start >= span.End || string(data[span.Start:span.End]) != span.Value || span.Marker == "" {
				t.Fatalf("%s has invalid planted metadata", line.Name)
			}
		}
	}
}

// Fixture-owned coverage: deliberately no import or introspection of the engine.
// DHF-TEST: keel/requirement-216
func TestPlantedCaseInventory(t *testing.T) {
	data, err := Generate(1)
	if err != nil {
		t.Fatal(err)
	}
	cases := make(map[string]ChildLine)
	for _, line := range data.ChildLines {
		cases[line.Name] = line
	}
	for _, id := range strings.Fields("url_password url_token_user url_token password_param token_param bearer github_token github_pat gitlab_token anthropic_key openai_key aws_access_key_id google_api_key slack_token stripe_key npm_token pypi_token huggingface_token jwt bcrypt authorization cookie json_member private_key api_key_param") {
		if line, ok := cases["rule/"+id]; !ok || line.Rule != id {
			t.Errorf("missing planted rule %s", id)
		}
	}
	for _, encoding := range strings.Fields("exact query path json_html json base64_0 base64_1 base64_2") {
		if line, ok := cases["encoding/"+encoding]; !ok || line.Encoding != encoding {
			t.Errorf("missing encoding %s", encoding)
		}
	}
	for _, kind := range strings.Fields("credential string message number bool time duration group logvaluer error bytes struct map pointer render_error") {
		if line, ok := cases["kind/"+kind]; !ok || line.Kind != kind || line.Attribute == nil {
			t.Errorf("missing attribute kind %s", kind)
		}
	}
	for _, name := range strings.Fields("split_two split_three line_65535 line_65536 line_65537 across_65536 private_multiline no_final_newline crlf invalid_utf8 stdout stderr existing_markers") {
		if _, ok := cases["boundary/"+name]; !ok {
			t.Errorf("missing boundary %s", name)
		}
	}
	for name, length := range map[string]int{"line_65535": 65535, "line_65536": 65536, "line_65537": 65537} {
		if got := len(bytes.TrimSuffix(bytes.Join(cases["boundary/"+name].Writes, nil), []byte{'\n'})); got != length {
			t.Errorf("%s: length %d, want %d", name, got, length)
		}
	}
	for name, count := range map[string]int{"split_two": 2, "split_three": 3} {
		line := cases["boundary/"+name]
		if len(line.Writes) != count {
			t.Errorf("%s: wanted %d writes", name, count)
		}
		boundary := 0
		for _, write := range line.Writes[:len(line.Writes)-1] {
			boundary += len(write)
			if boundary <= line.Spans[0].Start || boundary >= line.Spans[0].End {
				t.Errorf("%s: write does not divide secret", name)
			}
		}
	}
	span := cases["boundary/across_65536"].Spans[0]
	if span.Start >= 65536 || span.End <= 65536 {
		t.Fatal("secret does not cross byte 65536")
	}
	if err := cases["kind/error"].Attribute.(error); err.Error() != cases["kind/error"].Spans[0].Value {
		t.Fatal("error does not contain its planted value")
	}
	if value := cases["kind/logvaluer"].Attribute.(slog.LogValuer).LogValue().String(); value != cases["kind/logvaluer"].Spans[0].Value {
		t.Fatal("LogValuer does not resolve to its planted value")
	}
	if value := fmt.Sprint(cases["kind/render_error"].Attribute); !strings.Contains(value, "PANIC") {
		t.Fatal("render-error fixture does not panic when rendered")
	}
}

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestCollectRecognizesExactFirstPartyServiceNames(t *testing.T) {
	dir := t.TempDir()
	input := "{\"service\":\"keel-demo-dev\",\"msg\":\"start\"}\n" +
		"{\"service\":\"keel-dev-copy\",\"msg\":\"skip\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.jsonl"), []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Collect(context.Background(), dir)
	if err != nil || report.Lengths.Count != 1 || report.Foreign != 1 || report.Shapes[0].Service != "keel-demo-dev" {
		t.Fatalf("first-party services: %+v, %v", report, err)
	}
}

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestCollectStatisticsAndTypedAttributes(t *testing.T) {
	dir := t.TempDir()
	// Odd count makes the nearest-rank median unambiguous. Byte lengths of
	// these literal records (without their line endings) are the oracle.
	lines := []string{
		`{"service":"keel-dev","msg":"start"}`,
		`{"service":"keel-demo","msg":"end","data":[],"err":null}`,
		`{"service":"keel-dev","msg":"output","data":{},"error":true,"elapsed_ms":3}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "a.jsonl"), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Collect(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if report.Files != 1 || report.Records != 3 || report.Lengths.Count != 3 || report.Lengths.Median != len(lines[1]) || report.Lengths.P95 != len(lines[2]) || report.Lengths.P99 != len(lines[2]) || report.Lengths.Maximum != len(lines[2]) {
		t.Fatalf("bad statistics: %+v", report)
	}
	body, err := Render(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"<array>", "<null>", "<object>", "<bool>", "<number>"} {
		if !bytes.Contains(body, []byte(kind)) {
			t.Errorf("missing %s", kind)
		}
	}
	var roundtrip Report
	if err := json.Unmarshal(bytes.SplitN(body, []byte{'\n'}, 4)[3], &roundtrip); err != nil || !reflect.DeepEqual(report, roundtrip) {
		t.Fatalf("report round trip: %v", err)
	}
}

// DHF-TEST: keel/requirement-216
func TestCollectRejectsMissingMalformedAndForeignOnlyInput(t *testing.T) {
	dir := t.TempDir()
	if _, err := Collect(context.Background(), dir); err == nil {
		t.Fatal("missing logs succeeded")
	}
	path := filepath.Join(dir, "a.jsonl")
	for _, input := range []string{"not json", "null", `{"service":"keel-dev"}`, `{"service":"foreign","msg":"never copy"}`} {
		if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Collect(context.Background(), dir); err == nil || strings.Contains(err.Error(), "never copy") {
			t.Fatalf("missing safe rejection: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Collect(ctx, dir); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
}
