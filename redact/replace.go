package redact

import (
	"regexp"
	"strings"
)

func replace(s string, offsets []int, re *regexp.Regexp, replacement func(string) string) (string, []int) {
	return replaceSpans(s, offsets, re.FindAllStringIndex(s, -1), replacement)
}

func replaceSpans(s string, offsets []int, matches [][]int, replacement func(string) string) (string, []int) {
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
