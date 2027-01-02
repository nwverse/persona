package assistant

import (
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// IdleTimeout is how long an idle process is kept, unless the main
// conversation's release policy says otherwise (ReleaseWindow).
const IdleTimeout = 20 * time.Minute

// TaskMaxIdle bounds how long a process with background tasks or monitors is
// kept past its last turn.
const TaskMaxIdle = 12 * time.Hour

// CompactTimeout bounds how long a manual, idle or runtime compaction is allowed to run.
const CompactTimeout = 10 * time.Minute

// Give the interactive writer time to report its timeout and release inputs
// before the node steps in for a bridge that stopped responding.
func compactDeadline(p *Process) time.Duration {
	if p.start.TUI {
		return tuisubmit.CompactWait + time.Minute
	}
	return CompactTimeout
}

// InputKeep is how long a message whose lifecycle never comes is remembered.
const InputKeep = time.Minute

// IdleCompactDefault is 75% of the standard context window, used when a process has not yet
// reported a window-specific idle compaction threshold.
const IdleCompactDefault = modelswitch.StandardWindow / 4 * 3

// ReleaseOf reads a policy's release fields via the node-free assistant core;
// one out of range stays zero.
func ReleaseOf(c assistantwire.IdleCompaction) ReleaseWindow {
	after, compactAt := assistant.ReleaseWindow(c)
	return NewReleaseWindow(after, compactAt)
}

// reapable reports whether p is idle long enough to end, or no longer
// running; p.mu is held by the caller. Background tasks and monitors are
// children of the process (killed with it) and wake it when they report, so a
// process waiting on them stays (2026-10-30: a 23-minute background command
// was killed at minute 20 and the conversation never heard back).
func reapable(p *Process, now time.Time, subagentActive bool) bool {
	if !p.Attributable() {
		return true // exited but still in the table (its exit found another owner): nothing there to keep, busy or not
	}
	if p.compacting {
		return now.Sub(p.lastActive) > compactDeadline(p)
	}
	if p.busy || p.manual || len(p.controls) > 0 || writtenActive(p, now) {
		return false
	}
	if p.cx != nil && p.cx.engaged() {
		return false
	}
	if len(p.tasks) > 0 || subagentActive {
		return now.Sub(p.lastActive) > TaskMaxIdle
	}
	idle := IdleTimeout
	if p.release.After() > 0 {
		idle = p.release.After()
	}
	return now.Sub(p.lastActive) > idle
}

func writtenActive(p *Process, now time.Time) bool {
	for _, w := range p.written {
		if w.Queued || p.lifecycle && now.Sub(w.At) <= InputKeep {
			return true
		}
	}
	return false
}

// idleCompactable reports whether an about-to-be-let-go process has a context
// worth compacting first; p.mu is held. Threshold/role rules live in
// compactbeforeinput and are unit-tested there; the release token threshold
// replaces the window default.
func idleCompactable(p *Process) bool {
	threshold := compactbeforeinput.IdleThreshold(p.compactIdleAt, p.release.CompactAt(), IdleCompactDefault)
	return compactbeforeinput.IdleCompactEligible(p.start.Agent, p.start.Round, p.compacting, p.compacted, p.context, threshold)
}

// HostsSubagents: p's CLI runs its subagents in its own process, so they end with it.
func (p *Process) HostsSubagents() bool { return p.start.Agent == "claude" }

// IdleLook is what a sweep of the idle processes finds one to be.
type IdleLook struct {
	expired             int
	letGo, compactFirst bool
}

// Expired is how many compactions of it ran out of time.
func (l IdleLook) Expired() int { return l.expired }

// LetGo: it was idle long enough to end.
func (l IdleLook) LetGo() bool { return l.letGo }

// CompactFirst: before it ends, its context is worth compacting while the cache is still warm.
func (l IdleLook) CompactFirst() bool { return l.compactFirst }

// LookIdle is a sweep's look at p, which ends the compactions that ran out of time. release is its conversation's policy
// (zero for none); held: a recovery or a hook of the conversation is under way; mayCompact: nothing speaks against
// compacting it before it goes. Node.mu is held.
func (p *Process) LookIdle(now time.Time, release ReleaseWindow, subagentRunning, held, mayCompact bool) (l IdleLook) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.release = release
	if p.manual && now.Sub(p.lastActive) > compactDeadline(p) {
		p.manual, p.compacting = false, false
		l.expired++
	}
	attributable := p.Attributable()
	subagentRunning = subagentRunning && p.HostsSubagents()
	if !reapable(p, now, subagentRunning) || attributable && held {
		return l
	}
	if p.releaseCompaction {
		p.releaseCompaction = false
		l.expired++
	}
	l.letGo = true
	l.compactFirst = mayCompact && attributable && len(p.tasks) == 0 && !subagentRunning && idleCompactable(p)
	return l
}

// IdleRelease is p's last look before it is let go.
type IdleRelease struct {
	letGo bool
	idle  time.Duration
}

// LetGo: p may end.
func (r IdleRelease) LetGo() bool { return r.letGo }

// Idle is how long p did nothing.
func (r IdleRelease) Idle() time.Duration { return r.idle }

// ReleaseIdle retires the process only while this connection still owns
// the observed idle generation. A turn or replacement wins up to the recheck.
func (s Seat) ReleaseIdle(id string, p *Process, now time.Time, subagentRunning, held, skipped bool) IdleRelease {
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	o := s.owner
	rs := o.Recoveries()
	rs.mu.Lock()
	o.mu.Lock()
	if on := p.Connection(); o.bySession[id] != p || on != nil && on != s.on {
		o.mu.Unlock()
		rs.mu.Unlock()
		return IdleRelease{}
	}
	p.mu.Lock()
	attributable := p.Attributable()
	r := IdleRelease{idle: p.idleForLocked(now)}
	r.letGo = reapable(p, now, subagentRunning) && (!attributable || !held && rs.byID[id] == nil)
	if r.letGo {
		// Retiring a dead process must not cancel a later process's retry.
		if !attributable {
			rs.dropLocked(id)
		}
		if skipped {
			p.compacted = true
		}
		s.retireLocked(p, retirement{})
	}
	p.mu.Unlock()
	o.mu.Unlock()
	rs.mu.Unlock()
	if r.letGo {
		s.forgetLocked(id, p, false)
	}
	return r
}

// IdleFor is how long p did nothing, 0 if it never did anything.
func (p *Process) IdleFor(now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.idleForLocked(now)
}

func (p *Process) idleForLocked(now time.Time) time.Duration {
	if p.lastActive.IsZero() {
		return 0
	}
	return now.Sub(p.lastActive)
}

// AtRest: p runs nothing and answers nothing.
func (p *Process) AtRest() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.workingLocked() && len(p.controls) == 0
}

// RecyclesNow: p can end for a new process to take its place without cutting anything it does. failure is the error of a
// turn that ended, which only p knows of.
func (p *Process) RecyclesNow(subagentRunning bool) (now bool, failure, kind string) {
	p.mu.Lock()
	working := p.workingLocked() || subagentRunning
	busy, failure, kind := p.busy, p.turnError, p.turnErrorKind
	p.mu.Unlock()
	if busy {
		failure, kind = "", ""
	}
	return !p.Alive() || !working, failure, kind
}

// ReleaseWindows keeps release policy specific to managed conversations.
func ReleaseWindows(rows *record.Store, ids []string) map[string]ReleaseWindow {
	out := map[string]ReleaseWindow{}
	for _, id := range ids {
		st, ok := rows.Get(id)
		if !ok || (!st.IsMain() && !st.IsLeader()) || st.IdleCompaction() == nil {
			continue
		}
		if r := ReleaseOf(st.IdleCompaction().Policy); r != (ReleaseWindow{}) {
			out[id] = r
		}
	}
	return out
}

// PlanIdle chooses a first action per conversation. Reaping or compaction
// takes the session life lock and rechecks that the same process is idle.
func (o *Owner) PlanIdle(now time.Time, rows *record.Store, subagents map[string]bool, reloading, mainLeadsOnly bool, inFlight func(string) bool) (timedOut []string, compact []*Process, idle map[string]*Process) {
	active := o.Active()
	release := ReleaseWindows(rows, slices.Collect(maps.Keys(active)))
	idle = map[string]*Process{}
	for id, p := range active {
		st, known := rows.Get(id)
		skip := known && compactbeforeinput.ReleaseCompactionSuppressed(mainLeadsOnly, st.IsMain(), st.IsLeader(), st.TaskID() != "")
		look := p.LookIdle(now, release[id], subagents[id], o.Recoveries().Of(id) != nil || inFlight(id), !reloading && !skip)
		for range look.Expired() {
			timedOut = append(timedOut, id)
		}
		switch {
		case look.CompactFirst():
			compact = append(compact, p)
		case look.LetGo():
			idle[id] = p
		}
	}
	return
}
