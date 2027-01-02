package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Codex leaves a thread's queue alone once its turn was interrupted, across a restart too, until some turn ends by itself.
// Then it runs the whole queue. A message sent after a Stop therefore gets no turn of its own while others wait: it would
// overtake them, and they would run after it whoever it was from.

// queuesBehind says that the message goes behind those that wait in the thread. One that asked to go in at once, an answer
// to Codex and a recovery's resend do not. Only the chain tells a resend: while a fallback model is held, every message is
// marked fromRecovery.
func (c codexCarrier) queuesBehind(ctx context.Context) bool {
	return !c.answer && c.chain == nil && !sessionassistant.Interjects(ctx)
}

// fromPersona says that Persona wrote the message, or relays one that the owner did not write here.
func (c codexCarrier) fromPersona(ctx context.Context, text string) bool {
	return c.background || sessionassistant.SourceKind(ctx) != "" || prompts.ParseInjected(text) != nil
}

// overtakes says that the owner's message would pass earlier ones of theirs if it joined the turn that runs. The apps say
// nothing of joining while some wait, and show it as queued.
func (c codexCarrier) overtakes(ctx context.Context, cx *CodexConn, thread, text string) (bool, error) {
	if !c.queuesBehind(ctx) || c.fromPersona(ctx, text) {
		return false, nil
	}
	entries, err := ListCodexQueue(ctx, QueueCall(cx.Call), thread)
	var rejected *nodekit.CodexError
	if errors.As(err, &rejected) {
		return false, nil // this Codex has no queue
	}
	return slices.ContainsFunc(entries, ownerSees), err
}

// sendBehind puts the message behind those the owner sees waiting in thread and has Codex go on with the first of them.
// queued is false when none waits: the message starts a turn. params are that turn's.
func (c codexCarrier) sendBehind(ctx context.Context, cx *CodexConn, thread, text string, input []map[string]any, raw json.RawMessage, params map[string]any) (queued bool, err error) {
	defer cx.queueRecovery.Begin()()
	call := QueueCall(cx.Call)
	var rejected *nodekit.CodexError
	entries, err := ListCodexQueue(ctx, call, thread)
	if errors.As(err, &rejected) {
		return false, nil // this Codex has no queue
	}
	head := slices.IndexFunc(entries, ownerSees)
	if err != nil || head < 0 {
		return false, err
	}
	if c.fromPersona(ctx, text) {
		// Only the owner sets a stopped queue going. The manager keeps its messages while it sees one
		// (supervisequeue.IdleParkedRuntimeQueue), but it sees none while the process is gone.
		return false, queueRefusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_queue_stopped"),
			map[string]any{"reason": assistantwire.BusyReasonTurn})
	}
	if err := cx.startup.Ready(ctx, thread, cx.Call); err != nil {
		return false, err // what waits would run without Persona's tools in a process that has just started
	}
	d := queueAction{CodexConn: cx}
	if id, client, steerUnknown := cx.DoubtedSend(thread); id != "" && codexQueueHasID(entries, id) {
		// A Send now gave this one to Codex, or may have. Left in the queue it would run a second time.
		if steerUnknown || reconcileSendNowDoubt(ctx, call, d, thread, id, client, entries) != nil {
			return false, queueRefusal("send_now_in_doubt", "Codex did not confirm an earlier message. Check the conversation before sending again.",
				map[string]any{"reason": "codex_queue_pending"})
		}
		if entries, err = ListCodexQueue(ctx, call, thread); err != nil {
			return false, err
		}
		if head = slices.IndexFunc(entries, ownerSees); head < 0 {
			return false, nil
		}
	}
	first, err := cx.queueRecovery.prepareSend(ctx, call, d, thread, entries, entries[head])
	if err != nil {
		return false, err
	}
	// The queue runs on the thread's settings, which are still those of the turn that was stopped.
	settings := maps.Clone(params)
	delete(settings, "input")
	if len(settings) > 1 { // more than the thread's id
		if err := cx.Call(ctx, "thread/settings/update", settings, nil); errors.As(err, &rejected) {
			return false, nil // a turn of its own brings them, or is refused for them
		} else if err != nil {
			return false, err
		}
	}
	if err := cx.queueInput(ctx, thread, c.trace, input); err != nil {
		return false, err // nothing runs for a message that may not be there
	}
	c.effects.Enqueued(cx, thread, CodexInputTextRaw(raw))
	cx.runQueued(ctx, call, thread, first.ID())
	return true, nil
}

func ownerSees(e CodexQueueEntry) bool { return !InternalQueueInput(e.Text(), false) }

// goOnIfStopped has the queue go on when the turn that a message of the owner's was put behind is over by now. Had it been
// stopped, the message would wait for the next one. Codex refuses this when it goes on by itself.
func (c *CodexConn) goOnIfStopped(ctx context.Context, thread string) {
	if c.Turn() != "" {
		return
	}
	defer c.queueRecovery.Begin()()
	call := QueueCall(c.Call)
	entries, err := ListCodexQueue(ctx, call, thread)
	head := slices.IndexFunc(entries, ownerSees)
	if err == nil && head < 0 {
		return
	}
	if id, _, _ := c.DoubtedSend(thread); id != "" && codexQueueHasID(entries, id) {
		err = errors.New("a Send now is in doubt") // the next message settles that first
	}
	var first CodexQueueEntry
	if err == nil {
		first, err = c.queueRecovery.prepareSend(ctx, call, queueAction{CodexConn: c}, thread, entries, entries[head])
	}
	if err != nil {
		c.p.log("assistant codex %s: the queue may wait for the next message: %v", shortID(thread), err)
		return
	}
	c.runQueued(ctx, call, thread, first.ID())
}

// runQueued has Codex run the submission, and by itself the ones behind it as each turn ends. A refusal says that a turn
// runs already or that Codex took the submission meanwhile. Without an answer either way, what still waits stays listed.
func (c *CodexConn) runQueued(ctx context.Context, call CodexQueueCallFunc, thread, submission string) {
	params, _ := json.Marshal(map[string]any{"threadId": thread, "queuedSubmissionId": submission})
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	c.turnAsked()
	_, _, ended := c.Turns()
	if err := call(ctx, "thread/queue/start", params, &started); err != nil {
		c.p.turnNotDelivered()
		c.p.log("assistant codex %s: the queue did not go on: %v", shortID(thread), err)
		return
	}
	c.queueGoesOn(started.Turn.ID, ended)
	c.RememberQueue(ctx, thread)
}

// queueGoesOn: the app-server runs turn for a submission. ended is the last turn that had ended before it was asked to. What
// it said of this turn and the next ones since then is newer.
func (c *CodexConn) queueGoesOn(turn, ended string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turnID == "" && c.endedTurnID == ended {
		c.turnID = turn
	}
}
