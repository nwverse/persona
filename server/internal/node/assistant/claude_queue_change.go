package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// WithDeliveryID keeps the original client identity separate from the CLI
// lifecycle UUID. The latter changes on every rewrite.
func (q W122QueueItem) WithDeliveryID(id string) W122QueueItem {
	if id != "" {
		q.delivery = id
	}
	return q
}

type queueChange struct {
	items   []W122QueueItem
	pending map[string]bool
	finish  func([]string, bool) error
}

func stageChange(ctx context.Context, d W122QueueDeps, id string, items []W122QueueItem) (*queueChange, error) {
	c := &queueChange{items: items, pending: map[string]bool{}}
	var lines []json.RawMessage
	for _, item := range items {
		line, err := json.Marshal(map[string]any{"uuid": item.id, "sent_at": time.Now(), "client_msg_id": item.delivery, "text": item.text, "images": item.images})
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	finish, err := tuisubmit.StageQueueChange(ctx, d.W122JournalPath(id), lines)
	if err != nil {
		return nil, err
	}
	c.finish = finish
	return c, nil
}

// An acknowledged urgent write must never turn into a retryable send error.
// The original inputs have their own durable unconfirmed reports.
type acceptedUrgent struct{ error }

func UrgentAccepted(err error) bool {
	var accepted acceptedUrgent
	return errors.As(err, &accepted)
}

func (c *queueChange) settle(accepted bool, failures ...error) error {
	cause := errors.Join(failures...)
	var ids []string
	for _, item := range c.items {
		if c.pending[item.id] {
			ids = append(ids, item.delivery)
		}
	}
	if err := c.finish(ids, accepted); err != nil {
		cause = errors.Join(cause, err)
		ids = nil
		for _, item := range c.items {
			ids = append(ids, item.delivery)
		}
	}
	if cause == nil {
		return nil
	}
	if len(ids) == 0 {
		return fmt.Errorf("urgent input write unconfirmed: %w", cause)
	}
	message := fmt.Sprintf("queue outcome unconfirmed for %q: %v", ids, cause)
	if accepted {
		return acceptedUrgent{fmt.Errorf("urgent input accepted; %s", message)}
	}
	code := "assistant_control_failed"
	var refused *rpc.Error
	if errors.As(cause, &refused) {
		code = refused.Code
	}
	return errors.Join(queueRefusal(code, message, map[string]any{"delivered": "unknown"}), cause)
}

// Cancel from the tail. If a cancellation fails, the untouched prefix is
// already in place and the confirmed suffix can simply be appended.
func insertUrgent(d W122QueueDeps, ctx context.Context, q W122QueueProc, in any, items []W122QueueItem) error {
	c, err := stageChange(ctx, d, q.ID(), items)
	if err != nil {
		return err
	}
	defer d.W122NotifySessions()
	var displaced []W122QueueItem
	var cause error
	for _, w := range slices.Backward(items) {
		ok, err := q.Cancel(ctx, w.ID())
		if err != nil {
			c.pending[w.id] = true
			cause = err
			break
		}
		if ok {
			displaced = append(displaced, w)
			c.pending[w.id] = true
		}
	}
	accepted := false
	if cause == nil {
		cause = q.WriteUrgent(ctx, in)
		accepted = cause == nil
	}
	for _, w := range slices.Backward(displaced) {
		if err := d.W122WriteAgain(ctx, q.Raw(), w); err != nil {
			cause = errors.Join(cause, err)
			break
		}
		delete(c.pending, w.id)
	}
	return c.settle(accepted, cause)
}

// CancellationResult distinguishes a negative answer from a missing one.
func CancellationResult(raw json.RawMessage, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	var answer struct {
		Cancelled *bool `json:"cancelled"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Cancelled == nil {
		return false, errors.New("missing cancellation acknowledgement")
	}
	return *answer.Cancelled, nil
}
