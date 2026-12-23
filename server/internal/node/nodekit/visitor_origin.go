package nodekit

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// VisitorRun is what the node keeps of a visitor's session on a runtime that can run commands (Pi): since when there is
// one, when it was last active, and the process it is live in, by its id and its start (procinfo.StartMark). Alone says
// that this process runs no other session.
type VisitorRun struct {
	From  time.Time `json:"from,omitzero"`
	Seen  time.Time `json:"seen,omitzero"`
	PID   int       `json:"pid,omitempty"`
	Start string    `json:"start,omitempty"`
	Alone bool      `json:"alone,omitempty"`
}

const (
	// visitorQuiet is how long after its last sign of activity a session may still have started a process: what a
	// message just sent sets off, before its runtime says that it works.
	visitorQuiet = 2 * time.Minute
	// startSlack covers how coarsely the system tells a process's start.
	startSlack = 2 * time.Second
)

// VisitorSpan is when a visitor's session may have started processes (Until zero: it still may), and the process it is
// live in (PID 0: none known).
type VisitorSpan struct {
	Session     string
	From, Until time.Time
	PID         int
	Alone       bool
}

// Span is r, session's, now. listed: a connected runtime lists the session, working in a turn or not. A session no
// runtime lists may be at work all the same while its process runs: its runtime has yet to come back. A process id another
// process has by now says nothing. A session whose start was not kept counts since the node started (up).
func (r VisitorRun) Span(session string, listed, working bool, up, now time.Time, still func(pid int, start string) bool) VisitorSpan {
	if r.From.IsZero() {
		r.From = up
	}
	s := VisitorSpan{Session: session, From: r.From.Add(-startSlack), Until: r.Seen.Add(visitorQuiet)}
	if r.PID > 0 && still(r.PID, r.Start) {
		s.PID, s.Alone = r.PID, r.Alone
	}
	if working || !listed && s.PID > 0 || !now.After(s.Until) {
		s.Until = time.Time{}
	}
	return s
}

// may says whether the session may have started p.
func (s VisitorSpan) may(p Process) bool {
	if p.Start.IsZero() { // not told: it may, as long as it may start any
		return s.Until.IsZero()
	}
	return !p.Start.Before(s.From) && (s.Until.IsZero() || !p.Start.After(s.Until))
}

// Process is one of a request's processes: the one that asks, then its parents. Start is zero where the system does not
// tell. Adopts says that a process whose parent has ended may get this one as its parent (init, or the node); Shared,
// that it runs sessions of its own, the owner's and visitors' alike.
type Process struct {
	PID            int
	Start          time.Time
	Adopts, Shared bool
}

// WhoseProcess says whose session line is in, by spans: session, the visitor's whose own process is in it; else unsure,
// the visitors' it may be of, as none of its processes tells. A process below one that runs several sessions, or whose
// own parent is gone, is known by its start alone: it may be of each session that could start processes then. shared
// says that it is the former, which no other sign can show to be the owner's.
func WhoseProcess(line []Process, spans []VisitorSpan) (session string, unsure []string, shared bool) {
	add := func(s VisitorSpan) {
		if !slices.Contains(unsure, s.Session) {
			unsure = append(unsure, s.Session)
		}
	}
	if len(line) == 0 { // the system does not tell who asks
		for _, s := range spans {
			if s.Until.IsZero() {
				add(s)
			}
		}
		return "", unsure, false
	}
	top := len(line) - 1
	for i, p := range line {
		here := slices.DeleteFunc(slices.Clone(spans), func(s VisitorSpan) bool { return s.PID != p.PID })
		if at := slices.IndexFunc(here, func(s VisitorSpan) bool { return s.Alone }); at >= 0 {
			return here[at].Session, nil, false
		}
		if p.Adopts {
			top = i - 1
			break
		}
		if !p.Shared && len(here) == 0 {
			continue
		}
		child := line[max(i-1, 0)]
		for _, s := range spans {
			if (s.PID == 0 || s.PID == p.PID) && (i == 0 && s.Until.IsZero() || i > 0 && s.may(child)) {
				add(s)
				shared = true
			}
		}
	}
	if top >= 0 && !shared {
		for _, s := range spans {
			if s.may(line[top]) {
				add(s)
			}
		}
	}
	return "", unsure, shared
}

// AdoptsOrphans says whether the system gives pid the processes whose parent has ended: a user's systemd, or another
// init. The first process does too; lineages stop below it.
func AdoptsOrphans(pid int) bool {
	name, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	return err == nil && slices.Contains([]string{"systemd", "init"}, strings.TrimSpace(string(name)))
}
