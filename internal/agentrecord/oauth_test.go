package agentrecord

import (
	"strings"
	"testing"
)

// signedOutAgyStderr is the shape of the login prompt a signed-out agy 1.6.4
// prints on stderr: an OAuth authorize URL whose query carries a per-run
// state and code challenge. The values here are made up.
const signedOutAgyStderr = "Authentication required. Please visit the URL to log in:\n" +
	"  https://accounts.example.com/o/oauth2/auth?access_type=offline&client_id=1234-abcd.apps.example.com" +
	"&code_challenge=Zz9Yy8Xx7Ww6&code_challenge_method=S256&redirect_uri=https%3A%2F%2Fexample.com%2Fcb" +
	"&response_type=code&state=Qq1Rr2Ss3\nerror: authentication failed or timed out\n"

// A recorded OAuth login URL keeps its shape, but no per-login parameter
// value survives the recorder, and the fixture check refuses a file that
// still holds one.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestSanitizerMasksOAuthLoginParameters(t *testing.T) {
	out := string(NewSanitizer("agy", nil).Sanitize([]byte(signedOutAgyStderr)))
	for _, leak := range []string{"1234-abcd.apps.example.com", "Zz9Yy8Xx7Ww6", "Qq1Rr2Ss3"} {
		if strings.Contains(out, leak) {
			t.Errorf("sanitized stderr retained %q:\n%s", leak, out)
		}
	}
	for _, keep := range []string{"https://accounts.example.com/o/oauth2/auth?", "code_challenge_method=S256", "error: authentication failed or timed out"} {
		if !strings.Contains(out, keep) {
			t.Errorf("sanitized stderr lost %q:\n%s", keep, out)
		}
	}
	if kinds := Findings([]byte(out), nil); len(kinds) != 0 {
		t.Errorf("sanitized stderr still has findings %v", kinds)
	}
	if kinds := Findings([]byte(signedOutAgyStderr), nil); !containsArg(kinds, oauthParameterKind) {
		t.Errorf("raw stderr findings = %v, want %s", kinds, oauthParameterKind)
	}
	// A URL query that is not an OAuth login parameter is kept.
	plain := "url: https://chatgpt.example.com/backend-api/codex/models?client_version=0.179.0\n"
	if got := string(NewSanitizer("codex", nil).Sanitize([]byte(plain))); got != plain {
		t.Errorf("plain query changed: %q", got)
	}
	if kinds := Findings([]byte(plain), nil); len(kinds) != 0 {
		t.Errorf("plain query findings = %v", kinds)
	}
}
