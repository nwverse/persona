package logicalhistory

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// receiptItemBackfillStore is the narrow write seam the composition root implements over the guarded DB executor.
// The logical component depends on the seam, not on the concrete store.
type receiptItemBackfillStore interface {
	BackfillReceiptItemID(ctx context.Context, machine, session, clientMsgID, itemID string) error
	MirrorReceiptItemID(ctx context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) error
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

// scheduleReceiptItemBackfill records a node session.echo's transcript line id onto the durable owner receipt. The
// write runs off the node event worker with a bounded timeout derived from the component RunCtx. It is best-effort: a
// failure is logged and never changes event routing, and the read-side digest/time-window matcher still identifies the
// message without an item_id. The line is the physical stem before "#"; the read projection canonicalizes "#<part>"
// and the logical segment prefix, so the bare stem is the right stored value.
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
	// Acquire the instance slot before spawning so a saturated component drops the echo without goroutine growth.
	if s.backfillSlots == nil {
		return
	}
	select {
	case s.backfillSlots <- struct{}{}:
	default:
		return
	}
	runCtx := s.host.RunCtx()
	go func() {
		defer func() { <-s.backfillSlots }()
		ctx, cancel := context.WithTimeout(runCtx, 3*time.Second)
		defer cancel()
		pairs, lc := s.receiptBackfillTargets(ctx, store, machine, p.SessionID)
		physM, physS, segID := machine, p.SessionID, ""
		mirrorToSegment := false
		if lc != nil {
			physM, physS, segID = echoPhysicalPair(lc, machine, p.SessionID)
			mirrorToSegment = physM != lc.MachineID || physS != lc.SessionID
		}
		for _, pair := range pairs {
			// For a later-segment echo the root UPDATE would write the bare seg2 stem onto the root row, which the
			// share loader keys to seg1. The segment mirror CTE below atomically writes the non-matchable sentinel to
			// the root row and the real stem only on the physical pair; skip the plain root update here.
			if mirrorToSegment && segID != "" && pair.machine == lc.MachineID && pair.session == lc.SessionID {
				continue
			}
			if err := backfiller.BackfillReceiptItemID(ctx, pair.machine, pair.session, p.ClientMsgID, p.Line); err != nil {
				s.host.Logf("owner receipt item backfill failed for %s/%s: %v", pair.machine, pair.session, err)
			}
		}
		// App/channel sends are recorded under the logical root. When this echo belongs to a different physical
		// segment pair, atomically lock the root row with a segment sentinel and insert the physical mirror with the
		// verified line stem. Best-effort; the read-side matcher still works.
		if mirrorToSegment && segID != "" {
			if err := backfiller.MirrorReceiptItemID(ctx, lc.MachineID, lc.SessionID, p.ClientMsgID, p.Line, segID, physM, physS); err != nil {
				s.host.Logf("owner receipt segment mirror failed for %s/%s -> %s/%s: %v",
					lc.MachineID, lc.SessionID, physM, physS, err)
			}
		}
	}()
}

// echoPhysicalPair resolves the canonical physical segment pair and its segment id for an echo eventSession. A
// segment machine may be an alias of the event machine; match the session first and prefer an exact machine match.
func echoPhysicalPair(lc *db.LogicalConversation, eventMachine, eventSession string) (string, string, string) {
	aliasMachine, aliasSegID := "", ""
	for _, seg := range lc.Segments {
		if seg.SessionID != eventSession {
			continue
		}
		if seg.MachineID == eventMachine {
			return seg.MachineID, seg.SessionID, seg.ID
		}
		if aliasMachine == "" {
			aliasMachine, aliasSegID = seg.MachineID, seg.ID
		}
	}
	if aliasMachine != "" {
		return aliasMachine, eventSession, aliasSegID
	}
	return eventMachine, eventSession, ""
}

// receiptBackfillTargets lists every (machine, session) pair a receipt for this echo may be stored under: the event's
// physical pair, same-machine aliases, and the logical conversation root and segments merged by the read path. It
// also returns the resolved logical conversation (nil for a non-logical session) so callers can mirror the root bind.
func (s *Component) receiptBackfillTargets(ctx context.Context, store any, machine, session string) ([]receiptPair, *db.LogicalConversation) {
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
	var lc *db.LogicalConversation
	if st, ok := store.(LogicalConversationStore); ok {
		if got, err := s.physicalLogicalConversation(ctx, st, machine, session); err == nil && got != nil {
			lc = got
			add(lc.MachineID, lc.SessionID)
			for _, seg := range lc.Segments {
				add(seg.MachineID, seg.SessionID)
			}
		}
	}
	return pairs, lc
}
