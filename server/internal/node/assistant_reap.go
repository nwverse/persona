package node

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tui"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistantStopEffects is the root side of the assistant owner's stop/close port: record, input journal, starts,
// recoveries and authority. Each method keeps its own lock boundary, exactly where the flow held them before.
type assistantStopEffects struct{ n *Node }

func (e assistantStopEffects) StopAsked(id string, hubAt time.Time) error {
	at, _ := e.n.state.Stopped(id, proto.StopUser)
	at = cmp.Or(at, time.Now().UnixNano())
	if err := tuisubmit.StopInputsAtHub(tui.InputPath(e.n.dir, id), time.Unix(0, at), hubAt); err != nil {
		return err
	}
	// An explicit Stop wins over any queued same-model or fallback continuation: cancelled before the session lock, a
	// recovery send that has not started gives up at once instead of holding Stop behind it (#3495).
	e.n.processes.CancelExternalStarts(id)
	e.n.seat().CancelRecovery(id)
	return nil
}

func (e assistantStopEffects) RecoveryCancelled(id string) { e.n.seat().CancelRecovery(id) }

func (e assistantStopEffects) InputsClosed(id string) error {
	if err := tui.StopInputs(e.n.dir, id); err != nil {
		return err
	}
	e.n.forgetCacheWarm(id)
	e.n.seat().CancelRecovery(id)
	return nil
}

// at is the node that has conversation id's process now: a Stop that waited for the write lock while its connection ended
// finds the process on the next one, or between the two, and stops it there. Both steps look for it the same way
// (Seat.Holder), so what one does not find to interrupt the other does not end.
func (e assistantStopEffects) at(id string) *Node {
	if p := e.n.seat().Holder(id); p != nil {
		return ownerOf(p, e.n)
	}
	return e.n
}

func (e assistantStopEffects) Stopping(id string) *nodeassistant.Process {
	n := e.at(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.seat().Holder(id)
	if p != nil && p.Codex() != nil {
		p.StopsTasks()
	}
	return p
}

func (e assistantStopEffects) LetGo(id string) *nodeassistant.Process {
	for {
		if p, here := e.at(id).seat().TakeForClose(id); here {
			return p
		}
	}
}

func (e assistantStopEffects) TurnStopped(p *nodeassistant.Process, failed bool) {
	e.n.commitAssistantTasks(p, nodeassistant.TurnInterrupted(failed))
	if failed {
		ownerOf(p, e.n).seat().Forget(p, false)
	}
}

func (e assistantStopEffects) TasksForgotten(id string) { e.n.clearTasks(id) }

// interruptAssistantTarget runs the owner's interrupt for an internal caller (urgent delivery, stop-loss). With no refs
// it interrupts the current process; stop-loss passes the generations its sweep grouped.
func (n *Node) interruptAssistantTarget(id string, refs ...nodeassistant.Ref) error {
	target, err := n.processes.Bind(id, n.assistantInput(time.Time{}))
	if err != nil {
		return err
	}
	_, err = target.InterruptRefs(context.Background(), target.Binding(), agentexec.InterruptRequest{}, refs)
	return err
}

// stopAssistant cancels recovery before replacing a process. Explicit user stops additionally hold the session send
// lock (session.interrupt and session.close); internal callers may already hold settings locks and must not take it.
func (n *Node) stopAssistant(id string) {
	n.forgetCacheWarm(id)
	n.seat().CancelRecovery(id)
	n.stopAssistantProcess(id)
}

func (n *Node) stopAssistantProcess(id string) {
	if p := n.seat().Take(id); p != nil {
		p.Stop()
	}
}

func (n *Node) stopAssistantProcessAndForgetTasks(id string) {
	if p := (assistantStopEffects{n}).LetGo(id); p != nil {
		p.ForgetTaskInventory()
		p.Stop()
	}
	n.clearTasks(id)
}

// reaperStopWait bounds how long Serve waits for reapAssistants to stop the conversations as the connection ends:
// StopAndWait's own bounds, and a margin.
func reaperStopWait() time.Duration { return keeperStopGrace + keeperKillWait + time.Second }

// restartRecords notes in a conversation's record that its node process ended while it was at work, for the next one.
type restartRecords struct{}

func (restartRecords) Interrupted(p *nodeassistant.Process, id string) {
	n := ownerOf(p, nil)
	if n == nil {
		return
	}
	st, ok := n.state.Get(id)
	if !ok || st.StopCause() != proto.StopUnknown {
		return
	}
	at := max(time.Now().UnixNano(), st.StopCauseAt()+1)
	if err := nodeassistant.QueueRestart(n.dir, id, st.StartedAt(), st.StopCauseAt(), at); err != nil {
		n.logf("queue restart: %v", err)
	}
	n.state.StopForRestart(id, st.StartedAt(), st.StopCauseAt(), at)
}

// compactIdle sends /compact to an idle process before releasing it and reports it as session maintenance.
func (n *Node) compactIdle(p *nodeassistant.Process) {
	id := p.ID()
	if n.reload.Preparing() {
		return
	}
	// Not while a send, a restore or the user's compaction has this conversation (assistantLife), and only on the same
	// process, still idle: the next sweep tries again.
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	subagent := n.subagentUnder(p)
	n.mu.Lock()
	same := n.processes.Session(id) == p && !n.recoversOrHooks(id)
	n.mu.Unlock()
	idle := p.AtRest() && !subagent
	state, _ := n.state.Get(id)
	if !same || !idle || state.SegmentRetired() {
		return
	}
	if p.CacheWarmTripped() {
		n.recycleTrippedCacheWarm(p)
		return
	}
	checkpoints := nodeassistant.NewCheckpoints(n.state, n.dir, n.logger)
	command := checkpoints.IdleSummary(context.Background(), id, state, n, n.checkpointPath)
	if command == "" {
		n.reapIdleHeld(id, p, true)
		return
	}
	n.forgetCacheWarm(id)
	if n.reload.Preparing() {
		return
	}
	n.mu.Lock()
	if n.processes.Session(id) != p || n.recoversOrHooks(id) {
		n.mu.Unlock()
		return
	}
	startedAt := time.Now().UTC()
	tokens, begun := p.BeginIdleCompaction(startedAt)
	n.mu.Unlock()
	if !begun {
		return
	}
	if err := n.compactions().SendIdle(p, state, startedAt, command, tokens); err != nil {
		n.stopAssistant(id)
	}
}

// recoversOrHooks: a recovery of id's turn or a hook of its CLI is under way.
func (n *Node) recoversOrHooks(id string) bool {
	return n.processes.Recoveries().Of(id) != nil || n.flow.InFlight(id)
}

// subagentUnder: a subagent works under p.
func (n *Node) subagentUnder(p *nodeassistant.Process) bool {
	return p.HostsSubagents() && n.hasRunningSubagent(p.ID())
}

// reapAssistants ends processes idle for a while; their conversations resume on the next message. When ctx ends (the
// connection did) a resident node hands its conversations over; any other node stops them and returns once they have
// exited (stopAtConnectionEnd).
func (n *Node) reapAssistants(ctx context.Context) {
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if left := n.seat().ReapConnection(n.execution(), restartRecords{}, keeperStopGrace, keeperKillWait); left > 0 {
				n.logger.Printf("assistant: %d conversations still running after SIGKILL as the connection ended", left)
			}
			return
		case now := <-prune.C:
			compaction.Prune(ctx, n.dir, now)
			continue
		case <-t.C:
		}
		n.sweepAssistants()
		n.sweepAgyIdleCompactions(ctx, n.agyNow())
		n.sweepCacheWarm(ctx, time.Now())
	}
}

// sweepAssistants is one look of reapAssistants: it compacts the idle processes worth compacting before they go
// (Process.LookIdle) and lets the other idle ones go.
func (n *Node) sweepAssistants() {
	ids := slices.Collect(maps.Keys(n.processes.Active()))
	subagents := nodeassistant.RunningSubagentSet(ids, n.hasRunningSubagent)
	now := time.Now()
	stale := n.processes.TakeStaleSpare(now)
	timedOut, compact, idle := n.processes.PlanIdle(now, n.state, subagents, n.reload.Preparing(), n.agyIdleCompactionPolicy().AssistantMainLeadsOnly, n.flow.InFlight)
	for _, id := range timedOut {
		n.compactions().EndCompaction(id, i18n.T("", "node-assistant-compact.timeout"))
	}
	n.processes.SweepCompactions(n.compactions(), n.state.CompactingIDs())
	for _, p := range compact {
		n.compactIdle(p)
	}
	for id, p := range idle {
		n.reapIdle(id, p)
	}
	if stale != nil {
		n.logger.Printf("assistant: worker exit reason=spare_expired idle_ms=%d", stale.IdleFor(now).Milliseconds())
		stale.Stop()
	}
}

// reapIdle lets one idle process go if no operation holds assistantLife, p is still registered for id, and p has not
// become active again since sweepAssistants looked at it.
func (n *Node) reapIdle(id string, p *nodeassistant.Process) {
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	n.reapIdleHeld(id, p, false)
}

// reapIdleHeld is reapIdle for a caller that holds assistantLife. skipped: p was up for a compaction it does not need.
func (n *Node) reapIdleHeld(id string, p *nodeassistant.Process, skipped bool) {
	now := time.Now()
	subagent := n.subagentUnder(p)
	release := n.seat().ReleaseIdle(id, p, now, subagent, n.flow.InFlight(id), skipped)
	if !release.LetGo() {
		return
	}
	detail := ""
	if skipped {
		detail = "compacted_before_release"
	}
	// The exit reason and idle span are attribution only (#41268 PR 1); the stop decision above is unchanged.
	idle := release.Idle().Milliseconds()
	runtimeextras.RecordWorkerExit(id, runtimeextras.WorkerExitIdle, now, idle, detail)
	n.logger.Printf("assistant %s: worker exit reason=%s idle_ms=%d detail=%s", id[:8], runtimeextras.WorkerExitIdle, idle, detail)
	p.Stop()         // idle release preserves the independent cache snapshot
	n.clearTasks(id) // let go on purpose: nothing to tell it after a restart
}
