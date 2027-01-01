package logicalhistory

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/proto"
)

// receiptItemBackfillStore is the narrow write seam the composition root implements over the guarded DB executor.
// The logical component depends on the seam, not on the concrete store.
type receiptItemBackfillStore interface {
	BackfillReceiptItemID(ctx context.Context, machine, session, clientMsgID, itemID string) error
}

// sessionEchoParams is the subset of the node's transcriptindex.EchoRecord the manager needs for receipt item-id
// backfill. The node sends the line id only once it has matched the send to a transcript line.
type sessionEchoParams struct {
	SessionID   string   `json:"session_id"`
	ClientMsgID string   `json:"client_msg_id"`
	Line        string   `json:"line"`
	In          string   `json:"in"` // EchoInTranscript / EchoInRuntime; a runtime line is not a stable transcript item id
	Parts       []string `json:"parts"`
}

type receiptPair struct {
	machine string
	session string
}

// receiptBackfillSlots bounds concurrent best-effort backfill writes. Each goroutine is itself bounded by the
// three-second statement timeout; a full slot set drops the echo rather than growing unbounded work.
var receiptBackfillSlots = make(chan struct{}, 4)

// scheduleReceiptItemBackfill records a node session.echo's transcript line id onto the durable owner receipt. The
// write runs off the node event worker with a bounded timeout. It is best-effort: a failure is logged and never
// changes event routing, and the read-side digest/time-window matcher still identifies the message without an
// item_id. The line is the physical stem before "#"; the read projection canonicalizes "#<part>" and the logical
// segment prefix, so the bare stem is the right stored value.
func (s *Component) scheduleReceiptItemBackfill(machine string, raw json.RawMessage) {
	var p sessionEchoParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return
	}
	if machine == "" || p.SessionID == "" || p.ClientMsgID == "" || p.Line == "" {
		return
	}
	if strings.HasPrefix(p.ClientMsgID, proto.A2ADeliveryPrefix) ||
		p.ClientMsgID == assistantshare.FirstTurnReceiptKey {
		return
	}
	// A runtime-sourced line id is not the transcript item id the read path carries. When one transcript line
	// holds several sends (Parts), the shared stem cannot identify this send's item uniquely. Both fail closed: the
	// digest/time-window matcher covers them.
	if p.In == "runtime" || len(p.Parts) > 0 {
		return
	}
	if s == nil || s.host == nil {
		return
	}
	store := s.host.Store()
	if store == nil {
		return
	}
	backfiller, ok := store.(receiptItemBackfillStore)
	if !ok || backfiller == nil {
		return
	}
	go func() {
		select {
		case receiptBackfillSlots <- struct{}{}:
		default:
			return
		}
		defer func() { <-receiptBackfillSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, pair := range s.receiptBackfillPairs(ctx, machine, p.SessionID) {
			if err := backfiller.BackfillReceiptItemID(ctx, pair.machine, pair.session, p.ClientMsgID, p.Line); err != nil {
				s.host.Logf("owner receipt item backfill failed for %s/%s: %v", pair.machine, pair.session, err)
			}
		}
	}()
}

// receiptBackfillPairs lists every (machine, session) pair a receipt for this echo may be stored under: the event's
// physical pair, same-machine aliases, and the logical conversation root and segments merged by the read path.
func (s *Component) receiptBackfillPairs(ctx context.Context, machine, session string) []receiptPair {
	seen := map[receiptPair]bool{}
	var pairs []receiptPair
	add := func(m, sid string) {
		if m == "" || sid == "" {
			return
		}
		pair := receiptPair{machine: m, session: sid}
		if seen[pair] {
			return
		}
		seen[pair] = true
		pairs = append(pairs, pair)
	}
	add(machine, session)
	if s.devices != nil {
		for _, alias := range s.devices.PhysicalAliases(machine) {
			add(alias, session)
		}
	}
	if st, ok := s.host.Store().(LogicalConversationStore); ok {
		if lc, err := s.host.LogicalConversation(ctx, st, machine, session); err == nil && lc != nil {
			add(lc.MachineID, lc.SessionID)
			for _, seg := range lc.Segments {
				add(seg.MachineID, seg.SessionID)
			}
		}
	}
	return pairs
}
