package runtimereg

import "time"

// SelectCodexThread reports whether candidate (session, live, at) should be
// preferred over current (curSession, curLive, curAt) when two runtime rows
// name the same Codex thread: a running (non-offline) session beats an offline
// one, then the most recently updated session wins, then the lexicographically
// lower session ID breaks ties deterministically.
func SelectCodexThread(session string, live bool, at time.Time, curSession string, curLive bool, curAt time.Time) bool {
	if live != curLive {
		return live
	}
	if !at.Equal(curAt) {
		return at.After(curAt)
	}
	return session < curSession
}
