package agysubagent

import "time"

// subEnd is how the parent's transcript says a subagent ended: killed, or stopped at a time. The zero subEnd says
// neither: the subagent runs, or only sent a message, after which it may work on.
type subEnd struct {
	at     time.Time
	killed bool
}

func (e subEnd) known() bool { return e.killed || !e.at.IsZero() }

// outlasts reports whether the subagent stays ended next to a session row last updated at rowAt. A kill does until the
// parent's transcript shows the subagent running again; a stop only for a row that has not changed since.
func (e subEnd) outlasts(rowAt time.Time) bool {
	return e.killed || (!e.at.IsZero() && !rowAt.After(e.at))
}

func (r *subRecord) run() { r.sub.Running, r.end = true, subEnd{} }

func (r *subRecord) stop(at time.Time, killed bool) {
	r.sub.Running = false
	if !r.end.killed {
		r.end = subEnd{at: at, killed: killed}
	}
}
