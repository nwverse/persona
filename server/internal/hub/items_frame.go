package hub

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

const (
	// wsItemsFrameBudgetBytes caps the serialized JSON size of a single outbound
	// type="items" WebSocket frame. Oversized batches are split into consecutive
	// contiguous frames so clients do not parse multi-megabyte JSON payloads on
	// their UI thread. A single item larger than the budget is still emitted in
	// its own one-item frame so delivery always makes progress.
	wsItemsFrameBudgetBytes = 512 << 10

	// wsRewriteBroadcastMaxBytes and wsRewriteBroadcastMaxFrames cap non-backlog
	// from_seq=0 rewrite broadcasts carrying a history token. An older or
	// un-upgraded node that replays an entire multi-megabyte transcript on a
	// history change would otherwise queue dozens of 512 KiB frames in each
	// subscriber's FIFO outbound channel and delay subsequent sessions updates
	// (such as status: done). Exceeding either cap downgrades the broadcast to a
	// single lightweight history-reset frame (items: [], from_seq: to_seq,
	// to_seq: to_seq) so clients reload only the folded latest window on demand.
	wsRewriteBroadcastMaxBytes  = 2 << 20
	wsRewriteBroadcastMaxFrames = 4

	// wsLargeFrameWarnBytes logs a structured warning (metadata only, never body)
	// whenever an outbound WebSocket frame written by writeWS reaches this size.
	wsLargeFrameWarnBytes = 512 << 10
)

type itemsFrameOpts struct {
	machineID string
	sessionID string
	items     []proto.Item
	span      itemSpan
	backlog   bool
	partial   bool
	fallback  bool
	stale     bool
	moreAfter bool
	batchMore bool
	hasMore   *bool
}

func marshalItemsFrames(opts itemsFrameOpts) ([][]byte, error) {
	frames, _, err := marshalItemsFramesWithLimits(opts, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	return frames, err
}

func marshalItemsFramesWithLimits(opts itemsFrameOpts, budget, maxRewriteBytes, maxRewriteFrames int) ([][]byte, bool, error) {
	return sessioncache.MarshalItemsFramesWithLimits(sessioncache.NewItemsFrameParams(
		opts.machineID, opts.sessionID, opts.items,
		sessioncache.NewSpan(opts.span.History, opts.span.FromSeq, opts.span.ToSeq, opts.span.ClearFloorSeq), opts.span.CommittedToSeq,
		opts.backlog, opts.partial, opts.fallback, opts.stale,
		opts.hasMore, opts.moreAfter, true, true, opts.batchMore,
	), budget, maxRewriteBytes, maxRewriteFrames)
}

func (c *client) warnOversizedFrame(b []byte) {
	c.warnOversizedFrameAt(b, wsLargeFrameWarnBytes)
}

func (c *client) warnOversizedFrameAt(b []byte, threshold int) {
	if threshold <= 0 || len(b) < threshold || c.hub == nil || c.hub.logger == nil {
		return
	}
	var meta struct {
		Type      string            `json:"type"`
		MachineID string            `json:"machine_id"`
		SessionID string            `json:"session_id"`
		Sessions  []json.RawMessage `json:"sessions"`
	}
	_ = json.Unmarshal(b, &meta)
	if meta.Type != "sessions" {
		c.hub.logf("warn: oversized websocket frame type=%q machine_id=%q session_id=%q bytes=%d", meta.Type, meta.MachineID, meta.SessionID, len(b))
		return
	}
	// A whole list is big for its row count or for a few big rows: say which, with the biggest row's session and the
	// field that makes that row big (its key path only, never a value: sessionlist.BiggestField).
	var row json.RawMessage
	i, session := sessionlist.BiggestRow(meta.Sessions)
	if i >= 0 {
		row = meta.Sessions[i]
	}
	field, fieldBytes := sessionlist.BiggestField(row)
	c.hub.logf("warn: oversized websocket frame type=%q machine_id=%q session_id=%q bytes=%d rows=%d largest_row_bytes=%d largest_row_session_id=%q largest_field=%q largest_field_bytes=%d",
		meta.Type, meta.MachineID, meta.SessionID, len(b), len(meta.Sessions), len(row), session, field, fieldBytes)
}
