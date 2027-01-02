package gates

import "github.com/nwverse/persona/server/internal/i18n"

// OwnerStartHardGate reports whether a plan must wait for the owner's Start card. Each argument is one term of the
// plan-level predicate: an outbound confirmation, a continuation owner step, a standing authorization revoked for a
// target directory, a writable scope whose turn provenance is unknown, a task that needs an owner continuation, or one
// that reads for an untrusted source on an Agent that cannot start in plan.
// A request gate is not itself an owner-Start reason: gated tasks wait in their own queue and start once prerequisites
// pass; continuation owner steps still gate.
func OwnerStartHardGate(confirmOutbound, ownerStep, standingRevoked, writableUnknownTurn, continuationOwnerStep, untrustedReader bool) bool {
	return confirmOutbound || ownerStep || standingRevoked ||
		writableUnknownTurn || continuationOwnerStep || untrustedReader
}

// RequestGateStartAllowed reports whether a gated request may start without the owner's Start. The owner's POST and an
// internal automatic admission are both covered; a bare start with neither is not covered and still needs the owner.
func RequestGateStartAllowed(ownerStarts, automaticAdmitted bool) bool {
	return ownerStarts || automaticAdmitted
}

const (
	// RequestClaimReasonUnconfirmed is the queue reason for a claim on an owner-started plan.
	RequestClaimReasonUnconfirmed = "assistant-tasks.request_unconfirmed"
	// RequestClaimReasonAutoStarting is the queue reason for a claim on an automatically admitted plan.
	RequestClaimReasonAutoStarting = "assistant-tasks.request_auto_starting"
)

// RequestClaimReason localizes the queue reason set when a gated start is claimed: owner-started plans keep the
// owner-confirmation wording; automatically admitted plans announce the automatic start.
func RequestClaimReason(lang i18n.Lang, ownerStarted bool) string {
	if ownerStarted {
		return i18n.T(lang, RequestClaimReasonUnconfirmed)
	}
	return i18n.T(lang, RequestClaimReasonAutoStarting)
}
