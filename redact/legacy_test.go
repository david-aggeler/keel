// Package redact contains the credential redaction shared by keel's logging
// boundary and internal consumers that must preserve positions through it.
package redact_test

import (
	"regexp"
	"strings"
)

// Go's regexp \s is ASCII-only. Together, these classes match every rune for
// which unicode.IsSpace reports true.
const userinfoWhitespace = `\s\v\x{0085}\p{Z}`

// Frozen v0.19.0 reference; never used in production.
var (
	dsnRegex           = regexp.MustCompile(`://([^:` + `@/?#` + userinfoWhitespace + `]*):([^@/?#` + userinfoWhitespace + `]+)@`)
	tokenUserRegex     = regexp.MustCompile(`^(ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-)`)
	tokenUserinfoRegex = regexp.MustCompile(`://([^:` + `@/?#` + userinfoWhitespace + `]+)@`)
	credParamRegex     = regexp.MustCompile(`(?i)(password|sslpassword)=[^\s&]+`)
	tokenParamRegex    = regexp.MustCompile(`(?i)((?:^|[?&])(?:token|access_token)=)[^\s&]+`)
	bearerRegex        = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9\-._~+/]+=*`)
)

// String strips credential values from s.
func legacyString(s string) string {
	redacted, _ := legacyStringWithOffsets(s, nil)
	return redacted
}

// StringWithOffsets strips credential values from s and maps byte offsets into
// the result. An offset strictly inside a replaced credential span maps to -1.
func legacyStringWithOffsets(s string, offsets []int) (string, []int) {
	mapped := append([]int(nil), offsets...)
	s, mapped = replace(s, mapped, dsnRegex, func(match string) string {
		user := dsnRegex.FindStringSubmatch(match)[1]
		if tokenUserRegex.MatchString(user) {
			user = "***"
		}
		return "://" + user + ":***@"
	})
	s, mapped = replace(s, mapped, tokenUserinfoRegex, func(string) string { return "://***@" })
	s, mapped = replace(s, mapped, credParamRegex, func(match string) string {
		return credParamRegex.FindStringSubmatch(match)[1] + "=***"
	})
	s, mapped = replace(s, mapped, tokenParamRegex, func(match string) string {
		return tokenParamRegex.FindStringSubmatch(match)[1] + "***"
	})
	s, mapped = replace(s, mapped, bearerRegex, func(match string) string {
		return bearerRegex.FindStringSubmatch(match)[1] + "[REDACTED]"
	})
	return s, mapped
}

func replace(s string, offsets []int, re *regexp.Regexp, replacement func(string) string) (string, []int) {
	matches := re.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s, offsets
	}

	replacements := make([]string, len(matches))
	var out strings.Builder
	last := 0
	for i, match := range matches {
		replacements[i] = replacement(s[match[0]:match[1]])
		out.WriteString(s[last:match[0]])
		out.WriteString(replacements[i])
		last = match[1]
	}
	out.WriteString(s[last:])

	for i, offset := range offsets {
		if offset < 0 {
			continue
		}
		shift := 0
		for j, match := range matches {
			start, end := match[0], match[1]
			switch {
			case offset < start:
				offsets[i] = offset + shift
				goto nextOffset
			case offset == start:
				offsets[i] = start + shift
				goto nextOffset
			case offset < end:
				offsets[i] = -1
				goto nextOffset
			case offset == end:
				offsets[i] = start + shift + len(replacements[j])
				goto nextOffset
			default:
				shift += len(replacements[j]) - (end - start)
			}
		}
		offsets[i] = offset + shift
	nextOffset:
	}

	return out.String(), offsets
}
