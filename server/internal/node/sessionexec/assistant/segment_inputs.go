package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// RecordSegmentInput records a positively accepted logical client_msg_id on
// sessionID so assistant.segment.input can reconcile a lost RPC reply without
// tagging relay or internal transcript items as owner messages.
func (s *Sessions) RecordSegmentInput(rows *record.Store, sessionID, clientMsgID string) {
	if sessionID == "" || clientMsgID == "" {
		return
	}
	s.Segments().Record(sessionID, clientMsgID)
	if rows != nil {
		rows.RememberSegmentInput(sessionID, clientMsgID)
	}
}

func (s *Sessions) SegmentInputAccepted(rows *record.Store, sessionID, clientMsgID string) bool {
	if sessionID == "" || clientMsgID == "" {
		return false
	}
	if s.Segments().Accepted(sessionID, clientMsgID) {
		return true
	}
	if rows != nil {
		if st, ok := rows.Get(sessionID); ok && slices.Contains(st.SegmentInputs(), clientMsgID) {
			return true
		}
	}
	return false
}

// FlushSegmentInputs folds receipts accepted before state.load completed into
// loaded session records so they are persisted via state.put.
func (s *Sessions) FlushSegmentInputs(rows *record.Store) {
	if rows == nil {
		return
	}
	pending := s.Segments().Snapshot()
	for sid, ids := range pending {
		rows.MergeSegmentInputs(sid, ids)
	}
}

// BeginInput gives held inputs precedence even when a rewind took back a
// message while this sender was waiting in the execution queue.
func (s *Sessions) BeginInput(ctx context.Context, rows *record.Store, id string, admission sessionexec.Admission, replay func(context.Context, string) error) (func(), error) {
	x := s.Execution()
	ahead := func() []assistantwire.RewindHeld {
		if HeldID(ctx) != "" || x.LosesRewinds() {
			return nil
		}
		st, _ := rows.Get(id)
		if st.SegmentRetired() {
			return nil
		}
		return st.RewindHeld()
	}
	return BeginBehindHeld(func() bool { _, waits := record.NextHeld(ahead()); return waits }, func() error {
		if len(ahead()) == 0 {
			return nil
		}
		return replay(ctx, id)
	}, func() (func(), error) { return x.Begin(ctx, id, admission, nil) }, i18n.From(ctx))
}

// HeldDelivery admits one saved input using the connection's current execution policy.
type HeldDelivery interface {
	AssistantLog(string, ...any)
	DeliverHeld(context.Context, string, assistantwire.RewindHeld) error
}

// ReplayHeld uses the same input queues across reconnects. A previous node
// may have written the input but gone away before it recorded acceptance.
func (s *Sessions) ReplayHeld(ctx, conn context.Context, rows *record.Store, peer *rpc.Peer, id string,
	path func(string) string, delivery HeldDelivery) error {
	if st, _ := rows.Get(id); len(st.RewindHeld()) == 0 || HeldID(ctx) != "" {
		return nil
	}
	return RunHeld(ctx, conn, rows, peer, s.Execution(), id, delivery.AssistantLog, func(ctx context.Context, m assistantwire.RewindHeld) error {
		if transcript.WasSent(path(id), string(m.ID)) {
			rows.AcceptInput(id, -1, true, m.ID)
			return nil
		}
		return delivery.DeliverHeld(ctx, id, m)
	})
}
