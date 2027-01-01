// Package codexspare reconciles a fresh Codex send with the warm spare it
// adopted and then recycled in the same send, so the cold start that follows
// gets a fresh thread id instead of the never-run spare's id.
//
//persona:layer library
package codexspare

// Port is the node primitive the reconciliation needs. The node keeps the
// session-state tables and the per-conversation lifecycle lock; this package
// decides which id a fresh Codex cold start may use and whether the lock owner
// must acquire a final lock for a new conversation id.
type Port interface {
	// AbandonFreshStart removes the pre-written session state and the
	// thread-path and mode entries for a fresh Codex id that never ran a turn.
	AbandonFreshStart(id string)
}

// BeforeColdStart returns the id a fresh Codex cold start must run under. A
// fresh send that still holds a never-run id from a recycled adopted spare
// must drop that id: spawnAssistantAppServer refuses a non-empty id on a fresh
// Codex start. The caller has already stopped the spare's process.
func BeforeColdStart(p Port, resume bool, agent, id string) string {
	if !resume && agent == "codex" && id != "" {
		p.AbandonFreshStart(id)
		return ""
	}
	return id
}

// FinalLockTarget decides whether the node must acquire an additional
// lifecycle lock after the cold start. The send already holds lockedID's lock
// from before the cold start; when the conversation moved to a different id,
// it returns (id, true) so the lock owner takes id's lock for the remainder of
// the send.
func FinalLockTarget(lockedID, id string) (string, bool) {
	if id == lockedID {
		return "", false
	}
	return id, true
}
