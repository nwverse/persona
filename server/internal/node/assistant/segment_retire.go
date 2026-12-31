package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// SegmentReader is the record store's one-lock segment projection.
type SegmentReader interface {
	SegmentState(id string) record.SegmentState
}

// SegmentRecords is the record store's segment state and commit operations. The assistant package owns the gate
// sequence; the store owns comparison, coverage and persistence.
type SegmentRecords interface {
	SegmentReader
	SealSegment(id string, superseded int64)
	RetireSegment(id string, epoch int64, whileIdle func(commit func()) bool) (busy, stale bool)
	RestoreSegment(id string, epoch int64) (stale bool)
}

// W122SegmentRuntimeState is what the runtime that runs a conversation says of it at one moment. The zero one: no runtime
// does.
type W122SegmentRuntimeState struct {
	present bool
	row     proto.Session
	turn    bool
	works   bool
	settled func() (status string, ok bool)
}

// NewW122SegmentRuntimeState is conversation row's: turn and works are what its CLI knows beyond the row of a turn and of
// background work. settled says that nothing goes on there and the status to tell; it may read files, so it is asked only
// when nothing else refuses, and never kept.
func NewW122SegmentRuntimeState(row proto.Session, turn, works bool, settled func() (status string, ok bool)) W122SegmentRuntimeState {
	return W122SegmentRuntimeState{present: true, row: row, turn: turn, works: works, settled: settled}
}

// SegmentActivity supplies observations from the runtime, interaction registry and task inventory.
// SegmentRetired releases the previous segment's outstanding work after a successful commit.
type SegmentActivity interface {
	SegmentPending(id string) (interaction, compacting bool)
	SegmentRuntime(id string) W122SegmentRuntimeState
	RefreshSegmentTasks(context.Context, *Process)
	SegmentRetired(context.Context, string)
}

// Segments coordinates the execution queues shared across connections and the process table of this connection.
type Segments struct {
	sessions   *sessionassistant.Sessions
	owner      *Owner
	recoveries *Recoveries
	activity   SegmentActivity
}

func NewSegments(s *sessionassistant.Sessions, o *Owner, r *Recoveries, a SegmentActivity) Segments {
	return Segments{sessions: s, owner: o, recoveries: r, activity: a}
}

// withIdleProcess runs inside the record store's persistence fence. A replacement
// cannot take the session between the identity check and the in-memory edit.
// The store dispatches the save only after the process and owner locks are released.
func (o *Owner) withIdleProcess(id string, p *Process, commit func()) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bySession[id] != p {
		return false
	}
	if p != nil {
		release, idle := p.HoldIdle()
		defer release()
		if !idle {
			return false
		}
	}
	commit()
	return true
}

func (d Segments) inputIdle(id string) bool {
	return d.sessions.Execution().Input().Idle(id, 0)
}

// w122SegmentBusy builds the conversation-busy refusal with the given i18n key.
func w122SegmentBusy(ctx context.Context, key string) error {
	return queueRefusal(W122InterruptCodeBusy, i18n.T(i18n.From(ctx), key), nil)
}

// Retire seals or retires a conversation segment after the busy gates pass.
func (d Segments) Retire(ctx context.Context, rows SegmentRecords, id string, epoch, superseded int64) (any, error) {
	if superseded > 0 {
		// The seal after an activation: only the fence moves, so it never waits on the session's locks.
		rows.SealSegment(id, superseded)
		return map[string]bool{"ok": true}, nil
	}
	if err := W122SegmentEpochRefusal(ctx, rows, id, epoch, false); err != nil {
		return nil, err
	}
	segUnlock, ok := d.sessions.Segments().Retire(id)
	if !ok {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer segUnlock()
	unlock, ok := d.sessions.Execution().Writes().TryTake(id)
	if !ok {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer unlock()
	life, ok := d.sessions.Life().TryTake(id)
	if !ok {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer life()
	if pending, compacting := d.activity.SegmentPending(id); pending || compacting || !d.inputIdle(id) {
		return nil, w122SegmentBusy(ctx, "assistant-conversation_segments.busy")
	}
	process := d.owner.Session(id)
	if process != nil {
		d.activity.RefreshSegmentTasks(ctx, process)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if runtime := d.activity.SegmentRuntime(id); runtime.present {
		row := runtime.row
		if row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || row.Starting ||
			proto.HasQueuedInput(row) || len(row.Background) > 0 || W122InterruptRowSubagentRunning(row) ||
			runtime.turn || runtime.works {
			return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
		}
	}
	// A card or input can arrive while the runtime is answering the background inventory probe.
	if pending, _ := d.activity.SegmentPending(id); pending || !d.inputIdle(id) {
		return nil, w122SegmentBusy(ctx, "assistant-conversation_segments.busy")
	}
	busy, stale := rows.RetireSegment(id, epoch, func(commit func()) bool {
		return d.owner.withIdleProcess(id, process, commit)
	})
	if busy {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	if stale {
		return nil, segmentStaleError(ctx, true)
	}
	d.activity.SegmentRetired(ctx, id) // it takes none any more: the owner is told of those that still waited
	return map[string]bool{"ok": true}, nil
}

// Restore lifts retirement after the fence and lock gates pass.
func (d Segments) Restore(ctx context.Context, rows SegmentRecords, id string, epoch int64) (any, error) {
	if err := W122SegmentEpochRefusal(ctx, rows, id, epoch, true); err != nil {
		return nil, err
	}
	segUnlock, ok := d.sessions.Segments().Restore(id)
	if !ok {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer segUnlock()
	st := rows.SegmentState(id)
	if !st.Found() {
		return map[string]bool{"ok": true}, nil
	}
	if err := segmentStaleError(ctx, st.Stale(epoch, true)); err != nil {
		return nil, err
	}
	if !st.Retired() {
		return map[string]bool{"ok": true}, nil
	}
	// Guard lifting SegmentRetired with typing and assistantLife so restoration
	// cannot interleave with a close, compaction, or interrupt on the retired session.
	unlock, ok := d.sessions.Execution().Writes().TryTake(id)
	if !ok {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer unlock()
	life, ok := d.sessions.Life().TryTake(id)
	if !ok {
		return nil, w122SegmentBusy(ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer life()
	if stale := rows.RestoreSegment(id, epoch); stale {
		return nil, segmentStaleError(ctx, true)
	}
	return map[string]bool{"ok": true}, nil
}

// SegmentBackend describes the launcher found by the node's discovery and runtime registries.
type SegmentBackend struct {
	agent, launcher, runtime            string
	local, connected, policy, workspace bool
}

func LocalSegment(agent, launcher string, supported bool) SegmentBackend {
	return SegmentBackend{agent: agent, launcher: launcher, local: supported}
}
func RuntimeSegment(agent, launcher, runtime string, policy, workspace bool) SegmentBackend {
	return SegmentBackend{agent: agent, launcher: launcher, runtime: runtime, connected: true, policy: policy, workspace: workspace}
}

// Check rejects unknown engines before asking a runtime to load a session.
func (b SegmentBackend) Check(ctx context.Context, resume string, canResume func(string) bool) (map[string]any, error) {
	source := ""
	registered, policy := b.local, b.local
	if b.connected {
		source, registered, policy = proto.SourceRuntime, true, b.policy
	}
	engine := proto.AssistantExecutionIdentity(b.agent, source, b.runtime, b.launcher)
	if engine == "" || !registered {
		return nil, queueRefusal("unknown_engine", i18n.T(i18n.From(ctx), "assistant-conversation_segments.unknown_engine"), nil)
	}
	result := map[string]any{"engine": engine, "registered": registered, "supervision_policy": policy, "prepare": true}
	if b.workspace {
		result["empty_prepare"] = proto.WorkspaceEmptyPrepare
	}
	if resume != "" && canResume(resume) {
		result["resume_session"] = resume
	}
	return result, nil
}
