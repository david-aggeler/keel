package redact

import "regexp"

// Preserve the v0.19.0 expressions, rule order and replacements. The trigger
// belongs to each rule; it is necessary, not sufficient, for a match.
const userinfoWhitespace = `\s\v\x{0085}\p{Z}`

var (
	dsnRegex           = regexp.MustCompile(`://([^:@/?#` + userinfoWhitespace + `]*):([^@/?#` + userinfoWhitespace + `]+)@`)
	tokenUserRegex     = regexp.MustCompile(`^(ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-)`)
	tokenUserinfoRegex = regexp.MustCompile(`://([^:@/?#` + userinfoWhitespace + `]+)@`)
	credParamRegex     = regexp.MustCompile(`(?i)(password|sslpassword)=[^\s&]+`)
	tokenParamRegex    = regexp.MustCompile(`(?i)((?:^|[?&])(?:token|access_token)=)[^\s&]+`)
	bearerRegex        = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9\-._~+/]+=*`)
)

// DHF-REQ: keel/requirement-206
var defaultRules = []compiledRule{
	{id: "dsn-password", trigger: "://", re: dsnRegex, replacement: func(match string) string {
		user := dsnRegex.FindStringSubmatch(match)[1]
		if tokenUserRegex.MatchString(user) {
			user = "***"
		}
		return "://" + user + ":***@"
	}},
	{id: "token-userinfo", trigger: "://", re: tokenUserinfoRegex, replacement: func(string) string { return "://***@" }},
	{id: "password", trigger: "password=", unicodeFold: true, re: credParamRegex, replacement: func(match string) string { return credParamRegex.FindStringSubmatch(match)[1] + "=***" }},
	{id: "token", trigger: "token=", unicodeFold: true, re: tokenParamRegex, replacement: func(match string) string { return tokenParamRegex.FindStringSubmatch(match)[1] + "***" }},
	{id: "bearer", trigger: "bearer", re: bearerRegex, replacement: func(match string) string { return bearerRegex.FindStringSubmatch(match)[1] + "[REDACTED]" }},
}
