package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stoppedBackgroundTasksKey struct{}

// WithStoppedBackgroundTasks attaches the background task descriptions explicitly stopped by the owner
// so the assistant send path delivers the stopped-tasks notice into the agent's next message.
func WithStoppedBackgroundTasks(ctx context.Context, tasks []string) context.Context {
	if len(tasks) == 0 {
		return ctx
	}
	return context.WithValue(ctx, stoppedBackgroundTasksKey{}, slices.Clone(tasks))
}

// StoppedBackgroundTasksFrom reads the stopped background task descriptions attached by WithStoppedBackgroundTasks.
func StoppedBackgroundTasksFrom(ctx context.Context) []string {
	tasks, _ := ctx.Value(stoppedBackgroundTasksKey{}).([]string)
	return tasks
}

// LaunchOf returns the launch metadata for conversation id's process p; a nil p names only id.
func LaunchOf(p *Process, id string) recordwire.AssistantLaunch {
	if p == nil {
		return recordwire.AssistantLaunch{ID: wireids.SessionID(id)}
	}
	return recordwire.AssistantLaunch{
		ID:       wireids.SessionID(id),
		Cwd:      p.StartedWith().Cwd,
		Launcher: p.StartedWith().Launcher,
	}
}

// ScheduleTaskSync schedules one Codex background-terminal reader for p and coalesces triggers into a trailing read.
// onRead commits each completed list read.
func ScheduleTaskSync(p *Process, supersede bool, onRead func(p *Process, revision uint64, tasks []string, err error)) <-chan struct{} {
	done, start := p.BeginTaskSync(supersede)
	if start {
		go runTaskSyncLoop(p, onRead)
	}
	return done
}

func runTaskSyncLoop(p *Process, onRead func(p *Process, revision uint64, tasks []string, err error)) {
	for revision, more := p.NextTaskRead(true); more; revision, more = p.NextTaskRead(false) {
		ctx, cancel := context.WithTimeout(context.Background(), TaskSyncTimeout)
		tasks, err := p.Codex().ReadBackgroundTasks(ctx)
		cancel()
		onRead(p, revision, tasks, err)
	}
}

// SyncTasks requests a superseding Codex task read and waits until the inventory is observed with no reader in flight.
func SyncTasks(ctx context.Context, p *Process, onRead func(p *Process, revision uint64, tasks []string, err error)) bool {
	return ctx.Err() == nil && p.AwaitTaskSync(ctx, ScheduleTaskSync(p, true, onRead))
}

// RefreshCodexTasks reads the background terminals of an idle Codex process again if they may have ended unnoticed,
// or waits for an in-flight read.
func RefreshCodexTasks(ctx context.Context, p *Process, retiring, observe bool, onRead func(p *Process, revision uint64, tasks []string, err error)) {
	done, stale := p.StaleInventory(retiring, observe)
	switch {
	case !stale:
	case done != nil:
		p.AwaitTaskSync(ctx, done)
	default:
		SyncTasks(ctx, p, onRead)
	}
}

// RuntimeBackgroundRefusal words a runtime's refusal of a message held back by background work with the session's
// background task list. Any other error is returned unchanged.
func RuntimeBackgroundRefusal(ctx context.Context, err error, background []proto.BackgroundTask) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeConversationBusy || !subagentlife.HeldByBackground(re.Data) {
		return err
	}
	key := "rpc-errors.runtime_background_work"
	if len(background) > 0 {
		key = "rpc-errors.runtime_background_tasks"
	}
	return BackgroundBusyRefusal(i18n.From(ctx), key, background)
}

// StopLocalProcessTasks stops running background tasks of a live local assistant process p, refusing when a foreground
// turn or compaction is active.
func StopLocalProcessTasks(
	ctx context.Context,
	p *Process,
	cancelRecovery func(),
	stopAndForget func(),
	stopAndWait func(*Process) int,
	notify func(),
) ([]string, error) {
	busy, compacting, stopped := p.HoldsUp()
	isCodex := p.Codex() != nil
	if busy || compacting {
		reason := assistantwire.BusyReasonTurn
		if compacting && !busy {
			reason = assistantwire.BusyReasonCompacting
		}
		return nil, queueRefusal(
			assistantwire.CodeConversationBusy,
			i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"),
			map[string]any{"reason": reason},
		)
	}
	if isCodex {
		_ = p.Codex().CleanBackgroundTerminals(context.WithoutCancel(ctx))
	}
	cancelRecovery()
	stopAndForget()
	stopAndWait(p)
	notify()
	return subagentlife.Names(i18n.From(ctx), stopped), nil
}

// StopAgyBackgroundTasks ends background work holding open an Antigravity conversation while refusing when a live
// foreground turn or owner question is active.
func StopAgyBackgroundTasks(
	ctx context.Context,
	id string,
	row proto.Session,
	turnActive bool,
	sendNow func(ctx context.Context, params json.RawMessage) error,
) ([]string, error) {
	if !steerrest.AgyStopAllow(row, turnActive) {
		return nil, queueRefusal(
			assistantwire.CodeConversationBusy,
			i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"),
			map[string]any{"reason": assistantwire.BusyReasonTurn},
		)
	}
	params, _ := json.Marshal(map[string]any{
		"session_id":      id,
		"stop_background": true,
		"source":          "send_now_stop_background",
		"reason":          "stop_background",
	})
	if err := sendNow(ctx, params); err != nil {
		return nil, err
	}
	return subagentlife.Names(i18n.From(ctx), row.Background), nil
}

// HasRunningSubagent reports whether conversation id has any unfinished, non-stale native subagent on disk whose
// completion has not yet been recorded in the parent transcript.
func HasRunningSubagent(id string, subagentDir string, ended func(agentID, toolUseID string) bool) bool {
	if id == "" || subagentDir == "" {
		return false
	}
	return subagentlife.HasRunningSubagentOnDisk(subagentDir, time.Now(), ended)
}

// RunningSubagentSet returns the subset of ids currently running a native subagent on disk.
func RunningSubagentSet(ids []string, hasRunning func(string) bool) map[string]bool {
	var out map[string]bool
	for _, id := range ids {
		if hasRunning(id) {
			if out == nil {
				out = map[string]bool{}
			}
			out[id] = true
		}
	}
	return out
}

// CategoriesIdleRecycleAllowed reports whether a categories-stale resident process has no active turn/compaction/queue
// and its explicitly reported background-task inventory is now empty after a fresh sync (#20009).
func CategoriesIdleRecycleAllowed(ctx context.Context, p *Process, hasRunningSubagent func(string) bool) bool {
	if !p.HostsSubagents() || !p.OnlyReportedTasks() || hasRunningSubagent(p.ID()) {
		return false
	}
	return p.RefreshClaudeTasks(ctx) == 0 && !hasRunningSubagent(p.ID())
}
