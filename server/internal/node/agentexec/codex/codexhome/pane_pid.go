package codexhome

import (
	"cmp"
	"iter"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// ResolvePanePID resolves a Codex pane's foreground PID, OS start mark, and
// real process start time when available.
func ResolvePanePID(
	a host.Agent,
	procMark func(int) string,
	fallback func(string) (int, string),
) (int, string, time.Time) {
	pid, mark := 0, ""
	if a.ForegroundPID > 0 {
		pid, mark = a.ForegroundPID, procMark(a.ForegroundPID)
	} else if fallback != nil {
		pid, mark = fallback(a.PaneID)
	}
	var started time.Time
	if pid > 0 {
		if st, ok := procinfo.StartTime(pid); ok {
			started = st
		} else if st, ok := procinfo.WindowsStartMarkTime(mark); ok {
			started = st
		}
	}
	return pid, mark, started
}

// PrevCodexAgentsByPane maps each pane ID to its previously committed non-wait
// Codex session ID.
func PrevCodexAgentsByPane(agents iter.Seq2[string, host.Agent], isWaitID func(string) bool) map[string]string {
	out := map[string]string{}
	for id, prev := range agents {
		if IsCodexAgent(prev.Agent) && prev.PaneID != "" && !isWaitID(id) {
			out[prev.PaneID] = id
		}
	}
	return out
}

// IsolateRestartedAgent strips prior-generation pane title, stale reported
// session ID matching replacedID, and prior hook ID when a pane restarted.
func IsolateRestartedAgent(a host.Agent, reported, replacedID, priorHook string, restarted bool) (host.Agent, string, string) {
	if !restarted {
		return a, reported, ""
	}
	a.Title = ""
	if replacedID != "" && reported == replacedID {
		a.AgentSession = nil
		reported = ""
	}
	return a, reported, priorHook
}

// PostStartupCwdCounts counts non-starting, post-startup unnamed Codex panes
// per working directory so rollout guessing refuses ambiguous directories.
func PostStartupCwdCounts(unnamed []host.Agent, starting func(string) bool, appearedAt func(string) time.Time) map[string]int {
	counts := map[string]int{}
	for _, a := range unnamed {
		if !starting(a.PaneID) && !appearedAt(a.PaneID).IsZero() {
			if c := cmp.Or(a.ForegroundCwd, a.Cwd); c != "" {
				counts[c]++
			}
		}
	}
	return counts
}

// PruneStaleHooks deletes hook entries for panes that left or restarted only
// when the stored hook value still equals the pre-scan snapshot hookBefore.
func PruneStaleHooks(hooks, hookBefore map[string]string, left []string, restarted map[string]string) {
	for _, p := range left {
		if cur, exists := hooks[p]; exists && cur == hookBefore[p] {
			delete(hooks, p)
		}
	}
	for p := range restarted {
		if cur, exists := hooks[p]; exists && cur == hookBefore[p] {
			delete(hooks, p)
		}
	}
}
