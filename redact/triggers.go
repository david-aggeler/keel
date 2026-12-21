package redact

// triggerMachine is a byte automaton shared by rule and value prefilters.
// Non-ASCII input takes the full matching path to preserve Unicode folding.
type triggerMachine struct{ nodes []triggerNode }
type triggerNode struct {
	next [128]uint32
	fail uint32
	hit  bool
}

func compileTriggers(rules []compiledRule, values []valuePattern) *triggerMachine {
	m := &triggerMachine{nodes: []triggerNode{{}}}
	add := func(s string) {
		at := uint32(0)
		for i := 0; i < len(s); i++ {
			c := lower(s[i])
			if c >= 128 {
				return
			}
			next := m.nodes[at].next[c]
			if next == 0 {
				next = uint32(len(m.nodes))
				m.nodes = append(m.nodes, triggerNode{})
				m.nodes[at].next[c] = next
			}
			at = next
		}
		m.nodes[at].hit = true
	}
	for _, r := range rules {
		add(r.trigger)
	}
	for _, v := range values {
		add(v.trigger)
	}
	var queue []uint32
	for _, next := range m.nodes[0].next {
		if next != 0 {
			queue = append(queue, next)
		}
	}
	for head := 0; head < len(queue); head++ {
		at := queue[head]
		for c := 0; c < 128; c++ {
			next := m.nodes[at].next[c]
			fallback := m.nodes[m.nodes[at].fail].next[c]
			if next == 0 {
				m.nodes[at].next[c] = fallback
				continue
			}
			m.nodes[next].fail = fallback
			m.nodes[next].hit = m.nodes[next].hit || m.nodes[fallback].hit
			queue = append(queue, next)
		}
	}
	return m
}

func triggerMatch[T ~string | ~[]byte](m *triggerMachine, src T) bool {
	at := uint32(0)
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c >= 128 {
			return true
		}
		at = m.nodes[at].next[lower(c)]
		if m.nodes[at].hit {
			return true
		}
	}
	return false
}
