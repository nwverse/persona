package supervisequeue

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SafetyRefusalNoticeCode is the durable SetupNotified code used to ensure the owner is notified at most once per
// safety-refusal hold, even across server restarts.
const SafetyRefusalNoticeCode = "safety_refusal"

// ErrSafetyRefusalHeld is returned by the central automatic-wake gate when an automatic send targets a conversation
// whose latest turn ended in a provider safety refusal. Callers keep the message queued without scheduling a timed retry.
var ErrSafetyRefusalHeld = errors.New("automatic updates are paused after a provider safety refusal")

type ownerSafetyBypassKey struct{}

// WithOwnerSafetyBypass marks ctx as carrying an owner-originated delivery (typed message, card answer, to-do decision,
// late inline answer, approval result, quoted owner words, or explicit manual run) that must never be held by a
// provider safety refusal.
func WithOwnerSafetyBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerSafetyBypassKey{}, true)
}

// HasOwnerSafetyBypass reports whether ctx carries an owner-originated safety-hold bypass.
func HasOwnerSafetyBypass(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(ownerSafetyBypassKey{}).(bool)
	return v
}

// IsOwnerRelay reports whether a relay message carries the owner's own words or direct response and must never be held
// by a provider safety refusal: card answers, manual to-do decisions, late inline answers, durable approval/question
// results, verified quoted owner words, and explicit owner Resume updates.
func IsOwnerRelay(tool, from, approvalResultFrom, askAnswerTool string, owner, hasQuote bool) bool {
	if owner || hasQuote {
		return true
	}
	return tool == askAnswerTool && approvalResultFrom != "" && strings.HasPrefix(from, approvalResultFrom)
}

// SafetyHoldTracker tracks conversations currently observed at rest after a provider safety refusal, and one-shot
// owner-requested "Resume updates" release credits. The hold itself is derived from the session's recorded turn error
// (safetyrefusal.SessionRefused) so it survives server restarts without adding a new database table.
//
// Its lock is a leaf: no method calls out while holding it, so it may be used under any other lock. The zero value is
// ready to use.
type SafetyHoldTracker struct {
	mu          sync.Mutex
	held        map[string]bool
	releaseOnce map[string]int
	foldNext    map[string]bool
}

// Observe updates the tracked safety-refusal state from session row c regardless of UI Assistant decoration.
// entered is true on the transition into a safety-refusal hold; left is true when a previously held conversation
// settles at rest without a refusal (normal completion, rewind, context clear, or segment replacement).
func (h *SafetyHoldTracker) Observe(c proto.Session) (entered, left bool) {
	if c.SessionID == "" {
		return false, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if safetyrefusal.SessionRefused(c) {
		if !h.held[c.SessionID] {
			if h.held == nil {
				h.held = map[string]bool{}
			}
			h.held[c.SessionID] = true
			return true, false
		}
		return false, false
	}
	if c.Status != proto.StatusWorking && !c.Starting {
		delete(h.releaseOnce, c.SessionID)
		if h.held[c.SessionID] {
			delete(h.held, c.SessionID)
			if h.foldNext == nil {
				h.foldNext = map[string]bool{}
			}
			h.foldNext[c.SessionID] = true
			return false, true
		}
	}
	return false, false
}

// IsHeld reports whether conv was last observed at rest on a safety refusal and has no active one-shot release credit.
func (h *SafetyHoldTracker) IsHeld(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[conv] && h.releaseOnce[conv] <= 0
}

// Blocks reports whether automatic deliveries to session c must be held right now. It derives the hold directly from
// c's recorded turn state (so restarts hold immediately) while syncing the leaf-locked held set on both refusal and
// settled recovery.
func (h *SafetyHoldTracker) Blocks(c proto.Session) bool {
	if c.SessionID == "" {
		return safetyrefusal.SessionRefused(c)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !safetyrefusal.SessionRefused(c) {
		if c.Status != proto.StatusWorking && !c.Starting {
			delete(h.held, c.SessionID)
			delete(h.releaseOnce, c.SessionID)
		}
		return false
	}
	if h.held == nil {
		h.held = map[string]bool{}
	}
	h.held[c.SessionID] = true
	return h.releaseOnce[c.SessionID] <= 0
}

// ClaimRelease is the atomic check-and-claim used by the single automatic-wake gate.
// When c is refused, it either consumes a pending one-shot release credit (blocked=false, claimed=true) or blocks the
// wake (blocked=true, claimed=false). When c is settled and not refused, it immediately clears the held mark.
func (h *SafetyHoldTracker) ClaimRelease(c proto.Session) (blocked, claimed bool) {
	if c.SessionID == "" {
		return safetyrefusal.SessionRefused(c), false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !safetyrefusal.SessionRefused(c) {
		if c.Status != proto.StatusWorking && !c.Starting {
			delete(h.held, c.SessionID)
			delete(h.releaseOnce, c.SessionID)
		}
		return false, false
	}
	if h.held == nil {
		h.held = map[string]bool{}
	}
	h.held[c.SessionID] = true
	if h.releaseOnce[c.SessionID] > 0 {
		delete(h.releaseOnce, c.SessionID)
		return false, true
	}
	return true, false
}

// ShouldRefundSafetyRelease reports whether a failed send provably did not reach the model/node so a claimed
// one-shot "Resume updates" release credit must be refunded rather than wasted.
func ShouldRefundSafetyRelease(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, apierr.ErrOffline) ||
		callerror.A2ANoDelivery(err) || IsConversationBusy(err) || callerror.Delivered(err) == "none"
}

// RefundRelease restores conv's one-shot release credit when a claimed send failed definitively before reaching the
// node (e.g. offline, busy refusal, or writer lease loss), so an owner's "Resume updates" click is never wasted.
func (h *SafetyHoldTracker) RefundRelease(conv string) {
	if conv == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.held[conv] {
		return
	}
	if h.releaseOnce == nil {
		h.releaseOnce = map[string]int{}
	}
	h.releaseOnce[conv] = 1
	if h.foldNext == nil {
		h.foldNext = map[string]bool{}
	}
	h.foldNext[conv] = true
}

// AllowOnce grants a single owner-initiated delivery attempt for conv while it is still on a refused turn.
// If that single attempt is refused again, no second attempt runs automatically.
func (h *SafetyHoldTracker) AllowOnce(conv string) {
	if conv == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.releaseOnce == nil {
		h.releaseOnce = map[string]int{}
	}
	h.releaseOnce[conv] = 1
	if h.foldNext == nil {
		h.foldNext = map[string]bool{}
	}
	h.foldNext[conv] = true
}

// HasRelease reports whether conv currently has a pending one-shot release credit.
func (h *SafetyHoldTracker) HasRelease(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.releaseOnce[conv] > 0
}

// ConsumeRelease consumes conv's one-shot release credit, returning true if one was available.
func (h *SafetyHoldTracker) ConsumeRelease(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.releaseOnce[conv] <= 0 {
		return false
	}
	delete(h.releaseOnce, conv)
	return true
}

// ConsumeFold reports whether the next drain for conv is releasing a backlog accumulated during a safety-refusal hold,
// and consumes that one-shot marker.
func (h *SafetyHoldTracker) ConsumeFold(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.foldNext[conv] {
		return false
	}
	delete(h.foldNext, conv)
	return true
}

// Clear explicitly clears conv's held and release state (e.g., on rewind, context clear, or segment replacement).
func (h *SafetyHoldTracker) Clear(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	was := h.held[conv]
	delete(h.held, conv)
	delete(h.releaseOnce, conv)
	if was {
		if h.foldNext == nil {
			h.foldNext = map[string]bool{}
		}
		h.foldNext[conv] = true
	}
	return was
}

// HeldConversations returns the sorted IDs of conversations currently observed in a safety-refusal hold.
func (h *SafetyHoldTracker) HeldConversations() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.held) == 0 {
		return nil
	}
	out := make([]string, 0, len(h.held))
	for id := range h.held {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// ObserveSafetyHoldRows updates h from raw node session rows (ignoring UI Assistant flags), returning transitions,
// recovered IDs (including ones that recovered while the server was down), refused IDs with waiting updates, and
// non-main refused conversations whose decision-waiting supervision relays should escalate to main.
func ObserveSafetyHoldRows(h *SafetyHoldTracker, list []proto.Session, mainID, bgID string, waitingCount func(string) int) (enteredAny, leftAny bool, recoveredIDs, notifyIDs, escalateIDs []string) {
	for i := range list {
		c := list[i]
		if c.SessionID == "" {
			continue
		}
		entered, left := h.Observe(c)
		if entered {
			enteredAny = true
		}
		if left {
			leftAny = true
		}
		if safetyrefusal.SessionRefused(c) {
			if waitingCount != nil && waitingCount(c.SessionID) > 0 {
				notifyIDs = append(notifyIDs, c.SessionID)
			}
			if c.SessionID != mainID && c.SessionID != bgID {
				escalateIDs = append(escalateIDs, c.SessionID)
			}
			continue
		}
		if c.Status != proto.StatusWorking && !c.Starting {
			recoveredIDs = append(recoveredIDs, c.SessionID)
		}
	}
	return enteredAny, leftAny, recoveredIDs, notifyIDs, escalateIDs
}

// ClearSetupNoticeCode removes only code from notified[conv], leaving unrelated setup notice codes intact.
func ClearSetupNoticeCode(notified map[string][]string, conv, code string) (map[string][]string, bool) {
	if conv == "" || code == "" || !slices.Contains(notified[conv], code) {
		return notified, false
	}
	next := maps.Clone(notified)
	filtered := slices.DeleteFunc(slices.Clone(next[conv]), func(c string) bool { return c == code })
	if len(filtered) == 0 {
		delete(next, conv)
	} else {
		next[conv] = filtered
	}
	if len(next) == 0 {
		return nil, true
	}
	return next, true
}

// ClearSetupNoticeCodes removes code from every id in ids within notified.
func ClearSetupNoticeCodes(notified map[string][]string, ids []string, code string) (map[string][]string, bool) {
	if len(notified) == 0 || len(ids) == 0 || code == "" {
		return notified, false
	}
	cur, changed := notified, false
	for _, id := range ids {
		if next, ok := ClearSetupNoticeCode(cur, id, code); ok {
			cur, changed = next, true
		}
	}
	return cur, changed
}

// SafetyRefusalHeldNotice builds the localized once-per-hold owner notification when automatic updates are paused.
func SafetyRefusalHeldNotice(lang i18n.Lang, machine, to, name string) assistantwire.Notification {
	return assistantwire.Notification{
		DeviceID:  machine,
		SessionID: to,
		Title:     i18n.T(lang, "assistant-conversations.safety_refusal_hold_title"),
		Body:      i18n.T(lang, "assistant-conversations.safety_refusal_hold_body", i18n.Args{"name": name}),
	}
}

// CollectSafetyCarry selects eligible sibling entries behind queue[0] that fit within laterMax - laterLen so they can
// be moved into the existing Later carry-forward queue without overwriting queue[0] or evicting existing items.
func CollectSafetyCarry[M any](queue []M, laterLen, laterMax int, eligible func(M) bool) (siblings []M, drop []int) {
	room := laterMax - laterLen
	if len(queue) <= 1 || room <= 0 {
		return nil, nil
	}
	for i := 1; i < len(queue) && len(siblings) < room; i++ {
		if eligible(queue[i]) {
			siblings = append(siblings, queue[i])
			drop = append(drop, i)
		}
	}
	return siblings, drop
}

// DropIndices returns a copy of slice with the sorted indices in drop removed.
func DropIndices[M any](items []M, drop []int) []M {
	if len(drop) == 0 {
		return items
	}
	out := make([]M, 0, len(items)-len(drop))
	d := 0
	for i, item := range items {
		if d < len(drop) && drop[d] == i {
			d++
			continue
		}
		out = append(out, item)
	}
	return out
}

// SelectSupervisorEscalations collects untried decision-waiting supervision relays from queues and calls emit(to, msg)
// for each match. When onlyTo is non-empty, only that conversation is scanned; when minAge > 0, entries newer than
// minAge are skipped.
func SelectSupervisorEscalations[M any](
	queues map[string][]M,
	mainID, bgID, onlyTo string,
	now time.Time,
	minAge time.Duration,
	skipConv func(string) bool,
	eligible func(to string, m M) (queuedAt time.Time, ok bool),
	emit func(to string, m M),
) {
	scan := func(to string, q []M) {
		if to == "" || to == mainID || to == bgID || (skipConv != nil && skipConv(to)) {
			return
		}
		for _, m := range q {
			queuedAt, ok := eligible(to, m)
			if !ok {
				continue
			}
			if minAge > 0 && (queuedAt.IsZero() || now.Sub(queuedAt) < minAge) {
				continue
			}
			emit(to, m)
		}
	}
	if onlyTo != "" {
		scan(onlyTo, queues[onlyTo])
		return
	}
	for to, q := range queues {
		scan(to, q)
	}
}
