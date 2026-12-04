package custodyadapt

import "slices"

// Rung is one level a card of an agent climbs (the unified dispatch and supervision design, section 3.3.2): a
// conversation (Machine empty: the one that dispatched the agent, its space's supervisor, main) or an agent between the
// asker and that conversation (an agent that started a helper), which is a rung of its own.
type Rung struct {
	Machine string
	Session string
}

// Agent says whether r is an agent's rung rather than a conversation's.
func (r Rung) Agent() bool { return r.Machine != "" }

// Rungs are the levels of a chain as the ladder of a card the asker raised, nearest first: every agent between the
// asker and its conversation, then the conversations. The asker itself is left out, and so is a level named twice.
func Rungs(levels []Record, askerMachine, asker string) []Rung {
	var out []Rung
	for _, l := range levels {
		r := Rung{Machine: l.Machine, Session: l.Session}
		if r.Session == "" || r.Session == asker && (r.Machine == "" || r.Machine == askerMachine) || slices.Contains(out, r) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Conversation is the nearest conversation among levels: the one that dispatched the agent, directly or through the
// agents above it; "" when no level is one.
func Conversation(levels []Record) string {
	for _, l := range levels {
		if l.Machine == "" && l.Session != "" {
			return l.Session
		}
	}
	return ""
}
