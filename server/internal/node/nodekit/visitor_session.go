package nodekit

import (
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// visitorRecent is how long a visitor's session counts as one that may still ask after the last thing known of it, though
// nothing the node looks at has it: what it looks at can be a moment behind.
const visitorRecent = time.Hour

// VisitorMayAsk says whether a visitor's session that can run commands may still ask for tools. It may until something
// shows it over: that nothing is known of it, or that time went by, shows nothing.
//
//   - seen: a process, a terminal or a runtime has it now.
//   - last is the last thing known of it: its start, a message to it, or a line of its transcript.
//   - over are when it was shown over (archived, closed, its terminal gone, the computer restarted; zero: not): one of
//     them after last, and it is, until something is known of it again.
//   - gone says whether what runs it was read whole and has it no more. Not asked while last is recent.
func VisitorMayAsk(seen bool, last, now time.Time, gone func() bool, over ...time.Time) bool {
	switch {
	case seen:
		return true
	case slices.ContainsFunc(over, func(at time.Time) bool { return at.After(last) }):
		return false
	}
	return now.Sub(last) < visitorRecent || !gone()
}

// Exits remembers the process each session was last seen in, to tell one that ended from one that is not seen.
type Exits struct {
	mu   sync.Mutex
	seen map[string]seenProcess
}

type seenProcess struct {
	pid int
	id  osproc.ProcIdentity
}

// Exited notes session as run by pid now, or (0) says whether the process it was last seen in has ended: false for one
// never seen.
func (e *Exits) Exited(session string, pid int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if pid == 0 {
		p := e.seen[session]
		return p.id.GoneFrom(p.pid)
	}
	if e.seen == nil {
		e.seen = map[string]seenProcess{}
	}
	if p := e.seen[session]; p.pid != pid || !p.id.StillIs(pid) {
		e.seen[session] = seenProcess{pid: pid, id: osproc.Identify(pid)}
	}
	return false
}
