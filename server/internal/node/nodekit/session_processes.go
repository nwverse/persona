package nodekit

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// SessionProcesses are the processes the runtimes' sessions run in, by session. A runtime's list is recorded here before
// anything else sees it, whether or not a hub is connected, so whoever finds a session listed finds its process too.
type SessionProcesses struct {
	at    map[string]sessionProcess
	heard map[string]bool // the processes whose lists were, as visitorProcess of several sessions
	turn  int             // of the last list
}

type sessionProcess struct {
	kept    string // as visitorProcess
	pid     int
	parents []int
	live    bool // it runs, not only listed as one that could
	turn    int  // the list it was last in
}

// RuntimeProcess is a connected runtime's process: line is its id, then its parents'. in is where a runtime of the same id
// ran that it takes the place of, kept as visitorProcess, when that is one of its parents ("" none): the sessions it lists
// are not its own, but those of the process that started it.
type RuntimeProcess struct {
	line []int
	in   string
}

func NewRuntimeProcess(line []int) RuntimeProcess { return RuntimeProcess{line: line} }

// InPlaceOf is p once its runtime takes the place of was's, which ran agent as runtime.
func (p RuntimeProcess) InPlaceOf(was RuntimeProcess, agent, runtime string) RuntimeProcess {
	if len(was.line) > 0 && len(p.line) > 1 && slices.Contains(p.line[1:], was.line[0]) {
		p.in = was.in
		if pid, _ := VisitorProcessRunning(p.in); pid == 0 {
			p.in = visitorProcess(was.line[0], OwnPi(agent, runtime))
		}
	}
	return p
}

// List records what the runtimes of p's process list now, all that lists adds; it copies none of it. own: it is one that
// runs a session at a time. A session that was listed by one of p's parents stays there, as a command of the session's own
// started p; else it runs in p now, unless p lists it as one that does not run and another process has it.
func (s *SessionProcesses) List(p RuntimeProcess, own bool, lists func(add func(rows []proto.Session))) {
	if len(p.line) == 0 || p.line[0] <= 0 { // the system does not tell
		return
	}
	if s.at == nil {
		s.at, s.heard = map[string]sessionProcess{}, map[string]bool{}
	}
	s.turn++
	pid, only, several := p.line[0], "", false
	here := sessionProcess{kept: visitorProcess(pid, own), pid: pid, parents: p.line[1:]}
	first := here
	if in, _ := VisitorProcessRunning(p.in); in > 0 {
		first = sessionProcess{kept: p.in, pid: in}
	}
	lists(func(rows []proto.Session) {
		for i := range rows {
			id, live := rows[i].SessionID, rows[i].Status != proto.StatusOffline
			several = several || only != "" && id != only
			only = id
			was, known := s.at[id]
			if known && was.turn == s.turn { // listed by two of the process's runtimes
				was.live = was.live || live
				s.at[id] = was
				continue
			}
			if known && was.pid != pid {
				if in, _ := VisitorProcessRunning(was.kept); in == 0 {
					known = false
				}
			}
			switch {
			case !known:
				was = first
			case was.pid == pid:
				was = here
			case slices.Contains(here.parents, was.pid):
				live = live || was.live
			case !live:
				continue
			default:
				was = here
			}
			was.live, was.turn = live, s.turn
			s.at[id] = was
		}
	})
	shared := visitorProcess(pid, false)
	if !s.heard[shared] { // a runtime's process that is new here: what has ended since the last one goes
		s.sweep()
		s.heard[shared] = true
	}
	for id, was := range s.at {
		if was.pid != pid {
			continue
		} else if was.turn != s.turn {
			delete(s.at, id)
		} else if several && was.kept == here.kept {
			was.kept = shared
			s.at[id] = was
		}
	}
}

// sweep drops what is recorded of processes that have ended.
func (s *SessionProcesses) sweep() {
	runs := map[string]bool{}
	ended := func(kept string) bool {
		if _, asked := runs[kept]; !asked {
			pid, _ := VisitorProcessRunning(kept)
			runs[kept] = pid > 0
		}
		return !runs[kept]
	}
	maps.DeleteFunc(s.at, func(_ string, at sessionProcess) bool { return ended(at.kept) })
	maps.DeleteFunc(s.heard, func(kept string, _ bool) bool { return ended(kept) })
}

// Where is the process session runs in, as visitorProcess says it ("" none known). kept is what its record says from
// before, as after the node started again: it holds while that process runs, until its runtime lists its sessions here, or
// another process that was not started from there runs the session.
func (s *SessionProcesses) Where(session, kept string) string {
	now, known := s.at[session]
	if pid, _ := VisitorProcessRunning(now.kept); known && pid == 0 { // it has ended
		delete(s.at, session)
		now, known = sessionProcess{}, false
	}
	if pid, _ := VisitorProcessRunning(kept); pid > 0 && pid != now.pid && (!now.live || slices.Contains(now.parents, pid)) && !s.heard[visitorProcess(pid, false)] {
		now = sessionProcess{kept: kept, pid: pid, live: true}
		if s.at == nil {
			s.at, s.heard = map[string]sessionProcess{}, map[string]bool{}
		}
		s.at[session] = now
	}
	if !now.live {
		return ""
	}
	return now.kept
}

// In are the sessions that run in process pid, as its runtimes listed them last.
func (s *SessionProcesses) In(pid int) (sessions []string) {
	for session, at := range s.at {
		if in, _ := VisitorProcessRunning(at.kept); in == pid && at.live {
			sessions = append(sessions, session)
		}
	}
	return sessions
}
