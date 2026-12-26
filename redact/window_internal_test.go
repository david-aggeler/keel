package redact

import (
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/internal/maskgrammar"
)

// naiveIndexFold is the v0.20.0 containsFold scan, kept as the oracle.
func naiveIndexFold(s string, trigger string, unicodeFold bool) int {
	for i := 0; i+len(trigger) <= len(s); i++ {
		if lower(s[i]) != trigger[0] && !(unicodeFold && s[i] >= 0x80) {
			continue
		}
		if _, ok := foldMatchAt(s, i, trigger, unicodeFold); ok {
			return i
		}
	}
	return -1
}

// windowCorpus builds inputs from fragments around the windowed rules. The
// fragments are joined at run time so the committed source holds no match.
func windowCorpus(seed int64, n int) []string {
	r := rand.New(rand.NewSource(seed))
	parts := []string{
		"bear", "er", "BEAR", "ER", " ", "\t", "\n", "\r\n", "x", "_", "-", "=", "&", "?", "'", `"`, "\\", ",", "}", "[", "]",
		"pass", "word", "PASS", "WORD", "ssl", "pa", "\u017f", "to", "ken", "TO", "KEN", "toKen", "access_",
		"authorization:", "proxy-", "coo", "kie:", "set-", "abc123", "Zz9+/", "==", "://", "@",
	}
	out := make([]string, n)
	for i := range out {
		var b strings.Builder
		for j := r.Intn(40); j >= 0; j-- {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		out[i] = b.String()
	}
	return out
}

// DHF-TEST: keel/requirement-206, keel/ac-1070
func TestIndexFoldMatchesNaiveScan(t *testing.T) {
	triggers := []string{"bearer", "password", "token", "authorization:", "cookie:", "k_", "s"}
	for _, s := range windowCorpus(1, 1500) {
		for _, trigger := range triggers {
			for _, fold := range []bool{false, true} {
				want := naiveIndexFold(s, trigger, fold)
				if got := indexFold(s, 0, trigger, fold); got != want {
					t.Fatalf("indexFold(%q, %q, %v) = %d, want %d", s, trigger, fold, got, want)
				}
				// Successive calls on one finder match a fresh search.
				f := newFoldFinder(s, trigger, fold)
				for from := 0; from <= len(s); from++ {
					want := -1
					if j := naiveIndexFold(s[from:], trigger, fold); j >= 0 {
						want = from + j
					}
					if got := f.index(from); got != want {
						t.Fatalf("finder.index(%q, %q, %v, %d) = %d, want %d", s, trigger, fold, from, got, want)
					}
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-1070
func TestWindowedMatchesEqualWholeInputFindAll(t *testing.T) {
	for _, s := range windowCorpus(2, 6000) {
		for _, r := range defaultRules {
			switch r.window {
			case windowLine:
				if got, want := lineMatches(s, r.trigger, r.re, true), r.re.FindAllStringSubmatchIndex(s, -1); !sameMatches(got, want) {
					t.Fatalf("%s line window on %q: got %v, want %v", r.id, s, got, want)
				}
			case windowAnchored:
				if got, want := anchoredMatches(s, r.trigger, r.anchored), r.re.FindAllStringSubmatchIndex(s, -1); !sameMatches(got, want) {
					t.Fatalf("%s anchored on %q: got %v, want %v", r.id, s, got, want)
				}
			}
		}
		for _, h := range []struct {
			trigger string
			re      *regexp.Regexp
		}{{"authorization:", authorizationHeader}, {"cookie:", cookieHeader}} {
			if got, want := lineMatches(s, h.trigger, h.re, false), h.re.FindAllStringIndex(s, -1); !sameMatches(got, want) {
				t.Fatalf("%s line window on %q: got %v, want %v", h.trigger, s, got, want)
			}
		}
	}
}

func sameMatches(a, b [][]int) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// DHF-TEST: keel/requirement-206, keel/ac-1070
func TestMarkerIndexMatchesPrefixScan(t *testing.T) {
	// v0.20.0 insideMarker, kept as the oracle; since keel/issue-317 a span
	// may also end at the closing bracket.
	scan := func(s string, start, end int) bool {
		left := strings.LastIndexByte(s[:min(start+1, len(s))], '[')
		if left < 0 {
			return false
		}
		right := strings.IndexByte(s[left:], ']')
		if right < 0 || left+right < end-1 {
			return false
		}
		marker := s[left : left+right+1]
		if marker == "[REDACTED]" {
			return true
		}
		return strings.HasPrefix(marker, "[REDACTED:") && maskgrammar.ValidLabel(marker[len("[REDACTED:"):len(marker)-1])
	}
	r := rand.New(rand.NewSource(3))
	parts := []string{"[REDACTED]", "[REDACTED:a.b]", "[REDACTED:", "]", "[", "x", "REDACTED", ":", "[REDACTED:" + strings.Repeat("l", 70) + "]"}
	for n := 0; n < 3000; n++ {
		var b strings.Builder
		for j := r.Intn(12); j >= 0; j-- {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		s := b.String()
		m := newMarkerIndex(s, map[string]bool{"a.b": true})
		for start := 0; start <= len(s); start++ {
			for end := start; end <= len(s); end++ {
				// The oracle sees markers, own or foreign.
				if got, want := m.inside(start, end) != markerNone, scan(s, start, end); got != want {
					t.Fatalf("inside(%q, %d, %d) = %v, want %v", s, start, end, got, want)
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-1073
func TestMarkerIndexTellsOwnFromForeign(t *testing.T) {
	m := newMarkerIndex("[REDACTED:own] [REDACTED:other] [REDACTED] [x]", map[string]bool{"own": true})
	for _, tc := range []struct {
		at   int
		want markerKind
	}{{11, markerOwn}, {26, markerForeign}, {35, markerOwn}, {42, markerNone}} {
		if got := m.inside(tc.at, tc.at+1); got != tc.want {
			t.Errorf("inside at %d = %d, want %d", tc.at, got, tc.want)
		}
	}
}
