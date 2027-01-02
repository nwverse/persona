// Package codexspare reconciles a fresh Codex send with the warm spare it
// adopted and then recycled in the same send, so the cold start that follows
// gets a fresh thread id instead of the never-run spare's id.
//
//persona:layer library
package codexspare

// BeforeColdStart returns the start id and the never-run spare to discard.
// A fresh Codex start cannot reuse an adopted spare after its process stopped.
func BeforeColdStart(resume bool, agent, id string) (start, abandoned string) {
	if !resume && agent == "codex" && id != "" {
		return "", id
	}
	return id, ""
}

// NeedsFinalLock reports whether the send changed conversations at spawn.
func NeedsFinalLock(lockedID, id string) bool { return id != lockedID }
