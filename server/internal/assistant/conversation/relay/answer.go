package relay

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// AnswerStore commits an answer to a question that had expired, with every setting that goes with it, in one transaction.
type AnswerStore interface {
	CommitTodoAnswer(ctx context.Context, id string, decisions []db.TodoDecisionRow, settings map[string]any, at time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
}

// AnswerCommit is the part of that commit which belongs to the to-dos and the questions. It is called under the ledger's
// lock, with those of the to-dos and the questions held by the caller.
type AnswerCommit interface {
	// Records is the setting the answered question is saved in.
	Records() (key string, value any)
	// Uncertain: the commit failed, and may have gone through all the same.
	Uncertain(err error)
	// Committed: it went through. An error leaves the queue as it was.
	Committed(row *db.TodoRow, added []db.TodoDecisionRow) error
}

// CommitExpiredAnswer saves the answer msg last in to's queue in one transaction with decisions and the records of part.
// Nothing may be sent, and nobody told, before it returns no error. commitCtx is the context of that transaction.
func (b *Ledger) CommitExpiredAnswer(ctx, commitCtx context.Context, st AnswerStore, part AnswerCommit, to string, msg Message, decisions []db.TodoDecisionRow, now time.Time) error {
	r := NewReceiver(&b.mu, receiver{b: b, to: to, now: now})
	return Commit(ctx, r, to, func(depth int) Message { msg.Depth = depth; return msg }, func(with Lines[Message]) error {
		next := b.st
		next.Queue = with
		values, err := b.rows.Values(stateKey, next)
		if err != nil {
			return err
		}
		key, records := part.Records()
		values[key] = records
		row, added, err := st.CommitTodoAnswer(commitCtx, msg.From, decisions, values, now)
		if err != nil {
			b.observe(err)
			b.loaded = false // a commit whose reply was lost may be durable: whoever looks next reads it again
			part.Uncertain(err)
			return err
		}
		if err := part.Committed(row, added); err != nil {
			return err
		}
		b.persisted = cloneState(next)
		b.rows.Invalidate()
		b.rev++
		return nil
	})
}
