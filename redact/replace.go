package redact

import (
	"sort"
	"strings"
)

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

	// matches are sorted and disjoint. shift[j] is the length change of the
	// output before match j, so each offset maps with one binary search
	// instead of a walk over all matches (keel/issue-313).
	shift := make([]int, len(matches)+1)
	for j, match := range matches {
		shift[j+1] = shift[j] + len(replacements[j]) - (match[1] - match[0])
	}
	for i, offset := range offsets {
		if offset < 0 {
			continue
		}
		// j is the first match whose end is at or after offset.
		j := sort.Search(len(matches), func(j int) bool { return matches[j][1] >= offset })
		if j == len(matches) {
			offsets[i] = offset + shift[j]
			continue
		}
		start, end := matches[j][0], matches[j][1]
		switch {
		case offset <= start:
			offsets[i] = offset + shift[j]
		case offset < end:
			offsets[i] = -1
		default: // offset == end
			offsets[i] = start + shift[j] + len(replacements[j])
		}
	}

	return out.String(), offsets
}
