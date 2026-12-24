// Package safetyhold pauses automatic deliveries into assistant conversations whose latest recorded turn ended in a
// provider safety refusal. The hold is derived from the session's recorded turn state so it survives restarts without a
// dedicated table, keeps owner-originated deliveries unblocked, notifies the owner at most once until a turn completes
// normally, and escalates held non-main leaders up the existing supervision path.
//
//persona:layer library
package safetyhold

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host supplies the narrow root-service capabilities needed by the safety-refusal hold.
type Host interface {
	Tracker() *supervisequeue.SafetyHoldTracker
	IsAssistantRow(machine string, c proto.Session) bool
	RawSession(ctx context.Context, machine, id string) (proto.Session, bool)
	MainAndBackground(ctx context.Context) (mainID, bgID string)
	WaitingCount(ctx context.Context, id string) int
	RecordNotice(ctx context.Context, to, code string) bool
	PushHeldNotice(ctx context.Context, machine, to string, c proto.Session, listed bool)
	OnObserved(ctx context.Context, machine string, entered, left bool, recoveredIDs, escalateIDs []string)
	WakeAfterRelease(ctx context.Context, machine, id string, publish bool)
}

// Component runs the safety-refusal hold's observe, gate, count, notify, and release operations behind Host.
type Component struct {
	host Host
}

// New constructs a safetyhold Component backed by host.
func New(host Host) *Component {
	return &Component{host: host}
}

// Notice builds the localized once-per-hold owner push notification.
func Notice(lang i18n.Lang, machine, to, name string) assistantwire.Notification {
	return assistantwire.Notification{
		DeviceID:  machine,
		SessionID: to,
		Title:     i18n.T(lang, "assistant-conversations.safety_refusal_hold_title"),
		Body:      i18n.T(lang, "assistant-conversations.safety_refusal_hold_body", i18n.Args{"name": name}),
	}
}

// Observe inspects raw node session rows for assistant conversations, updating tracker state, clearing durable owner
// alerts once a turn settles normally, waking waiting work on recovery, alerting once when updates wait, and escalating
// held non-main leaders.
func (c *Component) Observe(ctx context.Context, machine string, list []proto.Session) {
	tracker := c.host.Tracker()
	mainID, bgID := c.host.MainAndBackground(ctx)
	var enteredAny, leftAny bool
	var recoveredIDs, notifyIDs, escalateIDs []string
	for i := range list {
		row := list[i]
		if row.SessionID == "" || !c.host.IsAssistantRow(machine, row) {
			continue
		}
		entered, left := tracker.Update(row)
		enteredAny = enteredAny || entered
		leftAny = leftAny || left
		if safetyrefusal.SessionRefused(row) {
			if c.WaitingCount(ctx, row.SessionID) > 0 {
				notifyIDs = append(notifyIDs, row.SessionID)
			}
			if row.SessionID != mainID && row.SessionID != bgID {
				escalateIDs = append(escalateIDs, row.SessionID)
			}
			continue
		}
		if row.Status != proto.StatusWorking && !row.Starting {
			recoveredIDs = append(recoveredIDs, row.SessionID)
		}
	}
	for _, id := range notifyIDs {
		c.Notify(ctx, machine, id)
	}
	c.host.OnObserved(ctx, machine, enteredAny, leftAny, recoveredIDs, escalateIDs)
}

// Gate is the central automatic-wake check before side effects or node writes. Owner-marked deliveries and ordinary
// non-assistant Agents are never held. When a refused assistant conversation has a pending one-shot Resume credit,
// Gate claims it atomically and returns claimed=true.
func (c *Component) Gate(ctx context.Context, machine, id string, params map[string]any) (blocked, claimed bool) {
	if id == "" || supervisequeue.HasOwnerSafetyBypass(ctx) {
		return false, false
	}
	if params != nil {
		if src, ok := params["message_source"].(*proto.MessageSource); ok && src != nil && src.OwnerQuoted {
			return false, false
		}
	}
	sess, ok := c.host.RawSession(ctx, machine, id)
	if !ok || !c.host.IsAssistantRow(machine, sess) {
		return false, false
	}
	blocked, claimed = c.host.Tracker().Claim(sess)
	if blocked {
		c.Notify(ctx, machine, id)
	}
	return blocked, claimed
}

// HeldRow reports whether assistant conversation row sess is currently blocked by a safety-refusal hold, notifying the
// owner once when notify is true. Ordinary non-assistant Agents always return false.
func (c *Component) HeldRow(ctx context.Context, machine string, sess proto.Session, notify bool) bool {
	if !c.host.IsAssistantRow(machine, sess) {
		return false
	}
	if !c.host.Tracker().Blocks(sess) {
		return false
	}
	if notify {
		c.Notify(ctx, machine, sess.SessionID)
	}
	return true
}

// WaitingCount reports how many queued relays, kept quiet items, and currently due scheduled runs wait for id.
func (c *Component) WaitingCount(ctx context.Context, id string) int {
	if id == "" {
		return 0
	}
	return c.host.WaitingCount(ctx, id)
}

// Notify alerts the owner at most once per safety-refusal hold until a turn completes normally.
func (c *Component) Notify(ctx context.Context, machine, id string) {
	if id == "" || !c.host.RecordNotice(ctx, id, supervisequeue.SafetyRefusalNoticeCode) {
		return
	}
	row, listed := c.host.RawSession(ctx, machine, id)
	c.host.PushHeldNotice(ctx, machine, id, row, listed)
}

// Release clears the in-memory hold on rewind, context clear, or segment switch without clearing the durable
// once-per-hold notice mark (which clears when a settled non-refused row is observed).
func (c *Component) Release(ctx context.Context, machine, id string) {
	if id == "" {
		return
	}
	was := c.host.Tracker().Clear(id)
	c.host.WakeAfterRelease(ctx, machine, id, was)
}

// ApprovalOwnerAnswered reports whether an approval/question journal status came from the owner's own answer
// (as opposed to system expiry, restart cancellation, or failure).
func ApprovalOwnerAnswered(status string) bool {
	switch status {
	case "approved", "denied", "resolved", "answered", "covered":
		return true
	default:
		return false
	}
}

type safetyCarryKey struct{}

// WithSafetyCarry marks ctx so the existing kept-message path also carries eligible queued siblings behind the head
// without mutating the queue before the send is accepted.
func WithSafetyCarry(ctx context.Context) context.Context {
	return context.WithValue(ctx, safetyCarryKey{}, true)
}

// HasSafetyCarry reports whether ctx asks the kept-message path to carry eligible queued siblings.
func HasSafetyCarry(ctx context.Context) bool {
	v, _ := ctx.Value(safetyCarryKey{}).(bool)
	return v
}

// CollectCarryQueued selects up to laterMax-laterLen eligible siblings behind q[0] without mutating q.
func CollectCarryQueued[M any](q []M, laterLen, laterMax int, eligible func(M) bool) []M {
	room := laterMax - laterLen
	if len(q) <= 1 || room <= 0 {
		return nil
	}
	var out []M
	for i := 1; i < len(q) && len(out) < room; i++ {
		if eligible(q[i]) {
			out = append(out, q[i])
		}
	}
	return out
}

// DropCarriedQueueTail returns q with q[0] preserved and each carried sibling in items removed once from q[1:].
func DropCarriedQueueTail[M any](q, items []M, same func(M, M) bool) ([]M, bool) {
	if len(q) <= 1 || len(items) == 0 {
		return q, false
	}
	used := make([]bool, len(items))
	kept := make([]M, 1, len(q))
	kept[0] = q[0]
	for _, m := range q[1:] {
		matched := false
		for j, it := range items {
			if !used[j] && same(m, it) {
				used[j] = true
				matched = true
				break
			}
		}
		if !matched {
			kept = append(kept, m)
		}
	}
	return kept, len(kept) != len(q)
}

// CountWaitingRelays sums kept items plus weighted non-withdrawn queued messages.
func CountWaitingRelays[M any](q []M, laterLen int, weight func(M) int) int {
	n := laterLen
	for _, m := range q {
		n += weight(m)
	}
	return n
}
