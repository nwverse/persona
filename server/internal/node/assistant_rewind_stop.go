package node

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/transcript"
)

func init() {
	register(&nodeBindings, assistantwire.DeviceSessionRewindPreview, func(n *Node, t *Methods) {
		BindSession(t, assistantwire.DeviceSessionRewindPreview, func(ctx context.Context, a Admission, p rewindPreviewParams) (rewindPreview, error) {
			return n.previewRewind(ctx, a.SessionID(), p.TargetItemID)
		})
	})
}

// rewindCut is what one rewind left out of a Claude transcript: its first and last line. Keep: the file alone does not
// show a later reader the same (transcript/rewind_point.go), so it is remembered for the life of the file.
type rewindCut struct {
	From string `json:"from"`
	Last string `json:"last"`
	Keep bool   `json:"keep,omitempty"`
}

// hasRewound says the node remembers a rewind the conversation's transcript has to be read with.
func (st *sessionState) hasRewound() bool {
	return st.PendingRewindCutUUID != "" || len(st.RewindCuts) > 0
}

// restoreRewound applies the remembered rewinds to f, just read; it says whether anything was left out.
func (st *sessionState) restoreRewound(f *transcript.File) bool {
	applied := false
	if len(st.RewindCuts) > 0 {
		cuts := make([][2]string, len(st.RewindCuts))
		for i, c := range st.RewindCuts {
			cuts[i] = [2]string{c.From, c.Last}
		}
		applied = f.RestoreCuts(cuts)
	}
	if st.PendingRewindCutUUID == "" {
		return applied
	}
	var ok bool
	if c := st.PendingRewindCut; c != nil {
		_, ok = f.RewoundFrom(c.From, c.Last)
	} else { // written by a node from before cuts had a last line
		_, ok = f.RewoundAt(st.PendingRewindCutUUID)
	}
	return ok || applied
}

// rewindPending says the conversation's next message goes on from a rewind.
func (n *Node) rewindPending(id string) bool {
	if n.state == nil {
		return false
	}
	st, ok := n.state.get(id)
	return ok && (st.PendingRewindReset || st.PendingRewindAnchor != "")
}

// rewindTakeBackWait bounds taking the waiting messages back from Claude Code before it is stopped.
const rewindTakeBackWait = 5 * time.Second

// stopForRewind stops conversation id's process p in the middle of its turn, as Stop does, and returns once it exited.
// The messages Claude Code still held are taken back first, by its own cancel, which says for each whether it had started:
// one that had is part of what is rewound or kept, and is not sent again. The caller holds the conversation's typing and
// lifecycle locks, so none starts before the rewind is done, and sends them again after (sendHeldAgain).
func (n *Node) stopForRewind(ctx context.Context, id string, p *assistantProc) []assistantInput {
	n.cancelAssistantRecovery(id)
	p.mu.Lock()
	waiting := slices.DeleteFunc(slices.Clone(p.written), func(w assistantInput) bool { return !p.holdsLocked(w) })
	p.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, rewindTakeBackWait)
	defer cancel()
	var held []assistantInput
	for _, w := range waiting {
		back, err := p.cancelQueued(cctx, w.id)
		if back || err != nil && w.queued { // it does not answer: what it said last is that the message waits
			held = append(held, w)
		}
	}
	n.mu.Lock()
	current := n.takeAssistantLocked(id)
	n.mu.Unlock()
	n.retireAuthority(true, current, false)
	p.forgetTaskInventory()
	if left := stopAndWait([]*assistantProc{p}); left > 0 {
		n.logf("assistant %s: the process stopped for a rewind has not exited yet", short(id))
	}
	n.rememberTasks(id, nil)
	n.logf("assistant %s: stopped its turn to rewind (%d message(s) held for after)", short(id), len(held))
	return held
}

// sendHeldAgain gives conversation id the messages it had not started when a rewind stopped it, in their order. The first
// one starts the conversation again from the rewind point; the ones behind it wait in Claude Code's queue as before.
func (n *Node) sendHeldAgain(id string, held []assistantInput) {
	for i, w := range held {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second) // as recoverAssistantSend
		launcher, execution, err := n.recoveryExecution(ctx, id)
		if err == nil {
			if w.supervision {
				ctx = context.WithValue(ctx, supervisionDeliveryKey{}, true)
			}
			ctx = runtimeextras.WithInput(ctx, w.turn, withClientMsgID)
			_, err = n.assistantSend(ctx, id, "", launcher, w.text, w.images, "", "", execution)
		}
		cancel()
		if err != nil {
			n.logf("assistant %s: %d message(s) held for a rewind did not go in again: %v", short(id), len(held)-i, err)
			return
		}
	}
}

type rewindPreviewParams struct {
	TargetItemID string `json:"target_item_id"`
}

// rewindPreview is what a rewind to an item would do, as the client shows it before asking for it.
type rewindPreview struct {
	TargetItemID string `json:"target_item_id"`          // the first item that goes
	Moved        bool   `json:"moved,omitempty"`         // that is earlier than the item asked for
	MidTurn      bool   `json:"mid_turn,omitempty"`      // the turn it is in keeps its beginning
	Turns        int    `json:"turns"`                   // how many turns start in what goes
	FirstMessage bool   `json:"first_message,omitempty"` // nothing is left
	Working      bool   `json:"working,omitempty"`       // a turn is running: the rewind has to stop it
	Supervision  int    `json:"supervision,omitempty"`   // of what goes: task supervision messages, not sent again
	Relayed      int    `json:"relayed,omitempty"`       // and messages relayed from another conversation
	Waiting      int    `json:"waiting,omitempty"`       // messages not started yet, sent again after the rewind
}

// previewRewind answers session.rewind_preview. It is a method of its own, not a flag of session.rewind, so that a node
// that does not know it refuses instead of rewinding. It changes nothing and takes no lock.
func (n *Node) previewRewind(ctx context.Context, id, target string) (rewindPreview, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return rewindPreview{}, err
	}
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	if !n.isAssistantSession(id) || n.runtimeAssistant(id) || n.isVisitorSession(id) || st.Visitor ||
		n.assistantRewindForbidden(id, st.Cwd, st, nil) || n.assistantConversationAgent(ctx, id, st) != "claude" {
		return rewindPreview{}, rewindError(rewindUnsupported, "This conversation does not support rewinding to this point.")
	}
	f, err := n.file(id)
	if err != nil {
		return rewindPreview{}, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	n.refresh(id, f) // the lines it reads are pushed, not lost to the clients watching
	plan, err := claudeRewindPlan(f, rewindOpts{TargetItemID: target})
	if err != nil {
		return rewindPreview{}, err
	}
	out := rewindPreview{TargetItemID: plan.TargetItemID(), Moved: plan.Moved(), MidTurn: plan.MidTurn(), Turns: plan.Turns(), FirstMessage: plan.FirstMessage()}
	out.Supervision, out.Relayed = plan.Delivered()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.alive() {
		p.mu.Lock()
		out.Working = p.workingLocked()
		for _, w := range p.written {
			if p.holdsLocked(w) {
				out.Waiting++
			}
		}
		p.mu.Unlock()
	}
	return out, nil
}
