package terminal

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type RuntimeRetirement interface {
	TryRetire(context.Context, string, proto.StopCause) (handled, done bool, token string, err error)
}

// Activity records the manager's observations. A nil observation is an unguarded request.
type Activity struct {
	runtimeOnly bool
	rev         int64
	hasRev      bool
	updatedAt   time.Time
	pane        string
}

func Observed(runtimeOnly bool, rev int64, hasRev bool, updatedAt time.Time, pane string) *Activity {
	return &Activity{runtimeOnly, rev, hasRev, updatedAt, pane}
}

// Retire stops session id's agent when it is still and keeps its pane, or closes the pane when closeTerminal (the
// user's "Archive and close", or the owner's setting to close an Agent's terminal when its session ends, #10355);
// done false (and no error) when it was not running. With afterExit, an Agent that already quit has the marked, idle
// shell it left closed too (reclaim.AfterExit verifies the original pane and shell). cause is what the
// close records: an automatic one (idle, task_completed) keeps the supervisor's resume, anything else is the user's;
// an after-exit close keeps the cause the Agent stopped with.
func (n Stops) Retire(ctx context.Context, id string, closeTerminal, afterExit bool, cause proto.StopCause, guard *Activity, runtime RuntimeRetirement) (done bool, token string, err error) {
	if !closeTerminal && (guard == nil || !guard.runtimeOnly) {
		if guard != nil {
			return false, "", sessionexec.Refusal(NotRetirable, "guarded retire requires close_terminal", nil)
		}
		done, err = n.Stop(ctx, id, true, proto.StopUnknown, false)
		return done, "", err
	}
	if guard != nil && !guard.hasRev && guard.updatedAt.IsZero() {
		return false, "", sessionexec.Refusal(NotRetirable, "guarded retire requires activity version or timestamp", nil)
	}
	release := n.input.directory.Recovery().Take(id)
	defer release()
	if err := n.target.ResolveStopRuntime(ctx, id); err != nil {
		return false, "", err
	}
	if !cause.AllowsSupervisorResume() || cause == proto.StopRestart || cause == proto.StopTimeout {
		cause = proto.StopUser
	}

	if guard == nil || guard.runtimeOnly {
		if handled, done, token, err := runtime.TryRetire(ctx, id, cause); handled {
			return done, token, err
		}
	}
	unlock, _, ok, err := n.stoppable(ctx, id, true)
	if err != nil {
		return false, "", err
	}
	if !ok {
		if guard != nil && guard.pane != "" {
			return false, "", sessionexec.Refusal(NotRetirable, "session pane changed", nil)
		}
		if !afterExit || guard != nil {
			return false, "", nil
		}
		done, err = n.reclaim.CloseExited(ctx, id, nil)
		return done, "", err
	}
	defer unlock()
	if guard != nil {
		stillRunning, guardErr := n.verifyRetireActivityGuardLocked(ctx, id, guard)
		if guardErr != nil {
			return false, "", guardErr
		}
		if !stillRunning {
			return false, "", nil
		}
	}
	if err := n.Close(ctx, id, cause, nil); err != nil {
		return false, "", err
	}
	return true, "", nil
}

// verifyRetireActivityGuardLocked checks live host state and current transcript activity under n.recovery and n.typing
// locks before a guarded idle terminal close. It returns (false, nil) when the agent is no longer running.
func (n Stops) verifyRetireActivityGuardLocked(ctx context.Context, id string, guard *Activity) (bool, error) {
	a, ok := n.input.pane.view.Agent(id)
	if !ok {
		return false, nil
	}
	if guard.pane != "" && a.PaneID != guard.pane {
		return false, sessionexec.Refusal(NotRetirable, "session pane changed", nil)
	}
	kind := host.ParsePane(a.PaneID).Kind
	h := n.input.pane.hosts.Get(kind)
	if h == nil {
		return false, sessionexec.Refusal(NotRetirable, "this session host is not available", nil)
	}
	if err := n.local.source.RefreshPaneStrict(ctx, a.PaneID); err != nil {
		return false, sessionexec.Refusal(NotRetirable, "could not verify live session state: "+err.Error(), nil)
	}
	a, ok = n.input.pane.view.Agent(id)
	if !ok {
		return false, nil
	}
	if a.AgentStatus != proto.StatusIdle && a.AgentStatus != proto.StatusDone {
		why := "the agent status is unknown"
		if a.AgentStatus != "" {
			why = "the agent is " + a.AgentStatus
		}
		return false, sessionexec.Refusal(NotRetirable, why, nil)
	}
	if guard.pane != "" && a.PaneID != guard.pane {
		return false, sessionexec.Refusal(NotRetirable, "session pane changed", nil)
	}
	if n.activity.RetireDialogOpen(ctx, id, a) {
		return false, sessionexec.Refusal(NotRetirable, "session has an open dialog", nil)
	}
	if head := n.activity.AllowDialog(id); head != "" {
		return false, sessionexec.Refusal(NotRetirable, "session has an open approval dialog", nil)
	}
	if !guard.updatedAt.IsZero() && !a.LastTextAt.IsZero() && a.LastTextAt.After(guard.updatedAt) {
		return false, sessionexec.Refusal(NotRetirable, "session had newer output", nil)
	}
	curRev, curUpdatedAt, hasTranscript := n.activity.CurrentSessionActivity(id, a)
	if guard.hasRev {
		if hasTranscript {
			if curRev != guard.rev {
				return false, sessionexec.Refusal(NotRetirable, "session activity version changed", nil)
			}
		} else if guard.rev > 0 {
			return false, sessionexec.Refusal(NotRetirable, "session activity version could not be verified", nil)
		} else {
			lastRev := n.local.revisions.Rev(id)
			if lastRev != guard.rev {
				return false, sessionexec.Refusal(NotRetirable, "session activity version changed", nil)
			}
		}
	}
	if !guard.updatedAt.IsZero() && hasTranscript && !curUpdatedAt.IsZero() && !curUpdatedAt.Equal(guard.updatedAt) {
		return false, sessionexec.Refusal(NotRetirable, "session activity timestamp changed", nil)
	}
	return true, nil
}

// CloseIdle applies the owner's close-on-end setting without bypassing automatic retirement's guard.
// The running Agent's Close and an already exited Agent's shell both recheck input at their irreversible boundaries.
func (n Stops) CloseIdle(ctx context.Context, id string, cause proto.StopCause, automatic interface {
	Allowed(context.Context, string) bool
}) (stopped, closed bool, err error) {
	if !automatic.Allowed(ctx, id) {
		stopped, err = n.Stop(ctx, id, true, cause, true)
		return stopped, false, err
	}
	release := n.input.directory.Recovery().Take(id)
	defer release()
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	if err := n.local.source.RefreshHostInventory(ctx, false); err != nil {
		return false, false, err
	}
	before := func() error { return n.CheckAutomaticStop(ctx, id) }
	unlock, _, running, err := n.stoppable(ctx, id, true)
	if err != nil {
		return false, false, err
	}
	if running {
		defer unlock()
		err = n.Close(ctx, id, cause, before)
		stopped, closed = err == nil, err == nil
	} else {
		closed, err = n.reclaim.CloseExited(ctx, id, before)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, false, ctxErr
	}
	return stopped, closed, err
}
