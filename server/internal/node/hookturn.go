package node

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/readonlyguard"
)

// Turn state from Persona's own hooks (docs/protocol/agent-states.md "Hook turn signals").
//
// A session that runs Persona's hooks tells the node when a turn starts (UserPromptSubmit) and ends (Stop). Counting them
// is a stronger sign than anything the node can read off the terminal or the transcript: a turn is open while prompts
// outnumber the Stops that answered them. A session without hooks (started outside Persona) never gets here and keeps
// the heuristics of claudeStatus. The counters live in memory: after a node restart a session is hookless until its
// next hook event, which is the safe direction (the heuristics decide meanwhile).

// hookTurn is what a session's hooks have told the node since it started.
type hookTurn struct {
	prompts   int       // UserPromptSubmit events
	completed int       // prompts as of the last Stop: the turns that were answered
	stopped   bool      // a Stop was seen
	promptAt  time.Time // the last UserPromptSubmit
	stopAt    time.Time // the last Stop
	pid       int       // the claude process the hooks run under, 0 when unknown
	start     string    // that process' start ("linux:<starttime>", "windows:<creation time>"), "" when the platform cannot tell
	bypass    bool      // that process can be switched to Allow All while it runs (claudeCanBypass), read once per process
	touched   time.Time
	readonly  readonlyguard.Turn
}

// seen: the hooks have said something about a turn, so they decide (SessionStart and Notification alone say nothing).
func (t hookTurn) seen() bool { return t.prompts > 0 || t.stopped }

// open: a prompt came that no Stop has answered.
func (t hookTurn) open() bool { return t.prompts > t.completed }

// hookTurns keeps hookTurn per session. The zero value and a nil pointer are both usable (a node built without it
// has no hook state).
type hookTurns struct {
	mu sync.Mutex
	m  map[string]*hookTurn
}

// maxHookTurns: when this many sessions are tracked, the ones quiet for hookTurnStale are dropped on the next insert.
// A record is a few words, so the cap is only a bound on a node that sees sessions for months.
const maxHookTurns = 512

// hookTurnStale: a session quiet this long is not coming back to a turn the node still waits on.
const hookTurnStale = 7 * 24 * time.Hour

// entry returns the session's record; callers hold h.mu.
func (h *hookTurns) entry(id string, now time.Time) *hookTurn {
	if h.m == nil {
		h.m = map[string]*hookTurn{}
	}
	t := h.m[id]
	if t == nil {
		if len(h.m) >= maxHookTurns {
			for k, v := range h.m {
				if now.Sub(v.touched) > hookTurnStale {
					delete(h.m, k)
				}
			}
		}
		t = &hookTurn{}
		h.m[id] = t
	}
	t.touched = now
	return t
}

// agent records the claude process the hooks run under. A different process than before is a new run of the
// session (a resume): what the old one counted says nothing about it.
func (h *hookTurns) agent(id string, pid int, start string, now time.Time) {
	if h == nil || pid <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.entry(id, now)
	if t.pid != 0 && (t.pid != pid || t.start != start) {
		*t = hookTurn{touched: now}
	}
	if t.pid == 0 {
		t.bypass = start != "" && processAlive(pid, start) && claudeCanBypass(pid)
	}
	t.pid, t.start = pid, start
}

// process is the claude process the session's hooks last ran under (pid, its start mark), 0 when they have not said.
func (h *hookTurns) process(id string) (pid int, start string) {
	if h == nil {
		return 0, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.m[id]; t != nil {
		return t.pid, t.start
	}
	return 0, ""
}

// canBypass: the session's claude was started so that Allow All is in its shift+tab cycle (#1379).
func (h *hookTurns) canBypass(id string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.m[id]
	return t != nil && t.bypass
}

// prompt counts a UserPromptSubmit.
func (h *hookTurns) prompt(id string, now time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.entry(id, now)
	t.prompts++
	t.promptAt = now
	t.readonly = readonlyguard.Turn{}
}

// readonlyChildCopy rejects a repeated child brief in a turn that has already hit the refusal limit.
func (h *hookTurns) readonlyChildCopy(id, prompt, use string, now time.Time) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entry(id, now).readonly.ChildCopy(prompt, use)
}

// readonlyDenied counts distinct calls within each worker, while one alert covers its parent turn.
func (h *hookTurns) readonlyDenied(id, agent, tool, reason, use string, now time.Time) (stop, alert bool) {
	if h == nil {
		return false, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entry(id, now).readonly.Refuse(agent, tool, reason, use)
}

func (h *hookTurns) readonlyProgress(id, agent string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.m[id]; t != nil {
		t.readonly.Progress(agent)
	}
}

// stop counts a Stop: every prompt so far is answered. A Stop first seen after a node restart (nothing counted) still
// says the turn is over.
func (h *hookTurns) stop(id string, now time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.entry(id, now)
	t.completed = t.prompts
	t.stopped = true
	t.stopAt = now
}

// get is a copy of the session's record.
func (h *hookTurns) get(id string) (hookTurn, bool) {
	if h == nil {
		return hookTurn{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.m[id]
	if t == nil {
		return hookTurn{}, false
	}
	return *t, true
}

// forget drops the session's record: the process that reported it is gone.
func (h *hookTurns) forget(id string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	delete(h.m, id)
	h.mu.Unlock()
}

// hookSignals is everything judgeHookTurn weighs for one Claude the host calls done, idle or unknown.
type hookSignals struct {
	turn       hookTurn
	spinner    bool      // the terminal title shows Claude Code's working spinner
	waiting    bool      // the title shows its waiting mark
	hasFile    bool      // there is a transcript
	fileMod    time.Time // its last write
	turnOpen   bool      // its tail has a turn started and not finished
	turnClosed bool      // its tail ends with a turn finished (turn_duration, an interrupt)
	now        time.Time
}

type hookVerdict = nodekit.HookVerdict

const (
	hookSilent  = nodekit.HookSilent
	hookWorking = nodekit.HookWorking
	hookResting = nodekit.HookResting
)

func judgeHookTurn(s hookSignals) hookVerdict {
	return nodekit.JudgeHookTurn(nodekit.HookObservation{
		Open: s.turn.open(), Stopped: s.turn.stopped, Spinner: s.spinner, Waiting: s.waiting, HasFile: s.hasFile,
		TurnOpen: s.turnOpen, TurnClosed: s.turnClosed, PromptAt: s.turn.promptAt,
		StopAt: s.turn.stopAt, FileMod: s.fileMod, Now: s.now,
	}, claudeFresh)
}

var stopSignature = nodekit.StopSignature

// sameProcess says whether pid is still the process that was seen with that start. Where the start is known it is the
// check against a reused pid (a different program with the old number); otherwise only whether the pid is alive.
func sameProcess(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	if start != "" {
		if cur := procStartMark(pid); cur != "" || strings.HasPrefix(start, "linux:") || strings.HasPrefix(start, "windows:") || strings.HasPrefix(start, "darwin:") {
			return cur == start
		}
	}
	return alive(pid)
}

// processAliveFn is sameProcess; guarded by processAliveMu so tests swapping it in cleanup never race with
// background notifySessions goroutines reading it.
var (
	processAliveMu sync.RWMutex
	processAliveFn = sameProcess
)

func processAlive(pid int, start string) bool {
	processAliveMu.RLock()
	fn := processAliveFn
	processAliveMu.RUnlock()
	return fn(pid, start)
}

func swapProcessAlive(fn func(int, string) bool) func() {
	processAliveMu.Lock()
	was := processAliveFn
	processAliveFn = fn
	processAliveMu.Unlock()
	return func() {
		processAliveMu.Lock()
		processAliveFn = was
		processAliveMu.Unlock()
	}
}
