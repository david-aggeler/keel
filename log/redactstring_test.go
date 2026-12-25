package log

import (
	"github.com/david-aggeler/keel/redact"
	"strings"
	"testing"
)

func TestRedactString(t *testing.T) {
	tests := []struct {
		name  string
		input string
		check func(t *testing.T, got string)
	}{
		{
			name:  "DSN password stripped",
			input: "connect postgres://admin:s3cret@db.host:5432/mydb: connection refused",
			check: func(t *testing.T, got string) {
				if strings.Contains(got, "s3cret") {
					t.Errorf("RedactString output still contains password: %s", got)
				}
				if !strings.Contains(got, "postgres://admin:***@db.host:5432/mydb") {
					t.Errorf("RedactString missing redacted DSN marker, got: %s", got)
				}
				// Non-sensitive parts must be preserved.
				if !strings.Contains(got, "connection refused") {
					t.Errorf("RedactString dropped non-sensitive content, got: %s", got)
				}
			},
		},
		{
			name:  "bearer token stripped",
			input: "auth failed: Bearer xyz-token-abc",
			check: func(t *testing.T, got string) {
				if strings.Contains(got, "xyz-token-abc") {
					t.Errorf("RedactString output still contains bearer token: %s", got)
				}
				if !strings.Contains(got, "Bearer [REDACTED]") {
					t.Errorf("RedactString missing bearer redaction marker, got: %s", got)
				}
				if !strings.Contains(got, "auth failed:") {
					t.Errorf("RedactString dropped non-sensitive prefix, got: %s", got)
				}
			},
		},
		{
			name:  "clean string returned unchanged",
			input: "no secrets here, just a regular error message",
			check: func(t *testing.T, got string) {
				want := "no secrets here, just a regular error message"
				if got != want {
					t.Errorf("redact.Default().RedactString(%q) = %q, want %q — clean strings must not be altered", want, got, want)
				}
			},
		},
		{
			name:  "empty string returned unchanged",
			input: "",
			check: func(t *testing.T, got string) {
				if got != "" {
					t.Errorf("redact.Default().RedactString(\"\") = %q, want empty string", got)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redact.Default().RedactString(tc.input)
			tc.check(t, got)
		})
	}
}

// TestRedactString_TokenOnlyUserinfo asserts that a token-only userinfo PAT
// (https://TOKEN@host/path) is redacted by RedactString (finding #11).
// This form has no colon separator — it is distinct from the user:pass@host form.
func TestRedactString_TokenOnlyUserinfo(t *testing.T) {
	pat := "ghp_abc123XYZ"
	input := "https://" + pat + "@github.com/org/repo.git"
	got := redact.Default().RedactString(input)
	if strings.Contains(got, pat) {
		t.Errorf("RedactString must strip token-only userinfo PAT %q; got: %s", pat, got)
	}
	if !strings.Contains(got, "github.com") {
		t.Errorf("RedactString must preserve hostname; got: %s", got)
	}
}

// TestRedactString_TokenQueryParam asserts that a ?token= query-param PAT
// is redacted by RedactString (finding #11).
func TestRedactString_TokenQueryParam(t *testing.T) {
	pat := "myPAT_secret99"
	input := "https://gitea.internal/vault/repo.git?token=" + pat
	got := redact.Default().RedactString(input)
	if strings.Contains(got, pat) {
		t.Errorf("RedactString must strip ?token= PAT %q; got: %s", pat, got)
	}
}

// TestRedactString_AccessTokenQueryParam asserts that ?access_token= PAT form
// is also redacted (finding #11, complement of token= form).
func TestRedactString_AccessTokenQueryParam(t *testing.T) {
	pat := "gho_accessToken42"
	input := "https://api.github.com/repos/x?access_token=" + pat
	got := redact.Default().RedactString(input)
	if strings.Contains(got, pat) {
		t.Errorf("RedactString must strip ?access_token= PAT %q; got: %s", pat, got)
	}
}
