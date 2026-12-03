package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// codexQueueListPage is the `thread/queue/list` result page.
type codexQueueListPage struct {
	Data       []codexQueueEntry `json:"data"`
	NextCursor string            `json:"nextCursor"`
}

// sendCodexQueuedNow delivers the first queued Codex follow-up into the running turn
// without interrupting it (`turn/steer` at the next tool boundary) and removes the same
// text from Codex's persistent app-server queue so the Agent does not receive it again
// when the turn ends (#21867).
//
// Codex has no atomic "send this queued item now" RPC and `thread/queue/start` is refused
// while a turn is active, so this is a reconcile: match the text Persona projected to a
// unique persistent entry, steer its exact stored text, then delete and re-list. Every
// ambiguous or non-reconcilable surface is a coded refusal before anything is sent; a
// failed removal after the steer is the one uncertain-delivery outcome.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	want := ""
	if row, ok := n.lastCodexRow(id); ok && len(row.Queued) > 0 {
		want = row.Queued[0]
	}

	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil || c == nil || c.wire == nil || t.id == "" {
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	if want == "" {
		// The session snapshot may be stale right after a queue push; the persistent list is authoritative.
		if page, lerr := codexQueueList(ctx, c, t.id); lerr == nil && len(page.Data) > 0 {
			want = page.Data[0].text()
		}
	}

	page, err := codexQueueList(ctx, c, t.id)
	if err != nil {
		return refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	entry, perr := planCodexQueuedNow(want, page.Data)
	if perr != nil {
		return perr
	}

	// interjection=true takes the busy path straight to turn/steer (it skips the
	// queue/add fallback), so this never creates a second persistent entry.
	if err := n.sendCodexInterjection(ctx, id, entry.text()); err != nil {
		return err
	}

	if err := c.wire.call(ctx, "thread/queue/delete", map[string]any{
		"threadId":           t.id,
		"queuedSubmissionId": entry.ID,
	}, nil); err != nil {
		return codexQueueRemovalUncertain(entry.ID, err)
	}
	after, err := codexQueueList(ctx, c, t.id)
	if err != nil {
		return codexQueueRemovalUncertain(entry.ID, err)
	}
	for _, e := range after.Data {
		if e.ID == entry.ID {
			return codexQueueRemovalUncertain(entry.ID, nil)
		}
	}
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

func codexQueueList(ctx context.Context, c *codexRemote, threadID string) (codexQueueListPage, error) {
	var page codexQueueListPage
	err := c.wire.call(ctx, "thread/queue/list", map[string]any{"threadId": threadID}, &page)
	return page, err
}

// codexQueueRemovalUncertain reports that the text was steered but its persistent entry
// could not be confirmed removed: it may be delivered again at turn end. It mirrors the
// Claude send-now in-doubt outcome and never triggers a retry of the steer.
func codexQueueRemovalUncertain(id string, cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	_ = id
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
