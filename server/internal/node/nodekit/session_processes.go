package nodekit

import (
	"cmp"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionProcesses are the processes the runtimes' sessions run in, by session. A runtime's list is recorded here before
// anything else sees it, whether or not a hub is connected, so whoever finds a session listed finds its process too.
type SessionProcesses struct {
	at    map[string]sessionProcess
	heard map[string]bool // the processes whose lists were, as visitorProcess of several sessions
	turn  int             // of the last list
	own   map[int]ownProcess
	stray map[string]strayStart // by the session that was asked for
	now   func() time.Time
}

// ownProcess is one that a runtime runs a single session in: it is that session's until it exits, whatever its runtime
// lists by then.
type ownProcess struct {
	session string
	kept    string // as visitorProcess
	runtime int
}

// unlistedFor is how long a session that no runtime lists now still counts as running: one whose start has yet to be
// listed, or one below another program (RunsIn) whose runtime has left. It is longer than a start may take.
const unlistedFor = 10 * time.Minute

func (s *SessionProcesses) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

type sessionProcess struct {
	kept    string // as visitorProcess
	pid     int
	parents []int
	live    bool      // it runs, not only listed as one that could
	turn    int       // the list it was last in
	starts  bool      // it was asked for, and is not listed yet
	until   time.Time // it counts as running no longer than that (zero: while its process runs)
}

// RuntimeProcess is a connected runtime's process: line is its id, then its parents'. in is where a runtime of the same id
// ran that it takes the place of, kept as visitorProcess, when that is one of its parents ("" none): the sessions it lists
// are not its own, but those of the process that started it. A runtime whose sessions run below another program (Paseo's
// daemon) tells that one (RunsIn): agents is the last it told, and untold that it does not know it now.
type RuntimeProcess struct {
	line   []int
	in     string
	agents int
	untold bool
}

func NewRuntimeProcess(line []int) RuntimeProcess { return RuntimeProcess{line: line} }

// RunsIn is p of runtime, whose sessions run below process agents (0: not told) when they do not run below p itself. Only a
// runtime that this node started is believed.
func (p RuntimeProcess) RunsIn(runtime string, agents int) RuntimeProcess {
	if !proto.RuntimeHostsAgentsElsewhere(runtime) {
		return p
	}
	p.untold = agents <= 1 || len(p.line) < 2 || p.line[1] != os.Getpid() || procinfo.StartMark(agents) == ""
	if !p.untold {
		p.agents = agents
	}
	return p
}

// at is the process p's sessions run in, 0 when that is not known.
func (p RuntimeProcess) at() int {
	if len(p.line) == 0 || p.untold {
		return 0
	}
	return cmp.Or(p.agents, p.line[0])
}

// place is at, or the last that was known.
func (p RuntimeProcess) place() int { return cmp.Or(p.at(), p.agents) }

// elsewhere ends what is kept of a process that is not its runtime's own.
const elsewhere = " elsewhere"

// kept is p's place as visitorProcess says it, and whether it is not the runtime's own.
func (p RuntimeProcess) kept(alone bool) string {
	kept := visitorProcess(p.place(), alone)
	if kept != "" && p.agents > 0 {
		kept += elsewhere
	}
	return kept
}

// InPlaceOf is p once its runtime takes the place of was's, which ran agent as runtime.
func (p RuntimeProcess) InPlaceOf(was RuntimeProcess, agent, runtime string) RuntimeProcess {
	if at := was.at(); at > 0 && len(p.line) > 1 && slices.Contains(p.line[1:], at) {
		p.in = was.in
		if pid, _ := VisitorProcessRunning(p.in); pid == 0 {
			p.in = visitorProcess(at, OwnPi(agent, runtime))
		}
	}
	return p
}

// Own records the processes that runtime (its process) says it runs one session each in, by process; line is a process and
// its parents'. One that is not below runtime is not believed, nor another session for one that is recorded and runs.
func (s *SessionProcesses) Own(runtime int, sessions map[int]string, line func(pid int) []int) {
	for pid, own := range s.own {
		if in, _ := VisitorProcessRunning(own.kept); in == 0 {
			delete(s.own, pid)
		}
	}
	for pid, session := range sessions {
		kept := visitorProcess(pid, true)
		if _, known := s.own[pid]; known || kept == "" || runtime <= 0 || !slices.Contains(line(pid), runtime) || pid == runtime {
			continue
		}
		if s.own == nil {
			s.own = map[int]ownProcess{}
		}
		s.own[pid] = ownProcess{session, kept, runtime}
	}
}

// OwnerOf is the session that process pid alone runs (Own), and its runtime's process ("" none).
func (s *SessionProcesses) OwnerOf(pid int) (session string, runtime int) {
	own := s.own[pid]
	if in, _ := VisitorProcessRunning(own.kept); in == 0 {
		return "", 0
	}
	return own.session, own.runtime
}

// Start records that session is asked of p's runtime now, until it is listed, or NotStarted says that it did not start. It
// is false when the process it would run in is not known.
func (s *SessionProcesses) Start(p RuntimeProcess, session string) bool {
	at := sessionProcess{kept: p.kept(false), pid: p.at(), live: true, starts: true, until: s.clock().Add(unlistedFor)}
	if in, _ := VisitorProcessRunning(p.in); in > 0 {
		at.kept, at.pid = p.in, in
	}
	if p.at() == 0 || at.kept == "" {
		return false
	}
	at.parents = p.line[1:]
	if s.at == nil {
		s.at, s.heard = map[string]sessionProcess{}, map[string]bool{}
	}
	if was, known := s.at[session]; !known || was.starts || !s.runs(was) {
		s.at[session] = at
	} else { // open already, or opened by this
		was.live = true
		s.at[session] = was
	}
	return true
}

// NotStarted takes back Start.
func (s *SessionProcesses) NotStarted(session string) {
	if s.at[session].starts {
		delete(s.at, session)
	}
}

// Left says that p's runtime left, or that its sessions run below another process now: those below another program than p
// itself count for a while yet, until a runtime lists them again, since nothing would tell that one of them has ended.
func (s *SessionProcesses) Left(p RuntimeProcess) {
	for id, was := range s.at {
		if p.agents > 0 && was.pid == p.agents && was.until.IsZero() {
			was.until = s.clock().Add(unlistedFor)
			s.at[id] = was
		}
	}
}

// runs says whether at's process runs, and may have its session yet.
func (s *SessionProcesses) runs(at sessionProcess) bool {
	pid, _ := VisitorProcessRunning(at.kept)
	return pid > 0 && (at.until.IsZero() || s.clock().Before(at.until))
}

// List records what the runtimes of p's process list now, all that lists adds; it copies none of it. own: it is one that
// runs a session at a time. A session that was listed by one of p's parents stays there, as a command of the session's own
// started p; else it runs in p now, unless p lists it as one that does not run and another process has it.
func (s *SessionProcesses) List(p RuntimeProcess, own bool, lists func(add func(rows []proto.Session))) {
	pid, only, several := p.place(), "", false
	if pid <= 0 { // the system, or the runtime, does not tell: what is known stays
		return
	}
	if s.at == nil {
		s.at, s.heard = map[string]sessionProcess{}, map[string]bool{}
	}
	s.turn++
	here := sessionProcess{kept: p.kept(own), pid: pid, parents: p.line[1:]}
	first := here
	if in, _ := VisitorProcessRunning(p.in); in > 0 {
		first = sessionProcess{kept: p.in, pid: in, parents: p.line[slices.Index(p.line, in)+1:]}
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
				known = s.runs(was)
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
			was.live, was.turn, was.starts, was.until = live, s.turn, false, time.Time{}
			s.at[id] = was
		}
	})
	shared := visitorProcess(pid, false)
	if !s.heard[shared] { // a runtime's process that is new here: what has ended since the last one goes
		s.sweep()
		s.heard[shared] = true
	}
	maps.DeleteFunc(s.stray, func(_ string, stray strayStart) bool { // listed from now on as the visitor's it is
		return stray.theirs && s.at[stray.answer].turn == s.turn
	})
	for id, was := range s.at {
		if was.pid != pid {
			continue
		} else if was.turn != s.turn {
			if !was.starts || !s.runs(was) {
				delete(s.at, id)
			}
		} else if several && was.kept == here.kept {
			was.kept = p.kept(false)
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
	maps.DeleteFunc(s.stray, func(_ string, stray strayStart) bool { return ended(stray.kept) })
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
	now.live = now.live && (now.until.IsZero() || s.clock().Before(now.until))
	if pid, _ := VisitorProcessRunning(kept); pid > 0 && pid != now.pid && (!now.live || slices.Contains(now.parents, pid)) && !s.heard[visitorProcess(pid, false)] {
		now = sessionProcess{kept: kept, pid: pid, live: true}
		if strings.HasSuffix(kept, elsewhere) {
			now.until = s.clock().Add(unlistedFor)
		}
		if s.at == nil {
			s.at, s.heard = map[string]sessionProcess{}, map[string]bool{}
		}
		s.at[session] = now
	}
	if stray := s.stray[session].kept; !now.live && stray != "" {
		if pid, _ := VisitorProcessRunning(stray); pid > 0 {
			return stray
		}
	}
	if !now.live {
		return ""
	}
	return now.kept
}
