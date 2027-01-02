package agentdelivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const compactFailureCap = 128

type draftStore interface {
	PutSystemEventPayload(ctx context.Context, machine, session, id string, payload []byte) error
}

// KeepUnsentText preserves only the caller's words after a confirmed compaction
// refusal. A draft confers no send authority. Never put its contents in an error:
// the same error also appears in the supervisor's bounded park warning.
func KeepUnsentText(ctx context.Context, refusal error, machine, sender, messageID, text string,
	store draftStore, canExpand func(context.Context, string, string) bool) error {
	if callerror.Delivered(refusal) != "none" {
		return refusal
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if store != nil && machine != "" && sender != "" && text != "" && canExpand(ctx, machine, sender) {
		id, _ := textfmt.SummarizeSystemEvent(machine, sender, assistantwire.SystemEvent{
			Key: "unsent:" + messageID, Payload: text, Excerpt: "Unsent message",
		})
		if err := store.PutSystemEventPayload(ctx, machine, sender, id, []byte(text)); err == nil {
			return fmt.Errorf("Message not sent. Recover the original text with expand_event({\"id\":%q}) in this conversation. Reattach any files when retrying. %w", id, refusal)
		}
	}
	return fmt.Errorf("Message not sent. Could not save a recovery copy. Keep the original text for retry. %w", refusal)
}

// LiveSendReceipt describes the node's acknowledgement of a live agent_send.
func LiveSendReceipt(agent, machine string, afterTurn, compacted, queued bool) string {
	switch {
	case afterTurn:
		return fmt.Sprintf("Queued for %s on %s: it is in the middle of a turn and its context is nearly full, so once "+
			"the turn ends it is compacted with its own /compact and then reads the message.", agent, machine)
	case compacted:
		return fmt.Sprintf("Sent to %s on %s after compacting its nearly full context with its own /compact.", agent, machine)
	case queued:
		return fmt.Sprintf("Queued for %s on %s: it is in the middle of a turn and reads the message once what it is doing now ends.", agent, machine)
	default:
		return fmt.Sprintf("Sent to %s on %s.", agent, machine)
	}
}

// ParseCompactDeliveryEvent decodes a node's session.compact_delivery payload.
func ParseCompactDeliveryEvent(params json.RawMessage) (nodeproto.CompactDeliveryEvent, bool) {
	var ev nodeproto.CompactDeliveryEvent
	if json.Unmarshal(params, &ev) != nil || ev.SessionID == "" {
		return nodeproto.CompactDeliveryEvent{}, false
	}
	return ev, true
}

// CompactDeliveryFailureDetail formats a user/supervisor-readable failure detail
// for a failed held compaction/delivery event.
func CompactDeliveryFailureDetail(errText string) string {
	if errText != "" {
		return fmt.Sprintf("Held message compaction/delivery failed: %s", errText)
	}
	return "Held message compaction/delivery failed."
}

// CompactDeliveryFailureKey builds the deduplication signal key for a failed
// compact delivery event.
func CompactDeliveryFailureKey(clientMsgID, sessionID string) string {
	return "compact-delivery-failed:" + cmp.Or(clientMsgID, sessionID)
}

// HandoffSendReceipt formats the agent_send tool receipt for an accepted handoff,
// covering immediate delivery as well as queued and post-turn compaction holds.
func HandoffSendReceipt(handoffID, origin, targetTitle, agentLabel string, queued, compactAfterTurn bool) string {
	if compactAfterTurn {
		return fmt.Sprintf("Handoff %s queued for %s (%s is mid-turn with nearly full context; it will compact after the turn and then deliver to %s).",
			handoffID, origin, agentLabel, targetTitle)
	}
	if queued {
		return fmt.Sprintf("Handoff %s queued for %s (%s is mid-turn and will read it once its current work ends).",
			handoffID, origin, agentLabel)
	}
	return fmt.Sprintf("Handoff %s confirmed for %s. It is waiting for %s to report the result.",
		handoffID, origin, targetTitle)
}

type compactFailureKey struct {
	machine     string
	session     string
	clientMsgID string
}

// CompactDeliveryBook remembers early EventCompactDelivery failures that arrive
// before sendTaskHandoff finishes parking the originating task's handoff ledger.
type CompactDeliveryBook struct {
	mu    sync.Mutex
	order []compactFailureKey
	items map[compactFailureKey]string
}

// Remember records a compact-delivery failure for (machine, session, clientMsgID).
func (b *CompactDeliveryBook) Remember(machine, session, clientMsgID, detail string) {
	if b == nil || clientMsgID == "" {
		return
	}
	key := compactFailureKey{machine: machine, session: session, clientMsgID: clientMsgID}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.items == nil {
		b.items = make(map[compactFailureKey]string)
	}
	if _, exists := b.items[key]; !exists {
		if len(b.order) >= compactFailureCap {
			delete(b.items, b.order[0])
			b.order = b.order[1:]
		}
		b.order = append(b.order, key)
	}
	b.items[key] = detail
}

// Take pops a previously remembered compact-delivery failure, if any.
func (b *CompactDeliveryBook) Take(machine, session, clientMsgID string) (string, bool) {
	if b == nil || clientMsgID == "" {
		return "", false
	}
	key := compactFailureKey{machine: machine, session: session, clientMsgID: clientMsgID}
	b.mu.Lock()
	defer b.mu.Unlock()
	detail, ok := b.items[key]
	if ok {
		delete(b.items, key)
	}
	return detail, ok
}
