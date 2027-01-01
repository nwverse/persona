package codexdaemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"

	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Registry) PendingRows(rows []proto.Session) {
	codex.ProjectPending(rows, func(id string) *codex.Pending {

		pending := n.settings.CodexPending(id)

		if pending == nil {
			return nil
		}
		c, t, ok := n.EffortThread(id)
		if !ok {
			return nil
		}
		return n.PendingSettings(id, c, t, pending)
	})
}

func (n *Registry) PendingSettings(id string, c *Remote, t Thread, snapshot *codex.Pending) *codex.Pending {

	return n.settings.CodexFor(id, c.generation, t.id, snapshot)
}

// setCodexPending keeps (p) or drops (nil) the phone's choice waiting for a turn/start.
func (n *Registry) SetPending(id string, p *codex.Pending) {

	n.settings.SetCodex(id, p)
}

func (n *Registry) mergeCodexPending(id, conn, thread string, change codex.ModelChange) {

	n.settings.MergeCodex(id, conn, thread, change, time.Now().UTC())
}

// dropCodexPending drops a choice waiting on thread of connection conn (its app-server no longer has the thread
// loaded: the session ended there).
func (n *Registry) dropCodexPending(id, conn, thread string) {

	n.settings.DropCodexIf(id, conn, thread)
}

// Serialize picks with the next turn/start on this connection, not with
// approvals. Re-read after waiting: another pick may have changed the model.
func (n *Registry) SetSettings(ctx context.Context, id string, c *Remote, t Thread, model, mode, effort string) (queued bool, err error) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && mode == "" && effort == "" {
		return false, nil
	}
	if err := n.models.AwaitLoaded(ctx); err != nil {
		return false, err
	}
	release, err := c.settings.Enter(ctx, t.id)
	if err != nil {
		return false, err
	}
	defer release()
	owner, live, ok := n.EffortThreadCtx(ctx, id)
	if !ok || owner != c || live.id != t.id {
		return false, permissionUnavailable(ctx)
	}
	t = live
	if err := n.models.SwitchRefusal(id); err != nil {
		return false, err
	}
	savedModel, savedEffort := n.history.Selection(id)
	curModel := n.ModelNow(id, c, t, savedModel)
	curEffort := n.EffortNow(id, c, t, savedEffort)
	change, err := codex.PlanChange(model, effort, curModel, curEffort, n.PendingSettings(id, c, t, nil), func(target string) codex.ModelEfforts {
		return codex.EffortsOf(c.startEffortModels(ctx)[target])
	})
	if err != nil {
		return false, err
	}
	what := "思考强度"
	if model != "" {
		what = "模型"
	}
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if mode != "" {
		if err := n.changeCodexPermission(call, id, c, t, mode, change); err != nil {
			return false, err
		}
		if model != "" {
			n.settings.NoteModel(id, model, curModel)
		}
		return false, nil
	}
	err = c.wire.Call(call, "thread/settings/update", change.Params(t.id), nil)
	var re refusedError
	message, isCodex := n.wireFactory.Rejection(err)
	isCodex = isCodex && errors.As(err, &re)
	switch {
	case err == nil:
		n.SetPending(id, nil)
		confirmedModel, confirmedEffort, ok := change.Confirm(call, c.wire.Call, t.id)
		if !ok {
			n.Notify()
			return false, settingsUnknown(ctx)
		}
		c.noteThreadSettings(t.id, confirmedModel, confirmedEffort, true)
		if model != "" {
			n.settings.NoteModel(id, model, curModel)
		}
	case isCodex && re.RPCCode() == -32601:
		c.mu.Lock()
		c.settingsUnsupported = true
		c.unmanaged = false
		c.mu.Unlock()
		// An app-server without the method: the phone's next turn/start on this thread carries the choice.
		n.logf("codex %s: thread/settings/update: %v; settings go with the next message from the phone", id, err)
		n.mergeCodexPending(id, c.generation, t.id, change)
		queued = true
	default:
		// Not set: an earlier choice still waiting is dropped too, so no later turn/start carries what the phone was
		// just told did not take. What the thread runs with stays what the session shows (its next read).
		n.logf("codex %s: thread/settings/update: %v", id, err)
		n.SetPending(id, nil)
		n.Notify()
		switch {
		case isCodex && re.RPCCode() == -32602:
			return false, codexdesktop.Refusal("codex_refused", "Codex 没有接受这个"+what+"："+message)
		case isCodex:
			return false, codexdesktop.Refusal("codex_refused", what+"没有改成：Codex 回复「"+message+"」")
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return false, fmt.Errorf("%s可能没有改成：Codex app-server 没有及时回应，会话里显示的是它现在的设置", what)
		default:
			return false, fmt.Errorf("%s没有改成：和这个会话的 Codex app-server 断开了，稍后再试", what)
		}
	}
	n.Notify()
	return queued, nil
}

// codexTurnSettingsTaken: a turn/start carried the pending model and/or effort; the thread runs with them from now on.
func (n *Registry) codexTurnSettingsTaken(id string, c *Remote, thread, model, effort string) {
	clearEffort := false

	clearEffort = n.settings.TakeCodex(id, c.generation, thread, model, effort)

	if !clearEffort && model != "" && effort == "" && len(c.Efforts(model)) == 0 {
		clearEffort = true
	}
	c.noteThreadSettings(thread, model, effort, effort != "" || clearEffort)
}

// noteThreadSettings records a thread's configured model and/or effort as this connection last learned them.
func (c *Remote) noteThreadSettings(thread, model, effort string, setEffort bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[thread]
	if !ok {
		return
	}
	if codex.Record(&t.model, &t.effort, model, effort, setEffort) {
		t.revision++
		c.threads[thread] = t
	}
}

type ModelSelections interface {
	AwaitLoaded(context.Context) error
	SwitchRefusal(string) error
}
