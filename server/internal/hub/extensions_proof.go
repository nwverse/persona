package hub

import (
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// busProofKey is the key of manager's proofs, of its live bus connection ("" when it has none).
func (h *Hub) busProofKey(manager string) string {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if c := h.bus.current[manager]; c != nil && !c.ended && !c.replaced {
		return c.proofKey
	}
	return ""
}

func (h *Hub) proofSource() httpauth.ProofSource {
	return httpauth.ProofSource{Now: func() time.Time {
		if h.proofNow != nil {
			return h.proofNow()
		}
		return time.Now()
	}, Book: &h.extProofs, Key: h.busProofKey, Connected: func(id string) bool { return h.busConnOf(id) != nil }, Roster: h.rosterHas}
}
