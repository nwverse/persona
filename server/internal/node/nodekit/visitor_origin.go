package nodekit

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// VisitorRun is what the node keeps of a visitor's session on a runtime that can run commands (Pi): since when there is
// one, when it was last active, and the process it is live in, by its id and its start (procinfo.StartMark). Alone says
// that this process runs no other session.
type VisitorRun struct {
	from, seen time.Time
	pid        int
	start      string
	alone      bool
}

// visitorRunWire is a VisitorRun as the session's state keeps it.
type visitorRunWire struct {
	From  time.Time `json:"from,omitzero"`
	Seen  time.Time `json:"seen,omitzero"`
	PID   int       `json:"pid,omitempty"`
	Start string    `json:"start,omitempty"`
	Alone bool      `json:"alone,omitempty"`
}

// NewVisitorRun is the run of a session begun and last active at from.
func NewVisitorRun(from time.Time) *VisitorRun { return &VisitorRun{from: from, seen: from} }

func (r VisitorRun) MarshalJSON() ([]byte, error) {
	return json.Marshal(visitorRunWire{r.from, r.seen, r.pid, r.start, r.alone})
}

func (r *VisitorRun) UnmarshalJSON(b []byte) error {
	var w visitorRunWire
	err := json.Unmarshal(b, &w)
	*r = VisitorRun{w.From, w.Seen, w.PID, w.Start, w.Alone}
	return err
}

// Sent is r once a message went to the session, whose turn starts processes before its runtime says that it works.
func (r VisitorRun) Sent(now time.Time) *VisitorRun { r.seen = now; return &r }

// Listed is r as a runtime lists the session now, live in process pid (0: not live), alone there or not; nil when there
// is nothing new to keep.
func (r VisitorRun) Listed(row proto.Session, pid int, alone bool, now time.Time) *VisitorRun {
	was := r
	if r.pid, r.start, r.alone = 0, "", false; row.Status != proto.StatusOffline && pid > 0 {
		r.pid, r.start, r.alone = pid, procinfo.StartMark(pid), alone
	}
	if row.UpdatedAt.After(r.seen) {
		r.seen = row.UpdatedAt
	}
	if atWork(row) {
		r.seen = now
	}
	if r.pid == was.pid && r.start == was.start && r.alone == was.alone && r.seen.Sub(was.seen) <= 30*time.Second {
		return nil
	}
	return &r
}

// LiveIn says whether the session was last live in one of pids.
func (r VisitorRun) LiveIn(pids []int) bool { return r.pid > 0 && slices.Contains(pids, r.pid) }

func atWork(row proto.Session) bool {
	return row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked
}

const (
	// visitorQuiet is how long after its last sign of activity a session may still have started a process: what a
	// message just sent sets off, before its runtime says that it works.
	visitorQuiet = 2 * time.Minute
	// startSlack covers how coarsely the system tells a process's start.
	startSlack = 2 * time.Second
)

// VisitorSpan is when a visitor's session may have started processes (until zero: it still may), and the process it is
// live in (pid 0: none known).
type VisitorSpan struct {
	session     string
	from, until time.Time
	pid         int
	alone       bool
}

// Span is r, session's, now. listed: a connected runtime lists the session, as row. A session no
// runtime lists may be at work all the same while its process runs: its runtime has yet to come back. A process id another
// process has by now says nothing. A session whose start was not kept counts since the node started (up).
func (r VisitorRun) Span(session string, row proto.Session, listed bool, up, now time.Time) VisitorSpan {
	if r.from.IsZero() {
		r.from = up
	}
	s := VisitorSpan{session: session, from: r.from.Add(-startSlack), until: r.seen.Add(visitorQuiet)}
	if r.pid > 0 && r.start != "" && procinfo.StartMark(r.pid) == r.start {
		s.pid, s.alone = r.pid, r.alone
	}
	if listed && atWork(row) || !listed && s.pid > 0 || !now.After(s.until) {
		s.until = time.Time{}
	}
	return s
}

// may says whether the session may have started p.
func (s VisitorSpan) may(p Process) bool {
	if p.start.IsZero() { // not told: it may, as long as it may start any
		return s.until.IsZero()
	}
	return !p.start.Before(s.from) && (s.until.IsZero() || !p.start.After(s.until))
}

// Process is one of a request's processes: the one that asks, then its parents. start is zero where the system does not
// tell. adopts says that a process whose parent has ended may get this one as its parent (init, or the node); shared,
// that it runs sessions of its own, the owner's and visitors' alike.
type Process struct {
	pid            int
	start          time.Time
	adopts, shared bool
}

// ProcessesOf are line's processes. node are the node's own and its parents; shared those that run several sessions.
func ProcessesOf(line, node, shared []int) (out []Process) {
	for _, pid := range line {
		at, _ := procinfo.StartTime(pid)
		out = append(out, Process{pid: pid, start: at, adopts: slices.Contains(node, pid) || adoptsOrphans(pid), shared: slices.Contains(shared, pid)})
	}
	return out
}

// WhoseProcess says whose session line is in, by spans: session, the visitor's whose own process is in it; else unsure,
// the visitors' it may be of, as none of its processes tells. A process below one that runs several sessions, or whose
// own parent is gone, is known by its start alone: it may be of each session that could start processes then. shared
// says that it is the former, which no other sign can show to be the owner's.
func WhoseProcess(line []Process, spans []VisitorSpan) (session string, unsure []string, shared bool) {
	add := func(s VisitorSpan) {
		if !slices.Contains(unsure, s.session) {
			unsure = append(unsure, s.session)
		}
	}
	if len(line) == 0 { // the system does not tell who asks
		for _, s := range spans {
			if s.until.IsZero() {
				add(s)
			}
		}
		return "", unsure, false
	}
	top := len(line) - 1
	for i, p := range line {
		here := slices.DeleteFunc(slices.Clone(spans), func(s VisitorSpan) bool { return s.pid != p.pid })
		if at := slices.IndexFunc(here, func(s VisitorSpan) bool { return s.alone }); at >= 0 {
			return here[at].session, nil, false
		}
		if p.adopts {
			top = i - 1
			break
		}
		if !p.shared && len(here) == 0 {
			continue
		}
		child := line[max(i-1, 0)]
		for _, s := range spans {
			if (s.pid == 0 || s.pid == p.pid) && (i == 0 && s.until.IsZero() || i > 0 && s.may(child)) {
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

// RuntimeMayAsk says whether a runtime, whose process and its parents are line, may ask for tools: not when a visitor's
// session started it, or may have and it is one of its own (own: not many sessions' alike) whose parent has ended; nor for
// a session it does not run (unnamed) while it may run one of theirs.
func RuntimeMayAsk(line []Process, spans []VisitorSpan, own, unnamed bool) bool {
	if len(line) > 1 {
		if id, unsure, shared := WhoseProcess(line[1:], spans); id != "" || shared && len(unsure) > 0 {
			return false
		}
	}
	if own && (len(line) == 1 || line[1].adopts) {
		self := line[0]
		self.shared = false
		others := slices.DeleteFunc(slices.Clone(spans), func(s VisitorSpan) bool { return s.pid == self.pid })
		if _, unsure, _ := WhoseProcess([]Process{self}, others); len(unsure) > 0 {
			return false
		}
	}
	return !unnamed || !slices.ContainsFunc(spans, func(s VisitorSpan) bool { return s.pid == line[0].pid || s.pid == 0 && s.until.IsZero() })
}

// OwnPi says whether a runtime is a Pi of its own (a terminal's, or one a program runs), not pi-web, whose one process
// runs many sessions, or its companion.
func OwnPi(agent, runtime string) bool {
	return agent == "pi" && runtime != "pi-web" && runtime != "pi-files"
}

// Below is line up to the first of node.
func Below(line, node []int) []int {
	if i := slices.IndexFunc(line, func(pid int) bool { return slices.Contains(node, pid) }); i >= 0 {
		return line[:i]
	}
	return line
}

// adoptsOrphans says whether the system gives pid the processes whose parent has ended: a user's systemd, or another
// init. The first process does too; lineages stop below it.
func adoptsOrphans(pid int) bool {
	name, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	return err == nil && slices.Contains([]string{"systemd", "init"}, strings.TrimSpace(string(name)))
}
