package redact_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-213, keel/ac-974
func TestDefaultTokenShapes(t *testing.T) {
	for _, tc := range []struct{ id, value string }{
		{"github_token", "ghp_" + strings.Repeat("a", 36)},
		{"github_pat", "github_pat_" + strings.Repeat("a", 20)},
		{"gitlab_token", "glpat-" + strings.Repeat("a", 20)},
		{"anthropic_key", "sk-ant-" + strings.Repeat("a", 20)},
		{"openai_key", "sk-proj-" + strings.Repeat("a", 20)},
		{"aws_access_key_id", "AKIA" + strings.Repeat("A", 16)},
		{"google_api_key", "AIza" + strings.Repeat("a", 35)},
		{"slack_token", "xoxb-" + strings.Repeat("a", 10)},
		{"stripe_key", "sk_live_" + strings.Repeat("a", 24)},
		{"npm_token", "npm_" + strings.Repeat("a", 36)},
		{"pypi_token", "pypi-AgEIcHlwaS5vcmc" + strings.Repeat("a", 50)},
		{"huggingface_token", "hf_" + strings.Repeat("a", 34)},
		{"jwt", ("e" + "y" + "J" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "." + "e" + "y" + "J" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "." + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a" + "a")},
		{"bcrypt", "$2b$12$" + strings.Repeat("a", 53)},
	} {
		t.Run(tc.id, func(t *testing.T) {
			for _, frame := range [][2]string{{"", ""}, {"", " end"}, {"before ", " after"}, {"x=", ""}} {
				input := frame[0] + tc.value + frame[1]
				want := frame[0] + "[REDACTED:" + tc.id + "]" + frame[1]
				if got := redact.Default().RedactString(input); got != want {
					t.Errorf("%q: got %q, want %q", input, got, want)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-974
func TestDefaultHeaders(t *testing.T) {
	for _, tc := range [][2]string{
		{("A" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "B" + "a" + "s" + "i" + "c" + " " + "d" + "T" + "p" + "w"), ("A" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "[" + "R" + "E" + "D" + "A" + "C" + "T" + "E" + "D" + ":" + "a" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + "]")},
		{("p" + "r" + "o" + "x" + "y" + "-" + "a" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "D" + "i" + "g" + "e" + "s" + "t" + " " + "u" + "s" + "e" + "r" + "n" + "a" + "m" + "e" + "=" + "\"" + "u" + "\"" + "," + " " + "r" + "e" + "s" + "p" + "o" + "n" + "s" + "e" + "=" + "\"" + "r" + "\""), ("p" + "r" + "o" + "x" + "y" + "-" + "a" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "[" + "R" + "E" + "D" + "A" + "C" + "T" + "E" + "D" + ":" + "a" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + "]")},
		{("A" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "1" + "2" + "3"), `Authorization: Bearer [REDACTED]`},
		{("S" + "e" + "t" + "-" + "C" + "o" + "o" + "k" + "i" + "e" + ":" + " " + "s" + "i" + "d" + "=" + "a" + "b" + "c" + ";" + " " + "P" + "a" + "t" + "h" + "=" + "/"), ("S" + "e" + "t" + "-" + "C" + "o" + "o" + "k" + "i" + "e" + ":" + " " + "[" + "R" + "E" + "D" + "A" + "C" + "T" + "E" + "D" + ":" + "c" + "o" + "o" + "k" + "i" + "e" + "]")},
		{("c" + "u" + "r" + "l" + " " + "-" + "H" + " " + "\"" + "C" + "o" + "o" + "k" + "i" + "e" + ":" + " " + "s" + "i" + "d" + "=" + "a" + "b" + "c" + "\"" + " " + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h"), ("c" + "u" + "r" + "l" + " " + "-" + "H" + " " + "\"" + "C" + "o" + "o" + "k" + "i" + "e" + ":" + " " + "[" + "R" + "E" + "D" + "A" + "C" + "T" + "E" + "D" + ":" + "c" + "o" + "o" + "k" + "i" + "e" + "]" + "\"" + " " + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h")},
		{("{" + "\"" + "m" + "\"" + ":" + "\"" + "c" + "u" + "r" + "l" + " " + "-" + "H" + " " + "\\" + "\"" + "C" + "o" + "o" + "k" + "i" + "e" + ":" + " " + "s" + "i" + "d" + "=" + "a" + "b" + "c" + "\\" + "\"" + " " + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h" + "\"" + "}"), ("{" + "\"" + "m" + "\"" + ":" + "\"" + "c" + "u" + "r" + "l" + " " + "-" + "H" + " " + "\\" + "\"" + "C" + "o" + "o" + "k" + "i" + "e" + ":" + " " + "[" + "R" + "E" + "D" + "A" + "C" + "T" + "E" + "D" + ":" + "c" + "o" + "o" + "k" + "i" + "e" + "]" + "\\" + "\"" + " " + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h" + "\"" + "}")},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-975
func TestDefaultPrecision(t *testing.T) {
	inputs := []string{
		"0123456789abcdef0123456789abcdef01234567", "2ba6463c-02bd-4be9-a895-8d65310033c4",
		"sk-learn", "sk-ant-short", "the eyJ prefix", "my_ghp_" + strings.Repeat("a", 36),
		"password_policy=strict", "cookie_count=3", "authorization_mode=x", `"input_tokens":12`, `"token_count":"3"`, `"key":"x"`,
		"-----BEGIN CERTIFICATE-----", strings.Repeat("A", 16), "npm_config_registry", "xoxo-ok", "sk_test_short", "pypi-publish",
	}
	for _, tc := range []struct {
		prefix, char string
		n            int
	}{{"AKIA", "A", 16}, {"AIza", "a", 35}, {"npm_", "a", 36}, {"hf_", "a", 34}} {
		inputs = append(inputs, tc.prefix+strings.Repeat(tc.char, tc.n-1), tc.prefix+strings.Repeat(tc.char, tc.n+1))
	}
	for _, input := range inputs {
		if got := redact.Default().RedactString(input); got != input {
			t.Errorf("clean %q became %q", input, got)
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-975
func TestDefaultTokenNearMisses(t *testing.T) {
	// Independent cases derived from the minimum lengths in requirement-213.
	for _, tc := range []struct{ id, input string }{
		{"github_token", "ghp_" + strings.Repeat("a", 35)},
		{"github_pat", "github_pat_" + strings.Repeat("a", 19)},
		{"gitlab_token", "glpat-" + strings.Repeat("a", 19)},
		{"anthropic_key", "sk-ant-" + strings.Repeat("a", 19)},
		{"openai_key", "sk-proj-" + strings.Repeat("a", 19)},
		{"aws_access_key_id", "AKIA" + strings.Repeat("A", 15)},
		{"google_api_key", "AIza" + strings.Repeat("a", 34)},
		{"slack_token", "xoxb-" + strings.Repeat("a", 9)},
		{"stripe_key", "sk_live_" + strings.Repeat("a", 23)},
		{"npm_token", "npm_" + strings.Repeat("a", 35)},
		{"pypi_token", "pypi-AgEIcHlwaS5vcmc" + strings.Repeat("a", 49)},
		{"huggingface_token", "hf_" + strings.Repeat("a", 33)},
		{"jwt", "eyJaaaaaaaa.eyJaaaaaaaa.aaaaaaaaaaaaaaa"},
		{"bcrypt", "$2b$12$" + strings.Repeat("a", 52)},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if got := redact.Default().RedactString(tc.input); got != tc.input {
				t.Fatalf("got %q, want %q", got, tc.input)
			}
			var dst bytes.Buffer
			w := redact.Default().NewWriter(&dst)
			if _, err := w.Write([]byte(tc.input)); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if dst.String() != tc.input {
				t.Fatalf("writer got %q, want %q", dst.String(), tc.input)
			}
		})
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-976
func TestDefaultJSONMembers(t *testing.T) {
	for _, tc := range [][2]string{
		{("{" + "\"" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "\"" + ":" + "\"" + "a" + "\\" + "\"" + "b" + "\"" + "," + "\"" + "o" + "k" + "\"" + ":" + "\"" + "v" + "\"" + "}"), `{"password":"[REDACTED:json_member]","ok":"v"}`},
		{("{" + "\"" + "a" + "p" + "i" + "_" + "k" + "e" + "y" + "\"" + " " + ":" + " " + "\"" + "k" + "1" + "\"" + "}"), `{"api_key" : "[REDACTED:json_member]"}`},
		{("{" + "\"" + "m" + "\"" + ":" + "\"" + "{" + "\\" + "\"" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "\\" + "\"" + ":" + "\\" + "\"" + "a" + "b" + "c" + "\\" + "\"" + "," + "\\" + "\"" + "o" + "k" + "\\" + "\"" + ":" + "\\" + "\"" + "v" + "\\" + "\"" + "}" + "\"" + "}"), `{"m":"{\"password\":\"[REDACTED:json_member]\",\"ok\":\"v\"}"}`},
		{("{" + "\"" + "C" + "o" + "o" + "k" + "i" + "e" + "\"" + ":" + "\"" + "s" + "i" + "d" + "=" + "a" + "b" + "c" + "\"" + "," + "\"" + "o" + "k" + "\"" + ":" + "\"" + "v" + "\"" + "}"), `{"Cookie":"[REDACTED:json_member]","ok":"v"}`},
		{("{" + "\"" + "s" + "e" + "t" + "-" + "c" + "o" + "o" + "k" + "i" + "e" + "\"" + ":" + "\"" + "s" + "i" + "d" + "=" + "a" + "b" + "c" + ";" + " " + "P" + "a" + "t" + "h" + "=" + "/" + "\"" + "}"), `{"set-cookie":"[REDACTED:json_member]"}`},
		{`{"password":""}`, `{"password":""}`},
		{`{"password":"***"}`, `{"password":"***"}`},
		{`{"password":"[REDACTED:db]"}`, `{"password":"[REDACTED:db]"}`},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-977
func TestDefaultPrivateKeyStringsAndWriter(t *testing.T) {
	for _, width := range []int{64, 80} {
		for _, ending := range []string{"\n", "\r\n"} {
			for _, indent := range []string{"", "  "} {
				lines := []string{("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "R" + "S" + "A" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-"), "Proc-Type: 4,ENCRYPTED", "DEK-Info: synthetic", "", strings.Repeat("A", width), strings.Repeat("B", width), "-----END RSA PRIVATE KEY-----"}
				input, want := "", ""
				for _, line := range lines {
					input += indent + line + ending
					want += "[REDACTED:private_key]" + ending
				}
				input += "build finished: 3 files"
				want += "build finished: 3 files"
				if got := redact.Default().RedactString(input); got != want {
					t.Errorf("string: got %q, want %q", got, want)
				}
				var dst bytes.Buffer
				w := redact.Default().NewWriter(&dst)
				for _, b := range []byte(input) {
					if _, err := w.Write([]byte{b}); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				if dst.String() != want {
					t.Errorf("writer: got %q, want %q", dst.String(), want)
				}
			}
		}
	}
	input := ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n" + "B" + "B" + "B" + "B" + "\n" + "b" + "u" + "i" + "l" + "d" + " " + "f" + "i" + "n" + "i" + "s" + "h" + "e" + "d" + ":" + " " + "3" + " " + "f" + "i" + "l" + "e" + "s" + "\n")
	want := "[REDACTED:private_key]\n[REDACTED:private_key]\n[REDACTED:private_key]\nbuild finished: 3 files\n"
	if got := redact.Default().RedactString(input); got != want {
		t.Errorf("unterminated: %q", got)
	}
	input = ("{" + "\"" + "k" + "e" + "y" + "\"" + ":" + "\"" + "-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\\" + "n" + "A" + "A" + "A" + "A" + "\\" + "n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\"" + "," + "\"" + "o" + "k" + "\"" + ":" + "1" + "}")
	want = `{"key":"[REDACTED:private_key]","ok":1}`
	if got := redact.Default().RedactString(input); got != want {
		t.Errorf("escaped: %q", got)
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-974, keel/ac-977
func TestDefaultStructuredBoundaries(t *testing.T) {
	for _, tc := range [][2]string{
		{("c" + "u" + "r" + "l" + " " + "-" + "H" + " " + "\"" + "A" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "D" + "i" + "g" + "e" + "s" + "t" + " " + "u" + "s" + "e" + "r" + "n" + "a" + "m" + "e" + "=" + "\\" + "\"" + "u" + "\\" + "\"" + "," + " " + "r" + "e" + "s" + "p" + "o" + "n" + "s" + "e" + "=" + "\\" + "\"" + "r" + "\\" + "\"" + "\"" + " " + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h"), ("c" + "u" + "r" + "l" + " " + "-" + "H" + " " + "\"" + "A" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "[" + "R" + "E" + "D" + "A" + "C" + "T" + "E" + "D" + ":" + "a" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + "]" + "\"" + " " + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h")},
		{`X-Cookie: build-mode`, `X-Cookie: build-mode`},
		{("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "K" + "I" + "A") + strings.Repeat("A", 16) + "\nBBBB\n-----END PRIVATE KEY-----\nafter\n", "[REDACTED:private_key]\n[REDACTED:private_key]\n[REDACTED:private_key]\n[REDACTED:private_key]\nafter\n"},
		{("\"" + "-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\\" + "n" + "A" + "A" + "A" + "A" + "\\" + "n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\"" + " " + "\"" + "-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\\" + "n" + "B" + "B" + "B" + "B" + "\\" + "n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\""), `"[REDACTED:private_key]" "[REDACTED:private_key]"`},
		{("{" + "\"" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "\"" + ":" + "\"" + "-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\\" + "n" + "A" + "A" + "A" + "A" + "\\" + "n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\"" + "}"), `{"password":"[REDACTED:json_member]"}`},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("string %q: got %q, want %q", tc[0], got, tc[1])
		}
		var dst bytes.Buffer
		w := redact.Default().NewWriter(&dst)
		if _, err := w.Write([]byte(tc[0])); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if dst.String() != tc[1] {
			t.Errorf("writer %q: got %q, want %q", tc[0], dst.String(), tc[1])
		}
	}
}

// DHF-TEST: keel/requirement-213
func TestDefaultIDsAreReserved(t *testing.T) {
	for _, id := range strings.Fields(("u" + "r" + "l" + "_" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + " " + "u" + "r" + "l" + "_" + "t" + "o" + "k" + "e" + "n" + "_" + "u" + "s" + "e" + "r" + " " + "u" + "r" + "l" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "_" + "p" + "a" + "r" + "a" + "m" + " " + "t" + "o" + "k" + "e" + "n" + "_" + "p" + "a" + "r" + "a" + "m" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "g" + "i" + "t" + "h" + "u" + "b" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "g" + "i" + "t" + "h" + "u" + "b" + "_" + "p" + "a" + "t" + " " + "g" + "i" + "t" + "l" + "a" + "b" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "a" + "n" + "t" + "h" + "r" + "o" + "p" + "i" + "c" + "_" + "k" + "e" + "y" + " " + "o" + "p" + "e" + "n" + "a" + "i" + "_" + "k" + "e" + "y" + " " + "a" + "w" + "s" + "_" + "a" + "c" + "c" + "e" + "s" + "s" + "_" + "k" + "e" + "y" + "_" + "i" + "d" + " " + "g" + "o" + "o" + "g" + "l" + "e" + "_" + "a" + "p" + "i" + "_" + "k" + "e" + "y" + " " + "s" + "l" + "a" + "c" + "k" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "s" + "t" + "r" + "i" + "p" + "e" + "_" + "k" + "e" + "y" + " " + "n" + "p" + "m" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "p" + "y" + "p" + "i" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "h" + "u" + "g" + "g" + "i" + "n" + "g" + "f" + "a" + "c" + "e" + "_" + "t" + "o" + "k" + "e" + "n" + " " + "j" + "w" + "t" + " " + "b" + "c" + "r" + "y" + "p" + "t" + " " + "a" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + " " + "c" + "o" + "o" + "k" + "i" + "e" + " " + "j" + "s" + "o" + "n" + "_" + "m" + "e" + "m" + "b" + "e" + "r" + " " + "p" + "r" + "i" + "v" + "a" + "t" + "e" + "_" + "k" + "e" + "y")) {
		if _, err := redact.NewBuilder().AddRule(redact.Rule{ID: id, Pattern: "custom", Trigger: "custom"}).Build(); err == nil {
			t.Errorf("default ID %s accepted", id)
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-974, keel/ac-975
func TestDefaultRulesAgainstCommittedTemplates(t *testing.T) {
	data, err := redactdata.Generate(347)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range data.ChildLines {
		if line.Rule == "" {
			if len(line.Spans) == 0 {
				input := string(bytes.Join(line.Writes, nil))
				if got := redact.Default().RedactString(input); got != input {
					t.Errorf("clean fixture %s: got %q, want %q", line.Name, got, input)
				}
			}
			continue
		}
		count++
		input := string(bytes.Join(line.Writes, nil))
		var want strings.Builder
		pos := 0
		for _, span := range line.Spans {
			want.WriteString(input[pos:span.Start])
			want.WriteString(span.Marker)
			pos = span.End
		}
		want.WriteString(input[pos:])
		expected := want.String()
		// The userinfo fixture also has a literal password; both secret spans
		// have always been masked by the URL rules (requirement-177).
		if line.Rule == "url_token_user" {
			expected = strings.ReplaceAll(expected, ":pass@", ":***@")
		}
		if got := redact.Default().RedactString(input); got != expected {
			t.Errorf("fixture %s: got %q, want %q", line.Name, got, expected)
		}
	}
	if count != 24 {
		t.Fatalf("fixture rules = %d, want 24", count)
	}
}
