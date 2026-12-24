package supervisequeue

import (
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// SafetyRefusalNoticeCode is the durable SetupNotified code used to ensure the owner is notified at most once per
// safety-refusal hold, even across server restarts.
const SafetyRefusalNoticeCode = "safety_refusal"

// ErrSafetyRefusalHeld is returned by direct-relay guards when an automatic send targets a conversation whose latest
// turn ended in a provider safety refusal. Callers keep the message queued without scheduling a timed retry.
var ErrSafetyRefusalHeld = errors.New("automatic updates are paused after a provider safety refusal")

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

// Observe updates the tracked safety-refusal state from session row c.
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
// c's recorded turn state (so restarts hold immediately) while syncing the leaf-locked held set for escalation checks.
func (h *SafetyHoldTracker) Blocks(c proto.Session) bool {
	if !safetyrefusal.SessionRefused(c) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.SessionID != "" {
		if h.held == nil {
			h.held = map[string]bool{}
		}
		h.held[c.SessionID] = true
	}
	return h.releaseOnce[c.SessionID] <= 0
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

// SafetyRefusalHeldNotice builds the localized once-per-hold owner notification when automatic updates are paused.
func SafetyRefusalHeldNotice(lang i18n.Lang, machine, to, name string) assistantwire.Notification {
	return assistantwire.Notification{
		DeviceID:  machine,
		SessionID: to,
		Title:     i18n.T(lang, "assistant-conversations.safety_refusal_hold_title"),
		Body:      i18n.T(lang, "assistant-conversations.safety_refusal_hold_body", i18n.Args{"name": name}),
	}
}

// FoldableBacklogIndices returns the indices (starting at 1) of sibling queue items behind head that can be folded into
// a single digest alongside head without disturbing tried, withdrawn, permission-card, or handover-tracked entries.
func FoldableBacklogIndices[M any](queue []M, eligible func(M) bool) []int {
	if len(queue) <= 1 {
		return nil
	}
	var idx []int
	for i := 1; i < len(queue); i++ {
		if eligible(queue[i]) {
			idx = append(idx, i)
		}
	}
	return idx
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
