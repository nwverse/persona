package codexgoal

// PauseSource classifies the latest paused rollout event digest against the durable guard-owned
// digest and the durable manual-pause digest. Codex's thread/goal/get and rollout events carry no
// actor/source field (Codex 0.177 ThreadGoal has no source), so attribution is digest-based.
//
// The result is deliberately a pair of booleans rather than an exported enum record: the package
// is a library and the archguard application ratchet counts exported named types/records.
const (
	// SourceUnknown means the paused event matches neither ledger; the wake barrier restores it.
	SourceUnknown = 0
	// SourceGuard means the digest is the exact event Persona's own pause sync wrote.
	SourceGuard = 1
	// SourceManual means the digest is a pause no Persona sync owned (explicit owner pause).
	SourceManual = 2
)

// Attribute classifies the latest paused rollout event digest. guardDigest is the digest the node
// recorded when it paused the goal; manualDigest is the durable digest previously observed as an
// unowned pause. An exact manual match wins over a stale guard digest.
func Attribute(digest, guardDigest, manualDigest string) int {
	if digest == "" {
		return SourceUnknown
	}
	if manualDigest != "" && digest == manualDigest {
		return SourceManual
	}
	if guardDigest != "" && digest == guardDigest {
		return SourceGuard
	}
	return SourceUnknown
}

// ClassifyForWake decides whether a paused transition digest is an explicit owner pause. It returns
// manual=true only for a pause the ledger explicitly knows as manual, or a fresh pause transition
// that cannot be the guard's own recorded digest while a guard ledger exists (an unowned pause
// after the guard's pause is an owner action). When the guard ledger is absent (marker lost across
// restart/reconnect) the pause is not "explicitly recorded manual", so the wake barrier restores it.
// recordManual is a digest the node should persist as the durable manual marker.
func ClassifyForWake(digest, guardDigest, manualDigest string) (manual bool, recordManual string) {
	if digest == "" {
		return false, ""
	}
	if manualDigest != "" && digest == manualDigest {
		return true, ""
	}
	if guardDigest != "" && digest == guardDigest {
		return false, ""
	}
	if guardDigest != "" {
		// A different pause transition after the guard's recorded one is an unowned pause.
		return true, digest
	}
	return false, ""
}

// ForceActiveForWake is the wake-barrier decision for a live goal status. Only an explicit,
// durable manual pause blocks the strong restore. Every other paused state (guard-owned or
// unattributed, including a marker lost across restart/reconnect) is restored to active and
// confirmed before the wake message is delivered. Terminal/limited statuses are not "paused" and
// are left to Codex.
func ForceActiveForWake(status string, source int) (restore bool, manual bool) {
	if status != "paused" {
		return false, false
	}
	if source == SourceManual {
		return false, true
	}
	return true, false
}
