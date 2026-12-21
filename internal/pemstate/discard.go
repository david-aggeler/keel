package pemstate

import (
	"crypto/sha256"
	"hash"
	"strings"
)

// DiscardedLine classifies a physical line without retaining its contents. A
// framing label can itself exceed the writer's buffer limit, so matching END
// frames uses a digest rather than retaining the label. This is stream state,
// independent of whether the caller emits or discards the physical line.
// DHF-REQ: keel/requirement-213
type DiscardedLine struct {
	state                   *State
	position, first         int
	prefix, suffix          string
	label                   hash.Hash
	one                     [1]byte
	closing, space          bool
	dashes                  int
	seen, gap, foreign      bool
	header                  int
	endAtStart, endTrailing bool
	frameAtStart            bool
	anyBegin, open          bool
	opened                  [sha256.Size]byte
	expected                [sha256.Size]byte
}

// DiscardLine starts a classifier from the stream's current framing state.
func (s *State) DiscardLine() DiscardedLine {
	expected := s.endDigest
	if !s.digestEnd {
		expected = sha256.Sum256([]byte(s.end))
	}
	return DiscardedLine{state: s, expected: expected}
}

// Write advances classification across arbitrary write boundaries.
func (l *DiscardedLine) Write(p []byte) {
	for _, c := range p {
		trim := c == ' ' || c == '\t' || c == '\r'
		if !trim {
			if !l.seen {
				l.first = l.position
			}
			if l.gap {
				l.foreign = true
			}
			l.seen = true
			l.endTrailing = false
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=') {
				l.foreign = true
			}
		} else if l.seen {
			l.gap = true
		}
		// Header grammar: a letter, name characters, colon, then any value.
		switch l.header {
		case 0:
			if !trim {
				if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
					l.header = 1
				} else {
					l.header = -1
				}
			}
		case 1:
			if c == ':' {
				l.header = 2
			} else if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				l.header = -1
			}
		}
		l.frame(c)
		l.position++
	}
}

func (l *DiscardedLine) frame(c byte) {
	const opening = "-----BEGIN "
	const closing = "-----END "
	if l.label == nil {
		if l.prefix == "" {
			l.frameAtStart = l.position == l.first
		}
		l.prefix += string(c)
		for l.prefix != "" && !strings.HasPrefix(opening, l.prefix) && !strings.HasPrefix(closing, l.prefix) {
			l.prefix = l.prefix[1:]
			l.frameAtStart = l.position-len(l.prefix)+1 == l.first
		}
		if l.prefix == opening || l.prefix == closing {
			l.closing = l.prefix == closing
			l.label = sha256.New()
			_, _ = l.label.Write([]byte(closing))
			l.suffix = ""
			l.space = true // rejects an empty first word or a leading space
			l.dashes = 0
			l.prefix = ""
		}
		return
	}
	if c == '-' {
		l.dashes++
		if l.dashes < 5 {
			return
		}
		if !l.space && (l.suffix == "PRIVATE KEY" || l.suffix == " PRIVATE KEY") {
			_, _ = l.label.Write([]byte("-----"))
			var digest [sha256.Size]byte
			l.label.Sum(digest[:0])
			if !l.closing {
				if !l.open {
					l.open = true
					l.opened = digest
				}
				l.anyBegin = true
			} else {
				if l.open && l.opened == digest {
					l.open = false
				}
				if l.frameAtStart && l.expected == digest {
					l.endAtStart = true
					l.endTrailing = true
				}
			}
		}
		l.label = nil
		l.prefix = "-----"
		l.frameAtStart = l.position-4 == l.first
		return
	}
	valid := c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ' ' && !l.space
	if l.dashes != 0 || !valid {
		l.label = nil
		l.prefix = strings.Repeat("-", l.dashes)
		l.frame(c)
		return
	}
	l.space = c == ' '
	l.one[0] = c
	_, _ = l.label.Write(l.one[:])
	l.suffix += string(c)
	if len(l.suffix) > 12 {
		l.suffix = l.suffix[len(l.suffix)-12:]
	}
}

// Finish advances stream state once, after the complete discarded line, and
// reports whether the line contains private-key material.
func (l *DiscardedLine) Finish() bool {
	s := l.state
	masked := l.anyBegin || s.end != "" && (!l.seen || !l.foreign || !s.body && l.header == 2 || l.endAtStart && l.endTrailing)
	if l.open {
		s.end = "digest"
		s.endDigest = l.opened
		s.digestEnd = true
		s.body = false
	} else if !l.anyBegin && s.end != "" {
		if l.endAtStart && l.endTrailing || l.seen && l.foreign && (s.body || l.header != 2) {
			s.end = ""
			s.body = false
		} else {
			s.body = s.body || l.seen && !l.foreign
		}
	}
	*l = DiscardedLine{}
	return masked
}
