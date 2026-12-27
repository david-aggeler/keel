package log_test

// redaction_precision_test.go — both directions of redaction (keel/issue-260):
// every row plants a secret AND a non-secret neighbor, and asserts the secret
// is masked while the neighbor survives byte-identical. Tests that only check
// "the secret is gone" cannot see over-redact.

import (
	"bytes"
	"github.com/david-aggeler/keel/redact"
	"log/slog"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-195
func TestRedactString_RecognizesCredentialSyntaxFailClosed(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "lowercase bearer scheme",
			input: "Authorization: bearer abc123",
			want:  "Authorization: bearer [REDACTED]",
		},
		{
			name:  "uppercase bearer scheme",
			input: "Authorization: BEARER abc123",
			want:  "Authorization: BEARER [REDACTED]",
		},
		{
			name:  "mixed-case bearer scheme",
			input: "Authorization: BeArEr abc123",
			want:  "Authorization: BeArEr [REDACTED]",
		},
		{
			name:  "full token68 value",
			input: "Authorization: Bearer ab-c.d_e~f+g/h== next",
			want:  "Authorization: Bearer [REDACTED] next",
		},
		{
			name:  "empty user URL userinfo",
			input: "postgres://:s3cret@db.internal:5432/app?sslmode=disable",
			want:  "postgres://:***@db.internal:5432/app?sslmode=disable",
		},
		{
			name:  "case-insensitive password keys",
			input: "host=db PASSWORD=s1 Password=s2 SSLPassword=s3 dbname=app",
			want:  "host=db PASSWORD=*** Password=*** SSLPassword=*** dbname=app",
		},
		{
			name:  "bearer without separator",
			input: `{"token_type":"bearer","expires_in":3600}`,
			want:  `{"token_type":"bearer","expires_in":3600}`,
		},
		{
			name:  "bearer inside longer word",
			input: "forbearer xyz",
			want:  "forbearer xyz",
		},
		{
			name:  "URL without userinfo",
			input: "https://example.com:8443/path?q=1",
			want:  "https://example.com:8443/path?q=1",
		},
		{
			name:  "DSN without userinfo",
			input: "postgres://db.internal:5432/app?sslmode=require",
			want:  "postgres://db.internal:5432/app?sslmode=require",
		},
		{
			name:  "password-prefixed keys",
			input: "password_policy=strict PasswordPolicy=strict",
			want:  "password_policy=strict PasswordPolicy=strict",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := redact.Default().RedactString(tc.input); got != tc.want {
				t.Fatalf("redact.Default().RedactString(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

// DHF-TEST: keel/requirement-177
func TestRedactString_MasksOnlySecretSpan(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		want   string // exact output; "" = check secret/keep only
		secret string
		keep   []string
	}{
		{
			// ac-764
			name:   "DSN user and host survive, password masked",
			input:  "postgres://app:pw-9f8e7d@db.internal:5432/keel",
			want:   "postgres://app:***@db.internal:5432/keel",
			secret: "pw-9f8e7d",
		},
		{
			name:   "DSN inside an error message",
			input:  "connect postgres://admin:s3cret@db.host:5432/mydb: connection refused",
			want:   "connect postgres://admin:***@db.host:5432/mydb: connection refused",
			secret: "s3cret",
		},
		{
			name:   "password containing a colon",
			input:  "redis://svc:pa:ss@cache:6379/",
			want:   "redis://svc:***@cache:6379/",
			secret: "pa:ss",
		},
		{
			// ac-767
			name:   "token-only userinfo fully masked",
			input:  "https://ghp_abc123@github.com/o/r.git",
			secret: "ghp_abc123",
			keep:   []string{"github.com/o/r.git"},
		},
		{
			// ac-767
			name:   "token-prefixed username masked with the password",
			input:  "https://ghp_abc123:x-oauth-basic@github.com/o/r.git",
			secret: "ghp_abc123",
			keep:   []string{"github.com/o/r.git"},
		},
		{
			name:   "fine-grained GitHub PAT as username",
			input:  "https://github_pat_11AB:x@github.com/o/r.git",
			secret: "github_pat_11AB",
			keep:   []string{"github.com/o/r.git"},
		},
		{
			name:   "GitLab PAT as username",
			input:  "https://" + "glpat-" + "xyz789:x@gitlab.local/o/r.git",
			secret: "glpat-" + "xyz789",
			keep:   []string{"gitlab.local/o/r.git"},
		},
		{
			name:   "token query param keeps host and path",
			input:  "https://gitea.local/api/v1/repos/x?token=ghp_ABCD",
			want:   "https://gitea.local/api/v1/repos/x?token=***",
			secret: "ghp_ABCD",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redact.Default().RedactString(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("redact.Default().RedactString(%q) = %q, leaked secret %q", tc.input, got, tc.secret)
			}
			if tc.want != "" && got != tc.want {
				t.Fatalf("redact.Default().RedactString(%q) = %q, want %q", tc.input, got, tc.want)
			}
			for _, k := range tc.keep {
				if !strings.Contains(got, k) {
					t.Fatalf("redact.Default().RedactString(%q) = %q, dropped non-secret %q", tc.input, got, k)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-177
// DHF-TEST: keel/ac-867
func TestRedactString_ConfinesUserinfoToAuthority(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "port URL then email",
			input: "http://host:8080/x contact admin" + "@" + "example.com",
			want:  "http://host:8080/x contact [REDACTED:email]",
		},
		{
			name:  "port URL then prose and email",
			input: "see https://example.com:443/a and mail ops" + "@" + "corp.io",
			want:  "see https://example.com:443/a and mail [REDACTED:email]",
		},
		{
			name:  "URL then email",
			input: "see https://example.com and mail ops" + "@" + "corp.io",
			want:  "see https://example.com and mail [REDACTED:email]",
		},
		{
			name:  "query contains at sign",
			input: "http://host:8080?x@y",
			want:  "http://host:8080?x@y",
		},
		{
			name:  "non-empty userinfo",
			input: "postgres://user:secret@db/x",
			want:  "postgres://user:***@db/x",
		},
		{
			name:  "empty userinfo",
			input: "postgres://:secret@db/x",
			want:  "postgres://:***@db/x",
		},
		{
			name:  "literal slash in password",
			input: "postgres://user:pa/ss@db/x",
			want:  "postgres://user:pa/ss@db/x",
		},
		{
			name:  "space in password",
			input: "postgres://user:pa ss@db/x",
			want:  "postgres://user:pa ss@db/x",
		},
		{
			name:  "Unicode whitespace in password",
			input: "postgres://user:pa\u00a0ss@db/x",
			want:  "postgres://user:pa\u00a0ss@db/x",
		},
		{
			name:  "URL then Unicode whitespace and email",
			input: "see https://example.com\u00a0and mail ops" + "@" + "corp.io",
			want:  "see https://example.com\u00a0and mail [REDACTED:email]",
		},
		{
			name:  "percent-encoded slash in password",
			input: "postgres://user:pa%2Fss@db/x",
			want:  "postgres://user:***@db/x",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := redact.Default().RedactString(tc.input); got != tc.want {
				t.Fatalf("redact.Default().RedactString(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

// DHF-TEST: keel/requirement-177
func TestRedaction_AttrKeyClassificationBothDirections(t *testing.T) {
	// ac-766
	const value = "v-4c1b"
	masked := []string{
		"token", "access_token", "mcp_auth_token", "apiToken", "X-Auth-Token",
		"password", "db_password", "dbPassword", "passwd", "secret", "client_secret",
		"Authorization", "pat", "github_pat", "api_key", "apiKey", "apikey",
		"private_key", "access_key", "signing_key",
	}
	kept := []string{
		"token_kind", "tokens_total", "max_tokens", "password_policy",
		"secret_ref_count", "sort_key", "cache_key", "idempotency_key", "path", "key",
	}

	extra := newCaptureHandler()
	var console bytes.Buffer
	logger := mustNewLogger(t, logging.Config{
		Service:       "svc",
		Console:       logging.ConsoleJSON,
		ConsoleWriter: &console,
		Handlers:      []slog.Handler{extra},
	})
	args := make([]any, 0, 2*(len(masked)+len(kept)))
	for _, k := range append(append([]string{}, masked...), kept...) {
		args = append(args, k, value)
	}
	logger.Info("keys", args...)

	if len(extra.state.records) != 1 {
		t.Fatalf("extra handler records = %d, want 1", len(extra.state.records))
	}
	got := map[string]string{}
	extra.state.records[0].Attrs(func(a slog.Attr) bool {
		got[a.Key] = a.Value.Resolve().String()
		return true
	})
	for _, k := range masked {
		if got[k] != "[REDACTED]" {
			t.Errorf("credential key %q = %q, want [REDACTED]", k, got[k])
		}
	}
	for _, k := range kept {
		if got[k] != value {
			t.Errorf("non-credential key %q = %q, want %q byte-identical", k, got[k], value)
		}
	}
	if strings.Contains(console.String(), `"token_kind":"[REDACTED]"`) {
		t.Errorf("console sink over-redacted token_kind: %s", console.String())
	}
}

// DHF-TEST: keel/requirement-177
func TestRedaction_TokenCountersSurviveHandlerFanOut(t *testing.T) {
	// ac-765: the keel recent-log shape.
	extra := newCaptureHandler()
	var console bytes.Buffer
	logger := mustNewLogger(t, logging.Config{
		Service:       "svc",
		Console:       logging.ConsoleJSON,
		ConsoleWriter: &console,
		Handlers:      []slog.Handler{extra},
	})
	logger.Warn("m", "token_kind", "input", "tokens_total", "12", "mcp_auth_token", "zz-secret")

	if len(extra.state.records) != 1 {
		t.Fatalf("extra handler records = %d, want 1", len(extra.state.records))
	}
	got := map[string]string{}
	extra.state.records[0].Attrs(func(a slog.Attr) bool {
		got[a.Key] = a.Value.Resolve().String()
		return true
	})
	want := map[string]string{"token_kind": "input", "tokens_total": "12", "mcp_auth_token": "[REDACTED]"}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("attr %q = %q, want %q", k, got[k], w)
		}
	}
	if strings.Contains(console.String(), "zz-secret") {
		t.Errorf("console sink leaked mcp_auth_token: %s", console.String())
	}
}
