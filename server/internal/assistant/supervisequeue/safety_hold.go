package supervisequeue

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SafetyRefusalNoticeCode is the durable SetupNotified code ensuring the owner is notified at most once per
// safety-refusal hold until a turn completes normally, even across server restarts and repeated Resume clicks.
const SafetyRefusalNoticeCode = "safety_refusal"

// ErrSafetyRefusalHeld is returned by the central automatic-wake gate when an automatic send targets an assistant
// conversation whose latest turn ended in a provider safety refusal.
var ErrSafetyRefusalHeld = errors.New("automatic updates are paused after a provider safety refusal")

type ownerSafetyBypassKey struct{}

// WithOwnerSafetyBypass marks ctx as carrying an owner-originated delivery (card answer, to-do decision, late inline
// answer, owner-answered approval result, quoted owner words, side question, or explicit manual run) that must never
// be held by a provider safety refusal.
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

// ShouldRefundSafetyRelease reports whether a failed send provably did not reach the model/node so a claimed
// one-shot "Resume updates" release credit must be refunded rather than wasted.
func ShouldRefundSafetyRelease(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, apierr.ErrOffline) ||
		callerror.A2ANoDelivery(err) || IsConversationBusy(err) || callerror.Delivered(err) == "none"
}

// SafetyHoldTracker tracks assistant conversations observed at rest after a provider safety refusal and one-shot
// owner-requested "Resume updates" release credits. The hold is derived from the session's recorded turn state
// (safetyrefusal.SessionRefused) so it survives server restarts without a new database table.
//
// Its lock is a leaf: no method calls out while holding it. The zero value is ready to use.
type SafetyHoldTracker struct {
	mu          sync.Mutex
	held        map[string]bool
	releaseOnce map[string]bool
	carryNext   map[string]bool
}

func (h *SafetyHoldTracker) updateLocked(c proto.Session) (entered, left bool) {
	if c.SessionID == "" {
		return false, false
	}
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
			if h.carryNext == nil {
				h.carryNext = map[string]bool{}
			}
			h.carryNext[c.SessionID] = true
			return false, true
		}
	}
	return false, false
}

// Update refreshes the tracked safety-refusal state from session row c.
// entered is true on transition into a hold; left is true when a held conversation settles without a refusal.
func (h *SafetyHoldTracker) Update(c proto.Session) (entered, left bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updateLocked(c)
}

// IsHeld reports whether conv is currently held without an active one-shot release credit.
func (h *SafetyHoldTracker) IsHeld(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[conv] && !h.releaseOnce[conv]
}

// Blocks updates the tracker from c and reports whether automatic deliveries to c are currently blocked.
func (h *SafetyHoldTracker) Blocks(c proto.Session) bool {
	if c.SessionID == "" {
		return safetyrefusal.SessionRefused(c)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.updateLocked(c)
	return safetyrefusal.SessionRefused(c) && !h.releaseOnce[c.SessionID]
}

// Claim updates the tracker from c and atomically claims a pending one-shot release credit when c is refused.
func (h *SafetyHoldTracker) Claim(c proto.Session) (blocked, claimed bool) {
	if c.SessionID == "" {
		return safetyrefusal.SessionRefused(c), false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.updateLocked(c)
	if !safetyrefusal.SessionRefused(c) {
		return false, false
	}
	if h.releaseOnce[c.SessionID] {
		delete(h.releaseOnce, c.SessionID)
		return false, true
	}
	return true, false
}

// AllowOnce grants a single owner-initiated delivery attempt for conv while it is still on a refused turn.
func (h *SafetyHoldTracker) AllowOnce(conv string) {
	if conv == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.releaseOnce == nil {
		h.releaseOnce = map[string]bool{}
	}
	h.releaseOnce[conv] = true
	if h.carryNext == nil {
		h.carryNext = map[string]bool{}
	}
	h.carryNext[conv] = true
}

// Refund restores conv's one-shot release credit when a claimed send failed definitively before reaching the node.
func (h *SafetyHoldTracker) Refund(conv string) {
	if conv == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.held[conv] {
		return
	}
	if h.releaseOnce == nil {
		h.releaseOnce = map[string]bool{}
	}
	h.releaseOnce[conv] = true
	if h.carryNext == nil {
		h.carryNext = map[string]bool{}
	}
	h.carryNext[conv] = true
}

// HasRelease reports whether conv currently has a pending one-shot release credit.
func (h *SafetyHoldTracker) HasRelease(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.releaseOnce[conv]
}

// ArmCarry marks conv so its next drain carries waiting automatic siblings via the existing kept-message path.
func (h *SafetyHoldTracker) ArmCarry(conv string) {
	if conv == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.carryNext == nil {
		h.carryNext = map[string]bool{}
	}
	h.carryNext[conv] = true
}

// ConsumeCarry reports whether conv's next drain should carry waiting siblings, and clears the marker.
func (h *SafetyHoldTracker) ConsumeCarry(conv string) bool {
	if conv == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.carryNext[conv] {
		return false
	}
	delete(h.carryNext, conv)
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
		if h.carryNext == nil {
			h.carryNext = map[string]bool{}
		}
		h.carryNext[conv] = true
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

// ClearSetupNoticeCodes removes code from every id in ids within notified, leaving unrelated codes intact.
func ClearSetupNoticeCodes(notified map[string][]string, ids []string, code string) (map[string][]string, bool) {
	if len(notified) == 0 || len(ids) == 0 || code == "" {
		return notified, false
	}
	cur, changed := notified, false
	for _, conv := range ids {
		if conv == "" || !slices.Contains(cur[conv], code) {
			continue
		}
		if !changed {
			cur = maps.Clone(cur)
			changed = true
		}
		filtered := slices.DeleteFunc(slices.Clone(cur[conv]), func(c string) bool { return c == code })
		if len(filtered) == 0 {
			delete(cur, conv)
		} else {
			cur[conv] = filtered
		}
	}
	if changed && len(cur) == 0 {
		return nil, true
	}
	return cur, changed
}
