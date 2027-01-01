package gates

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// RequestGateKey is the queue key a request's prerequisite gate waits under.
const RequestGateKey = "request_prerequisites"

// RequestGateReady is the queue reason once prerequisites pass but the claim has not been taken yet; it describes the
// state without claiming the owner clicked Start, so it is accurate for both the owner-started and automatic paths.
const RequestGateReady = "assistant-tasks.request_ready"

// RequestGateReason localizes the queue reason for a request gate. With blockers it names them; with none the plan is
// released and the queue keeps the ready-to-launch notice.
func RequestGateReason(lang i18n.Lang, blockers []string) string {
	if len(blockers) > 0 {
		return i18n.T(lang, "assistant-tasks.request_waiting", i18n.Args{"pieces": strings.Join(blockers, ", ")})
	}
	return i18n.T(lang, RequestGateReady)
}

// RequestBlockers reports the blocker ids for a gated piece from already-resolved parent and piece state. It returns
// no blockers when the piece belongs to the gate and has no ids, the gate id when the parent or piece shape is invalid,
// and every id whose prerequisite is not accepted otherwise. The accepted callback reports a resolved dependency.
func RequestBlockers(gateID string, parentExists, parentCancelled, parentIsRoot, pieceExists, pieceBelongs bool,
	ids []string, accepted func(depID string) bool) []string {
	if pieceExists && pieceBelongs && len(ids) == 0 {
		return nil
	}
	if !parentExists || parentCancelled || !parentIsRoot || !pieceExists || !pieceBelongs {
		return []string{gateID}
	}
	var blockers []string
	for _, id := range ids {
		if accepted == nil || !accepted(id) {
			blockers = append(blockers, id)
		}
	}
	return slices.Clone(blockers)
}
