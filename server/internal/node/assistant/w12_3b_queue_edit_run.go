package assistant

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// CodexEditQueueDeps are the node-side operations the edit execution needs.
type CodexEditQueueDeps interface {
	SendNowDoubt(thread string) (submissionID, clientMsgID string, steerUnknown bool)
	RefreshQueue(thread string)
	RememberQueue(ctx context.Context, thread string)
	NotifySessions()
}

// CodexEditQueue lists the queue, validates keep and applies the edit,
// returning the projected answer and a coded refusal or wire error.
func CodexEditQueue(ctx context.Context, call CodexQueueCallFunc, d CodexEditQueueDeps, thread string, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		return proto.QueueEdit{}, queueRefusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	texts, images, drop, planOK := PlanCodexQueueEdit(entries, keep)
	if len(texts) == 0 {
		return proto.QueueEdit{}, queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	answer := proto.QueueEdit{Queue: texts, Images: images}
	if !planOK || QueueChanged(expected, texts) {
		return answer, QueueChangedRefusal()
	}
	if pending, _, _ := d.SendNowDoubt(thread); pending != "" && codexQueueHasID(entries, pending) {
		return answer, inDoubtRefusal("Check the pending Codex delivery before changing the queue.")
	}
	// The app-server offers no atomic move. Deleting and recreating a
	// suffix can lose kept inputs and invalidate a pending Send now receipt.
	if !slices.IsSorted(keep) {
		return answer, queueRefusal("queue_edit_unsupported", "Codex cannot reorder these messages safely. The queue is unchanged.", nil)
	}
	if len(drop) == 0 {
		return answer, nil
	}
	if revision == "" || revision != CodexQueueRevision(thread, entries) {
		d.RefreshQueue(thread)
		return answer, QueueChangedRefusal()
	}
	for _, i := range drop {
		var result struct {
			Deleted bool `json:"deleted"`
		}
		params, _ := json.Marshal(map[string]any{
			"threadId":           thread,
			"queuedSubmissionId": entries[i].ID(),
		})
		if err := call(ctx, "thread/queue/delete", params, &result); err != nil {
			d.RefreshQueue(thread)
			return answer, err
		}
		if !result.Deleted {
			// Codex already took the entry: the queue moved under us.
			d.RefreshQueue(thread)
			return answer, queueRefusal("queue_changed", "the Codex queue changed meanwhile: look again", nil)
		}
	}
	d.RememberQueue(ctx, thread)
	d.NotifySessions()
	return answer, nil
}
