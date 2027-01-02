package taskapp

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// startCall is one session.start a to-do's start has out with a computer, and when that computer's Codex asked its
// owner to review its hooks for it (zero: it has not).
type startCall struct {
	machine string
	review  time.Time
}

// Calling records that the start of to-do id has its session.start out with machine until the returned func runs.
// Only while the call is out can a card from that machine say the start waits for the owner (NoteHooksReview). The
// caller stamps the reply budget on the context that bounds the call itself (WithReplyBudget).
func (b *StartClaims) Calling(id, machine string) func() {
	if id == "" || machine == "" {
		return func() {}
	}
	c := &startCall{machine: machine}
	b.mu.Lock()
	b.calls[id] = c
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.calls[id] != c {
			return
		}
		delete(b.calls, id)
		if !c.review.IsZero() && b.changed != nil {
			b.changed()
		}
	}
}

// NoteHooksReview takes a node's claim that ix, the owner's private Codex hooks review card, holds the start of the
// to-do it names, and returns ix without the claim. The claim counts only for that to-do's start call out with the
// computer the card came from, so no computer can mark another's start; it never binds the card to the to-do.
func (b *StartClaims) NoteHooksReview(ix proto.Interaction) proto.Interaction {
	id := string(ix.StartTodo)
	ix.StartTodo = ""
	if id == "" || ix.ToolName != proto.ToolCodexStartHooks || ix.Kind != proto.IxQuestion || !ix.Private || ix.MachineID == "" {
		return ix
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.calls[id]; c != nil && c.machine == ix.MachineID && c.review.IsZero() {
		c.review = ix.CreatedAt
		if c.review.IsZero() {
			c.review = time.Now().UTC()
		}
		if b.changed != nil {
			b.changed()
		}
	}
	return ix
}

// HooksReviewSince is when the start of to-do id began to wait for its owner to review Codex's hooks; zero when it
// does not wait for that.
func (b *StartClaims) HooksReviewSince(id string) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := b.calls[id]; c != nil {
		return c.review
	}
	return time.Time{}
}

// WithReplyBudget tells the node how long ctx still waits for the reply to the session.start in params, so that a wait
// for a person there ends in a refusal this caller still reads (sessionexec.StartCaller on the node). ctx must be the
// context the call itself is sent on: an outer one can outlast a shorter wait inside it.
func WithReplyBudget(ctx context.Context, params map[string]any) map[string]any {
	if deadline, ok := ctx.Deadline(); ok {
		params["reply_within_ms"] = max(time.Until(deadline).Milliseconds(), 1)
	}
	return params
}
