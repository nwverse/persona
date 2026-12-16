package codexgoal

import "slices"

// Link is one open, non-released task linked to the same Codex session. Its fields stay private so
// the package keeps the application record habit out of the library ratchet; the root adapter
// builds it from its Todo shape through NewLink.
type Link struct {
	waiting    bool
	generation string
}

// NewLink builds a session link from the task's wait state and stable wait generation ("" when
// the task is not waiting).
func NewLink(waiting bool, generation string) Link {
	return Link{waiting: waiting, generation: generation}
}

func (l Link) Waiting() bool    { return l.waiting }
func (l Link) Generation() string { return l.generation }

// SessionPauseAllowed is the session-wide pause rule: a Codex session is shared by every linked
// task, and pausing its /goal stops the whole thread. A pause is allowed only when every linked
// task is waiting. One active, working or just-woken task blocks the pause, even when another
// linked task has entered a wait (#33849). An empty link set never pauses.
func SessionPauseAllowed(links []Link) bool {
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

// AggregateWaitGeneration names the all-waiting session episode from the linked task generations.
// It is deterministic for the same set so the node dedupes the session pause and a restart
// reconciliation sees the same identity. It returns "" unless every link is waiting with a
// non-empty generation.
func AggregateWaitGeneration(links []Link) string {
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
	// A single task keeps its bare generation so existing fence/dedupe identity is unchanged;
	// several tasks get a stable composite identity.
	if len(gens) == 1 {
		return gens[0]
	}
	return "session:" + stableHash(gens)
}
