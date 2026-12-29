package assistant

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexEditQueueDeps are the node-side operations the edit execution needs.
type CodexEditQueueDeps interface {
	SendNowDoubt(thread string) (submissionID, clientMsgID string, steerUnknown bool)
	RefreshQueue(thread string)
	RememberQueue(ctx context.Context, thread string)
}

// CodexEditQueue lists the queue, validates keep and applies the edit,
// returning the projected answer and a coded refusal or wire error.
func CodexEditQueue(ctx context.Context, call CodexQueueCallFunc, d CodexEditQueueDeps, thread string, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		return proto.QueueEdit{}, queueRefusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	texts, images, drop, again, planOK := PlanCodexQueueEdit(entries, keep)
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

	current := CodexQueueRevision(thread, entries)
	if current == "" || (revision != "" && revision != current) {
		d.RefreshQueue(thread)
		return answer, QueueChangedRefusal()
	}
	if revision == "" {
		for _, i := range drop {
			if !entries[i].TextOnly() {
				return answer, queueRefusal("queue_attachment_identity_required", "Update the app or use the latest web client to remove attachments safely.", nil)
			}
		}
	}
	if len(drop)+len(again) == 0 {
		return answer, nil
	}
	failed := func() (proto.QueueEdit, error) {
		d.RefreshQueue(thread)
		return answer, queueRefusal("queue_edit_in_doubt", "The queue edit may be incomplete. Check the conversation and remove any extra copy before sending again.", map[string]any{"delivered": "unknown"})
	}
	ids := make(map[string]bool, len(entries))
	for _, e := range entries {
		ids[e.ID()] = true
	}
	for _, i := range again {
		if !moveQueueEntry(ctx, call, thread, entries[i], ids) {
			return failed()
		}
	}
	for _, i := range drop {
		deleted, err := deleteQueueEntry(ctx, call, thread, entries[i].ID())
		if err != nil || !deleted {
			return failed()
		}
	}
	d.RememberQueue(ctx, thread)
	return answer, nil
}

func deleteQueueEntry(ctx context.Context, call CodexQueueCallFunc, thread, id string) (bool, error) {
	params, _ := json.Marshal(map[string]string{"threadId": thread, "queuedSubmissionId": id})
	var result struct{ Deleted *bool }
	err := call(ctx, "thread/queue/delete", params, &result)
	if err != nil {
		return false, err
	}
	if result.Deleted == nil {
		return false, io.ErrUnexpectedEOF
	}
	return *result.Deleted, nil
}

// Only one copy can be outstanding. Never roll back a replacement after a
// delete timeout: the original delete may still commit after our next read.
func moveQueueEntry(ctx context.Context, call CodexQueueCallFunc, thread string, e CodexQueueEntry, ids map[string]bool) bool {
	client := uuid.NewString()
	params, err := json.Marshal(map[string]any{"threadId": thread, "clientUserMessageId": client, "input": e.Inputs()})
	if err != nil {
		return false
	}
	var result struct{ QueuedSubmission struct{ ID string } }
	err = call(ctx, "thread/queue/add", params, &result)
	id := result.QueuedSubmission.ID
	if err != nil || id == "" || ids[id] {
		// The original is untouched. Only undo our own uniquely identified copy.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		items, readErr := ListCodexQueue(cleanup, call, thread)
		if readErr != nil {
			return false
		}
		var copyID string
		for _, item := range items {
			if item.ClientUserMessageID() == client {
				if copyID != "" || item.ID() == "" || ids[item.ID()] {
					return false
				}
				copyID = item.ID()
			}
		}
		if copyID != "" {
			_, _ = deleteQueueEntry(cleanup, call, thread, copyID)
		}
		return false
	}
	ids[id] = true
	deleted, err := deleteQueueEntry(ctx, call, thread, e.ID())
	if err != nil {
		return false
	}
	if !deleted {
		// Already taken. Withdraw the confirmed copy even if the caller left.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _ = deleteQueueEntry(cleanup, call, thread, id)
	}
	return deleted
}
