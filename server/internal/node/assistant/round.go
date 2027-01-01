package assistant

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RoundResult is what became of a round asked for by one assistant.send, for its answer.
type RoundResult struct {
	mu      sync.Mutex
	context string // W123RoundFresh or W123RoundKept
	why     string
	bytes   int64 // the transcript's size when the round was decided (the manager replaces an outgrown one)
	decided bool  // false while nothing was decided (the send did not run)
}

type roundKey struct{}

// WithSuperviseRound marks ctx as an assistant.send of a round, with what becomes of it.
func WithSuperviseRound(ctx context.Context) (context.Context, *RoundResult) {
	r := &RoundResult{}
	return context.WithValue(ctx, roundKey{}, r), r
}

// SuperviseRoundFrom is the round ctx's send was asked for, nil for any other send.
func SuperviseRoundFrom(ctx context.Context) *RoundResult {
	r, _ := ctx.Value(roundKey{}).(*RoundResult)
	return r
}

func (r *RoundResult) set(context, why string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.context, r.why, r.decided = context, why, true
	r.mu.Unlock()
}

func (r *RoundResult) sized(n int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.bytes = n
	r.mu.Unlock()
}

// Answer puts the round's outcome on the send's answer: context, why when it was kept, the transcript's size. Nothing
// when no round was asked for or the send did not run (the same once_id asked again).
func (r *RoundResult) Answer(out map[string]any) map[string]any {
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.decided {
		return out
	}
	out["context"] = r.context
	if r.why != "" {
		out["why"] = r.why
	}
	if r.bytes > 0 {
		out["transcript_bytes"] = r.bytes
	}
	return out
}

// Keep records the reason a requested round used the existing context.
func (r *RoundResult) Keep(why string) { r.set(W123RoundKept, why) }

// RoundHistory supplies the transcript and launcher version. A round reads history only after checking the running process. The installed
// version is needed only if both the process and the file lack one.
type RoundHistory interface {
	RoundTranscript(string) (RoundAnchor, error)
	InstalledClaude(context.Context) string
}

// plan chooses a supervision anchor, or records why it must keep the current context.
func (r *RoundResult) plan(ctx context.Context, history RoundHistory, id string, p *Process, agent string, guest, subagentBusy bool) (anchor, tools string) {
	kept := func(why string) (string, string) { r.Keep(why); return "", "" }
	if id == "" || agent != "claude" || guest {
		return kept(W123RoundWhyUnsupported)
	}
	version := ""
	if p != nil && p.Alive() {
		working, other, running := p.RoundFit()
		if other {
			return kept(W123RoundWhyUnsupported)
		}
		if working || subagentBusy {
			return kept(W123RoundWhyBusy)
		}
		version = running
	}

	tr, err := history.RoundTranscript(id)
	if err != nil {
		return kept(W123RoundWhyNoAnchor)
	}
	r.sized(tr.Size())
	if version = cmp.Or(version, tr.Version()); version == "" {
		version = history.InstalledClaude(ctx)
	}
	if !termhost.VersionAtLeast(version, W123RoundMinClaude) {
		return kept(W123RoundWhyUnsupported)
	}
	if tr.Anchor() == "" {
		return kept(W123RoundWhyNoAnchor)
	}
	r.set(W123RoundFresh, "")
	return tr.Anchor(), W123RoundToolSet
}

// letGo holds the resident and recovery fences through the identity check and
// removal. Handover must see either a registered process or its saved launch.
func (s Seat) letGo(rs *Recoveries, p *Process, held bool, quiet time.Duration) (agentexec.Settling, bool) {
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	id := p.ID()
	rs.mu.Lock()
	look, current := s.owner.LetGoAndTake(p, held || rs.byID[id] != nil, quiet)
	rs.mu.Unlock()
	if look.Stop && current {
		p.KeepLaunch(s.policy)
		if s.at != nil && s.at.kept.Has(id, p) {
			s.at.leavesLocked(id, p, &s.at.launches)
			s.at.recoveries.DropOf(id, p)
		}
	}
	return look, current
}

// StopSettled is called under the session life queue. The final look removes
// only that generation. Waiting and process shutdown happen outside all locks.
func (s Seat) StopSettled(ctx context.Context, rs *Recoveries, p *Process, quiet time.Duration, active func(*Process) bool) bool {
	deadline := time.Now().Add(quiet)
	for {
		look, current := s.letGo(rs, p, p.Alive() && active(p), quiet)
		if look.Stop && look.Alive {
			p.Stop()
		}
		wait := min(look.Wait, time.Until(deadline))
		if look.Stop || !current || look.Working || wait <= 0 {
			return look.Stop
		}
		select {
		case <-time.After(wait):
		case <-p.Exited():
		case <-ctx.Done():
			return false
		}
	}
}

// AwaitRoundTurn gives the current turn time to finish before a message
// needs all tools. A stop has a separate exit deadline. A background task
// alone never delays the next message.
func (s Seat) AwaitRoundTurn(ctx context.Context, rs *Recoveries, p *Process) {
	const limit = 30 * time.Second
	start := time.Now()
	if !p.AwaitTurn() {
		return
	}
	waited, outcome := false, ""
	defer func() {
		p.AwaitedTurn()
		if waited {
			s.on.AssistantLog("assistant %s: a message that needs every tool waited %s for a supervision round's turn: %s", p.ID(),
				time.Since(start).Round(time.Millisecond), outcome)
		}
	}()
	exitBy := sync.OnceValue(func() time.Time { return time.Now().Add(W123RoundStopExitWait) })
	tick := time.NewTicker(W123RoundPoll)
	defer tick.Stop()
	for {
		current, recovering := rs.Session(s.owner, p.ID())
		if current == p && recovering {
			rs.Cancel(p.ID(), p)
		}
		if outcome = p.AwaitOver(current == p, start.Add(limit), exitBy); outcome != "" {
			return
		}
		waited = true
		select {
		case <-tick.C:
		case <-p.Exited():
		case <-ctx.Done():
			outcome = "ctx"
			return
		}
	}
}

// NoteRoundFork registers the native branch immediately for hook routing.
// The record retains that identity after reconnect. Report a new mapping
// so the caller can invalidate the offline list once.
func (o *Owner) NoteRoundFork(rows *record.Store, forkID, baseID string) bool {
	if forkID == "" || baseID == "" || forkID == baseID || !nodeclient.ValidSessionID(forkID) {
		return false
	}
	o.mu.Lock()
	if o.roundForks == nil {
		o.roundForks = map[string]string{}
	}
	already := o.roundForks[forkID] == baseID
	o.roundForks[forkID] = baseID
	p := o.bySession[baseID]
	o.mu.Unlock()
	if rows != nil {
		cur, hasCur := rows.Get(forkID)
		if !hasCur || cur.RoundForkOf() != baseID {
			st, _ := rows.Get(baseID)
			from := st.ForkSource()
			if p != nil {
				from.Cwd = cmp.Or(from.Cwd, p.StartedWith().Cwd)
				from.Launcher = cmp.Or(from.Launcher, p.StartedWith().Launcher)
			}
			rows.ForkRound(forkID, baseID, from, st.Opening(), time.Now().UTC())
		}
	}
	return !already
}

// RoundParent looks up a live branch first, then an inherited branch.
func (o *Owner) RoundParent(rows *record.Store, id string) string {
	if id == "" {
		return ""
	}
	o.mu.Lock()
	base := o.roundForks[id]
	o.mu.Unlock()
	if base != "" {
		return base
	}
	st, _ := rows.Get(id)
	return st.RoundForkOf()
}

// RetireRound serializes the final look with sends and queue edits. A timer
// for an old process must never clear the tasks of its replacement.
func (s Seat) RetireRound(sessions *sessionassistant.Sessions, rows *record.Store, rs *Recoveries, p *Process, quiet time.Duration, active func(*Process) bool) {
	id := p.ID()
	defer sessions.Life().Take(id)()
	if s.owner.Session(id) != p || !s.StopSettled(context.Background(), rs, p, quiet, active) {
		return
	}
	rows.SetAssistantTasks(recordwire.AssistantLaunch{ID: wireids.SessionID(id)}, nil)
	if p.StartedWith().Round {
		s.on.AssistantLog("assistant %s: the supervision round's process that took a message needing every tool settled: let go, the next message starts with every tool", id)
	} else {
		s.on.AssistantLog("assistant %s: the process with a revised supervision policy settled: let go, the next message starts with the updated policy", id)
	}
}

// StartRound resolves the supervision context and takes the old process only
// if it is still quiet when the anchor is ready. A busy process is joined.
func (s Seat) StartRound(ctx context.Context, r *RoundResult, history RoundHistory, rows *record.Store, rs *Recoveries,
	id string, p *Process, agent string, guest bool, quiet time.Duration, active func(*Process) bool) (anchor, tools string, joins bool) {
	anchor, tools = r.plan(ctx, history, id, p, agent, guest, p != nil && p.Alive() && active(p))
	if anchor != "" && p != nil {
		if s.StopSettled(ctx, rs, p, quiet, active) {
			rows.SetAssistantTasks(recordwire.AssistantLaunch{ID: wireids.SessionID(id)}, nil)
		} else {
			r.Keep(W123RoundWhyBusy)
			anchor, tools = "", ""
		}
	}
	if anchor == "" {
		r.mu.Lock()
		reason := r.why
		joins = reason == W123RoundWhyBusy
		r.mu.Unlock()
		s.on.AssistantLog("assistant %s: supervision round goes in as before (%s)", id, reason)
	}
	return anchor, tools, joins
}
