package redact

import (
	"regexp"
	"strings"

	"github.com/david-aggeler/keel/internal/maskgrammar"
)

// The first six rules preserve the v0.19.0 markers. Each rule's literal
// trigger is necessary, not sufficient, for a match.
const userinfoWhitespace = `\s\v\x{0085}\p{Z}`

// A backslash escapes the next byte without crossing a physical line. Quoted
// values may end at the line boundary without a closing quote (fail closed).
// In an unquoted value a double quote ends the value when the next byte is
// JSON structure (, } ] :), & or whitespace, or at the end of the text, so a
// value inside a JSON string stops at its closing quote; any other double
// quote is matched together with the byte after it (RE2 has no lookahead).
// DHF-REQ: keel/requirement-195
const parameterValue = `(?:'(?:\\[^\r\n]|[^'\\\r\n])*(?:'|\\)?|(?:\\[^\r\n]|[^\s&\\"]|"[^\s&,}\]:])+\\?)`

var (
	dsnRegex           = regexp.MustCompile(`://([^:@/?#` + userinfoWhitespace + `]*):([^@/?#` + userinfoWhitespace + `]+)@`)
	tokenUserinfoRegex = regexp.MustCompile(`://([^:@/?#` + userinfoWhitespace + `]+):?@`)
	credParamRegex     = regexp.MustCompile(`(?i)((?:` + keyAlternation(maskgrammar.PasswordKeys()) + `)[ \t]*=[ \t]*)` + parameterValue)
	apiKeyParamRegex   = regexp.MustCompile(`(?i)(?:^|[?&])(?:` + keyAlternation(maskgrammar.APIKeyKeys()) + `)[ \t]*=[ \t]*(` + parameterValue + `)`)
	tokenParamRegex    = regexp.MustCompile(`(?i)((?:^|[?&])(?:` + keyAlternation(maskgrammar.TokenKeys()) + `)[ \t]*=[ \t]*)` + parameterValue)
	bearerRegex        = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9\-._~+/]+=*`)
	bearerAnchored     = regexp.MustCompile(`^(?:` + bearerRegex.String() + `)`)
)

// DHF-REQ: keel/requirement-206, keel/requirement-213
var defaultRules = []compiledRule{
	{id: "url_password", trigger: "://", re: dsnRegex, replacement: func(match string) string {
		user := dsnRegex.FindStringSubmatch(match)[1]
		return "://" + user + ":***@"
	}},
	{id: "url_token_user", trigger: "://", re: dsnRegex, replacement: func(match string) string {
		parts := dsnRegex.FindStringSubmatch(match)
		if maskgrammar.HasTokenUserPrefix(parts[1]) || strings.EqualFold(parts[2], oauthBasicPassword) {
			return "://***:" + parts[2] + "@"
		}
		return match
	}},
	// A user with an empty password is a token too; the colon stays (owner decision 2026-12-23).
	{id: "url_token", trigger: "://", re: tokenUserinfoRegex, replacement: func(match string) string {
		if strings.HasSuffix(match, ":@") {
			return "://***:@"
		}
		return "://***@"
	}},
	{id: "password_param", maskedValue: true, trigger: "password", unicodeFold: true, window: windowLine, re: credParamRegex, replacement: func(match string) string { return credParamRegex.FindStringSubmatch(match)[1] + "***" }},
	{id: "token_param", maskedValue: true, trigger: "token", unicodeFold: true, window: windowLine, re: tokenParamRegex, replacement: func(match string) string { return tokenParamRegex.FindStringSubmatch(match)[1] + "***" }},
	{id: "bearer", trigger: "bearer", window: windowAnchored, anchored: bearerAnchored, re: bearerRegex, replacement: func(match string) string { return bearerRegex.FindStringSubmatch(match)[1] + "[REDACTED]" }},
	tokenShape("github_token", "gh", `gh[pousr]_[A-Za-z0-9]{36,}`, ""),
	tokenShape("github_pat", "github_pat_", `github_pat_[A-Za-z0-9_]{20,}`, ""),
	tokenShape("gitlab_token", "glpat-", `glpat-[A-Za-z0-9_-]{20,}`, ""),
	tokenShape("anthropic_key", "sk-ant-", `sk-ant-[A-Za-z0-9_-]{20,}`, ""),
	tokenShape("openai_key", "sk-proj-", `sk-proj-[A-Za-z0-9_-]{20,}`, ""),
	tokenShape("aws_access_key_id", "ia", `(?:AKIA|ASIA)[A-Z0-9]{16}`, upperDigits),
	tokenShape("google_api_key", "AIza", `AIza[A-Za-z0-9_-]{35}`, tokenAlphabet),
	tokenShape("slack_token", "xox", `xox[abeoprs]-[A-Za-z0-9-]{10,}`, ""),
	tokenShape("stripe_key", "k_", `(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{24,}`, ""),
	tokenShape("npm_token", "npm_", `npm_[A-Za-z0-9]{36}`, alphaDigits),
	tokenShape("pypi_token", "pypi-AgEIcHlwaS5vcmc", `pypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{50,}`, ""),
	tokenShape("huggingface_token", "hf_", `hf_[A-Za-z0-9]{34}`, alphaDigits),
	tokenShape("jwt", "eyJ", `eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`, ""),
	tokenShape("bcrypt", "$2", `\$2[abxy]\$[0-9]{2}\$[./A-Za-z0-9]{53}`, ""),
	{id: "authorization", trigger: "authorization:", find: authorizationSpans},
	{id: "cookie", trigger: "cookie:", find: cookieSpans},
	{id: "json_member", trigger: `"`, find: jsonMemberSpans},
	{id: "private_key", trigger: "private key-----", find: privateKeySpans, shape: true},
	// DHF-REQ: keel/requirement-213 (keel/issue-312)
	{id: "api_key_param", maskedValue: true, trigger: "api", window: windowLine, re: apiKeyParamRegex, capture: true},
}

const upperDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
const alphaDigits = upperDigits + "abcdefghijklmnopqrstuvwxyz"
const tokenAlphabet = alphaDigits + "_-"

// keyAlternation joins the built-in credential query keys of one rule into a
// regexp alternation, so the rule reads its key set from the shared grammar.
func keyAlternation(keys []string) string {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = regexp.QuoteMeta(k)
	}
	return strings.Join(quoted, "|")
}

// maskedParamValue reports whether the parameter value at s[start:] is the
// marker *** directly followed by the end of the text, whitespace, '&', '#',
// '"' or '\\': such a value is already masked and stays as it is.
//
// DHF-REQ: keel/requirement-213
func maskedParamValue(s string, start int) bool {
	if !strings.HasPrefix(s[start:], "***") {
		return false
	}
	next := start + len("***")
	if next == len(s) {
		return true
	}
	switch s[next] {
	case ' ', '\t', '\n', '\r', '\v', '\f', '&', '#', '"', '\\':
		return true
	}
	return false
}

func tokenShape(id, trigger, pattern, exact string) compiledRule {
	return compiledRule{id: id, trigger: asciiLower(trigger), re: regexp.MustCompile(pattern), capture: true, boundary: true, exactClass: exact, shape: true}
}

func tokenWord(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
