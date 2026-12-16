package codexgoal

import "slices"

// Link is one open, non-released task linked to the same Codex session. Fields stay private so
// the library ratchet does not count an exported-field record; the root adapter builds it.
type Link struct {
	waiting    bool
	generation string
}

// NewLink builds a session link from the task's wait state and stable wait generation.
func NewLink(waiting bool, generation string) Link {
	return Link{waiting: waiting, generation: generation}
}

func (l Link) Waiting() bool      { return l.waiting }
func (l Link) Generation() string { return l.generation }

// AllWaiting reports whether every linked task is waiting. One active/just-woken sibling blocks
// the session pause even when the triggering task is waiting (#33849). An empty set never pauses.
func AllWaiting(links []Link) bool {
	if len(links) == 0 {
		return false
	}
	for _, l := range links {
		if !l.waiting {
			return false
		}
	}
	return true
}

// PauseAllowed is the session-wide pause rule with the wake fence applied: the pause is allowed
// only when every link waits and the aggregate generation is not fenced by a just-resumed wake.
func PauseAllowed(links []Link, fenced bool) bool {
	return AllWaiting(links) && !fenced
}

// AggregateGeneration names the all-waiting session episode. It returns "" unless every link waits
// with a non-empty generation. One task keeps its bare identity; several get a stable composite.
func AggregateGeneration(links []Link) string {
	gens := make([]string, 0, len(links))
	for _, l := range links {
		if !l.waiting || l.generation == "" {
			return ""
		}
		gens = append(gens, l.generation)
	}
	if len(gens) == 0 {
		return ""
	}
	slices.Sort(gens)
	if len(gens) == 1 {
		return gens[0]
	}
	return "session:" + stableHash(gens)
}
