package maskgrammar

import (
	"errors"
	"testing"
)

// DHF-TEST: keel/requirement-213, keel/ac-1092
func TestWhole(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"***", true},
		{"[REDACTED]", true},
		{"[REDACTED:json_member]", true},
		{"[REDACTED:c4c7e221]", true},
		{"[REDACTED:" + string(make64('a')) + "]", true},
		{"[REDACTED:" + string(make64('a')) + "a]", false},
		{"[REDACTED:]", false},
		{"[REDACTED:a b]", false},
		{"[REDACTED:x]hunter2hunter2]", false},
		{"[REDACTED:a b c hunter2hunter2]", false},
		{"ab***cd", false},
		{"x [REDACTED] y", false},
		{"****", false},
		{"", false},
		{"postgres://[REDACTED:8e28c201][orders-db]/orders?sslmode=require", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]/v1/events", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]?[REDACTED]", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]/v1/events?[REDACTED]", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]/v1/events?token=***", true},
		{"postgres://[REDACTED:836468f4][pg_socket]/x?host=/run/pg", true},
		{"https://[REDACTED:0000abcd][x]/p?sig=abc123", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]/a%20b", true},
		{"git+ssh://[REDACTED:c4c7e221][repo]/x", true},
		{"https://[REDACTED:c4c7e221][billing-webhook]/a b", false},
		{"https://[REDACTED:0000abcd][x]/p hunter2hunter2", false},
		{"https://[REDACTED:0000ABCD][x]/p", false},
		{"https://[REDACTED:0000abc][x]/p", false},
		{"https://[REDACTED:0000abcde][x]/p", false},
		{"https://[REDACTED:0000abcd]/p", false},
		{"https://[REDACTED:0000abcd][]/p", false},
		{"HTTPS://[REDACTED:0000abcd][x]/p", false},
		{"1https://[REDACTED:0000abcd][x]/p", false},
		{"://[REDACTED:0000abcd][x]/p", false},
		{"https:/[REDACTED:0000abcd][x]/p", false},
		{"https://[REDACTED:0000abcd][x]p", false},
		{"https://[REDACTED:0000abcd][x]:5432/p", false},
		{"https://[REDACTED:0000abcd][x]/p?", false},
		{"https://[REDACTED:0000abcd][x]?", false},
		{"https://[REDACTED:0000abcd][x]/p#frag", false},
		{`https://[REDACTED:0000abcd][x]/p"`, false},
		{`https://[REDACTED:c4c7e221][billing-webhook]/v1/events?sig=***\u0026page=2`, false},
		{"https://[REDACTED:0000abcd][x]/p\x00", false},
		{"https://[REDACTED:0000abcd][x]/p\x7f", false},
		{"https://[REDACTED:0000abcd][x]/p\t", false},
	} {
		if got := Whole(tc.in); got != tc.want {
			t.Errorf("Whole(%q) = %v, want %v", tc.in, got, tc.want)
		}
		if tc.want && !Contains(tc.in) {
			t.Errorf("Whole(%q) holds but Contains does not", tc.in)
		}
	}
}

func make64(b byte) []byte {
	out := make([]byte, 64)
	for i := range out {
		out[i] = b
	}
	return out
}

// DHF-TEST: keel/requirement-227
func TestContains(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"***", true},
		{"ab***cd", true},
		{"**", false},
		{"a**b*c", false},
		{"[REDACTED]", true},
		{"x [REDACTED] y", true},
		{"[REDACTED", false},
		{"[REDACTED:", false},
		{"[REDACTED:abc", false},
		{"[REDACTED:]", false},
		{"[REDACTED:a b]", false},
		{"pre[REDACTED:x]post", true},
		{"[REDACTED:" + string(make64('z')) + "]", true},
		{"[REDACTED:" + string(make64('z')) + "z]", false},
		{"[REDACTED:a b][REDACTED:ok]", true},
		{"[redacted]", false},
		{"", false},
		{"plain text", false},
	} {
		if got := Contains(tc.in); got != tc.want {
			t.Errorf("Contains(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// DHF-TEST: keel/requirement-213
func TestLabel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"a", true}, {"A.b_c-9", true}, {string(make64('x')), true},
		{"", false}, {string(make64('x')) + "x", false}, {"a b", false}, {"a]", false}, {"ä", false},
	} {
		if got := ValidLabel(tc.in); got != tc.want {
			t.Errorf("ValidLabel(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if label, ok := MarkerLabel("[REDACTED:c4c7e221]"); !ok || label != "c4c7e221" {
		t.Errorf("MarkerLabel = %q, %v", label, ok)
	}
	for _, in := range []string{"[REDACTED]", "[REDACTED:]", "[REDACTED:a b]", "[REDACTED:x]y]", "REDACTED:x]"} {
		if _, ok := MarkerLabel(in); ok {
			t.Errorf("MarkerLabel(%q) accepted", in)
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/requirement-230
func TestCredentialQueryKey(t *testing.T) {
	for _, k := range []string{"password", "sslpassword", "token", "access_token", "api_key", "api-key", "apikey", "Password", "TOKEN", "API-KEY"} {
		if !CredentialQueryKey(k) {
			t.Errorf("CredentialQueryKey(%q) = false", k)
		}
	}
	for _, k := range []string{"", "passwd", "secret", "sig", "%50ASSWORD", "api key", "tokens"} {
		if CredentialQueryKey(k) {
			t.Errorf("CredentialQueryKey(%q) = true", k)
		}
	}
	all := append(append(append([]string{}, PasswordKeys()...), TokenKeys()...), APIKeyKeys()...)
	want := []string{"password", "sslpassword", "token", "access_token", "api_key", "api-key", "apikey"}
	if len(all) != len(want) {
		t.Fatalf("key groups = %v, want %v", all, want)
	}
	for i := range want {
		if all[i] != want[i] {
			t.Fatalf("key groups = %v, want %v", all, want)
		}
	}
	PasswordKeys()[0] = "mutated"
	if PasswordKeys()[0] != "password" {
		t.Error("PasswordKeys returns shared storage")
	}
}

// DHF-TEST: keel/requirement-213
func TestTokenUserPrefix(t *testing.T) {
	for _, u := range []string{"ghp_x", "gho_", "ghu_a", "ghs_a", "ghr_a", "github_pat_a", "glpat-a"} {
		if !HasTokenUserPrefix(u) {
			t.Errorf("HasTokenUserPrefix(%q) = false", u)
		}
	}
	for _, u := range []string{"", "ghp", "GHP_x", "xghp_", "glpat_", "user"} {
		if HasTokenUserPrefix(u) {
			t.Errorf("HasTokenUserPrefix(%q) = true", u)
		}
	}
	TokenUserPrefixes()[0] = "mutated"
	if TokenUserPrefixes()[0] != "ghp_" {
		t.Error("TokenUserPrefixes returns shared storage")
	}
}

// DHF-TEST: keel/requirement-230
func TestQueryPairs(t *testing.T) {
	pairs := QueryPairs("&a=1&&b&c=x=y&%73ig=%2A&&")
	want := []Pair{
		{Offset: 1, RawKey: "a", RawValue: "1", Key: "a", Value: "1", HasValue: true},
		{Offset: 6, RawKey: "b", Key: "b"},
		{Offset: 8, RawKey: "c", RawValue: "x=y", Key: "c", Value: "x=y", HasValue: true},
		{Offset: 14, RawKey: "%73ig", RawValue: "%2A", Key: "sig", Value: "*", HasValue: true},
	}
	if len(pairs) != len(want) {
		t.Fatalf("QueryPairs = %+v", pairs)
	}
	for i := range want {
		if pairs[i] != want[i] {
			t.Errorf("pair %d = %+v, want %+v", i, pairs[i], want[i])
		}
	}
	if got := QueryPairs(""); len(got) != 0 {
		t.Errorf("empty query: %+v", got)
	}
	if got := QueryPairs("&&&"); len(got) != 0 {
		t.Errorf("only separators: %+v", got)
	}
	if got := QueryPairs("a+b=c+d"); len(got) != 1 || got[0].Key != "a b" || got[0].Value != "c d" {
		t.Errorf("plus decodes as space: %+v", got)
	}
	if got := QueryPairs("a;b=c"); len(got) != 1 || got[0].Key != "a;b" {
		t.Errorf("semicolon is no separator: %+v", got)
	}
	bad := QueryPairs("k%zz=v&k=v%zz&ok=1")
	if len(bad) != 3 {
		t.Fatalf("bad pairs = %+v", bad)
	}
	if bad[0].KeyErr == nil || bad[0].ValueErr != nil || bad[0].Key != "k%zz" {
		t.Errorf("undecodable key: %+v", bad[0])
	}
	if bad[1].KeyErr != nil || bad[1].ValueErr == nil || bad[1].Value != "v%zz" {
		t.Errorf("undecodable value: %+v", bad[1])
	}
	if bad[2].KeyErr != nil || bad[2].ValueErr != nil || bad[2].Value != "1" {
		t.Errorf("a bad pair changed another pair: %+v", bad[2])
	}
	if !errors.Is(bad[0].Err(), bad[0].KeyErr) || bad[2].Err() != nil {
		t.Errorf("Err: %v, %v", bad[0].Err(), bad[2].Err())
	}
}

// DHF-TEST: keel/requirement-226
func TestURLPropertiesSeam(t *testing.T) {
	if _, ok := URLPropertiesOf("anything"); ok {
		t.Fatal("seam reports properties without an accessor")
	}
	SetURLPropertiesAccessor(func(v any) (URLProperties, bool) {
		if v == "carrier" {
			return URLProperties{DeclaredQueryKeys: []string{"sig"}, MaskedQuery: true, MaskedAuthority: true}, true
		}
		return URLProperties{}, false
	})
	t.Cleanup(func() { SetURLPropertiesAccessor(nil) })
	got, ok := URLPropertiesOf("carrier")
	if !ok || !got.MaskedQuery || !got.MaskedAuthority || len(got.DeclaredQueryKeys) != 1 || got.DeclaredQueryKeys[0] != "sig" {
		t.Errorf("URLPropertiesOf = %+v, %v", got, ok)
	}
	if _, ok := URLPropertiesOf("other"); ok {
		t.Error("accessor result ignored")
	}
}
