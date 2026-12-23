package redact

import (
	"bytes"
	"regexp"
	"strings"
)

// Literal search and windowed matching (keel/issue-313). A case-insensitive
// regexp without a literal prefix steps its automaton over every input byte.
// The trigger literal that every match contains is found with IndexByte
// instead, and the unchanged regexp runs only on the line or at the position
// that holds it, so the result equals a whole-input FindAll.

func indexByteT[T ~string | ~[]byte](s T, c byte) int {
	switch v := any(s).(type) {
	case string:
		return strings.IndexByte(v, c)
	case []byte:
		return bytes.IndexByte(v, c)
	}
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// foldMatchAt reports whether trigger matches s at i under the folding of
// containsFold, and returns the end of the match.
func foldMatchAt[T ~string | ~[]byte](s T, i int, trigger string, unicodeFold bool) (int, bool) {
	j, pos := 0, i
	for j < len(trigger) && pos < len(s) {
		switch {
		case lower(s[pos]) == trigger[j]:
			pos++
		// Long s and Kelvin sign are the only non-ASCII runes in Unicode
		// simple-fold cycles containing ASCII letters. Default (?i) regexps
		// accept them; consumer triggers stay ASCII-only.
		case unicodeFold && trigger[j] == 's' && pos+1 < len(s) && s[pos] == 0xc5 && s[pos+1] == 0xbf:
			pos += 2
		case unicodeFold && trigger[j] == 'k' && pos+2 < len(s) && s[pos] == 0xe2 && s[pos+1] == 0x84 && s[pos+2] == 0xaa:
			pos += 3
		default:
			return pos, false
		}
		j++
	}
	return pos, j == len(trigger)
}

// foldFinder finds successive matches of a lower-case trigger without regard
// to ASCII case (and, with unicodeFold, with the long s and the Kelvin sign).
// Candidate starts come from IndexByte per possible first byte; each byte's
// next position is kept across calls, so a whole scan reads every byte of s
// at most once per first byte.
type foldFinder[T ~string | ~[]byte] struct {
	s           T
	trigger     string
	unicodeFold bool
	first       [3]byte
	next        [3]int
	n           int
}

func newFoldFinder[T ~string | ~[]byte](s T, trigger string, unicodeFold bool) foldFinder[T] {
	f := foldFinder[T]{s: s, trigger: trigger, unicodeFold: unicodeFold}
	if trigger == "" {
		return f
	}
	t0 := trigger[0]
	f.first[f.n] = t0
	f.n++
	if t0 >= 'a' && t0 <= 'z' {
		f.first[f.n] = t0 - ('a' - 'A')
		f.n++
	}
	if unicodeFold && t0 == 's' {
		f.first[f.n] = 0xc5 // first byte of U+017F long s
		f.n++
	} else if unicodeFold && t0 == 'k' {
		f.first[f.n] = 0xe2 // first byte of U+212A Kelvin sign
		f.n++
	}
	for k := 0; k < f.n; k++ {
		f.next[k] = -2 // not searched yet
	}
	return f
}

// index returns the first match at or after from, or -1. Calls must not
// decrease from.
func (f *foldFinder[T]) index(from int) int {
	if f.trigger == "" {
		return from
	}
	for i := from; i < len(f.s); {
		best := -1
		for k := 0; k < f.n; k++ {
			if f.next[k] == -2 || f.next[k] >= 0 && f.next[k] < i {
				if j := indexByteT(f.s[i:], f.first[k]); j >= 0 {
					f.next[k] = i + j
				} else {
					f.next[k] = -1
				}
			}
			if f.next[k] >= 0 && (best < 0 || f.next[k] < best) {
				best = f.next[k]
			}
		}
		if best < 0 {
			return -1
		}
		if _, ok := foldMatchAt(f.s, best, f.trigger, f.unicodeFold); ok {
			return best
		}
		i = best + 1
	}
	return -1
}

func indexFold[T ~string | ~[]byte](s T, from int, trigger string, unicodeFold bool) int {
	f := newFoldFinder(s, trigger, unicodeFold)
	return f.index(from)
}

// lineMatches returns re's FindAll result for s, for a regexp whose matches
// never contain '\n' and always contain trigger. It runs re only on the lines
// that contain trigger. A window that does not start the input includes the
// preceding '\n', so \b, ^ and a consumed delimiter see the same context as
// in the whole input, and no match can start at that byte.
func lineMatches(s, trigger string, re *regexp.Regexp, withGroups bool) [][]int {
	var result [][]int
	finder := newFoldFinder(s, trigger, true)
	for from := 0; from < len(s); {
		p := finder.index(from)
		if p < 0 {
			break
		}
		start := strings.LastIndexByte(s[from:p], '\n')
		if start >= 0 {
			start += from // the '\n' itself
		} else if from > 0 {
			start = from - 1 // from is just past a '\n'
		} else {
			start = 0
		}
		end := len(s)
		if j := strings.IndexByte(s[p:], '\n'); j >= 0 {
			end = p + j
		}
		window := s[start:end]
		var found [][]int
		if withGroups {
			found = re.FindAllStringSubmatchIndex(window, -1)
		} else {
			found = re.FindAllStringIndex(window, -1)
		}
		for _, m := range found {
			for k := range m {
				if m[k] >= 0 {
					m[k] += start
				}
			}
			result = append(result, m)
		}
		from = end + 1
	}
	return result
}

// anchoredMatches returns re's FindAll result for s, for a regexp that starts
// with \b and the literal trigger, using anchored, a copy of re anchored with
// ^. It tries anchored only at trigger positions that follow a non-word byte.
func anchoredMatches(s, trigger string, anchored *regexp.Regexp) [][]int {
	var result [][]int
	finder := newFoldFinder(s, trigger, true)
	for from := 0; from < len(s); {
		p := finder.index(from)
		if p < 0 {
			break
		}
		if p > 0 && tokenWord(s[p-1]) {
			from = p + 1
			continue
		}
		m := anchored.FindStringSubmatchIndex(s[p:])
		if m == nil {
			from = p + 1
			continue
		}
		for k := range m {
			if m[k] >= 0 {
				m[k] += p
			}
		}
		result = append(result, m)
		from = m[1]
	}
	return result
}
