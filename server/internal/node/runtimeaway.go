package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime that left keeps listing transcript-backed conversations as
// not-running rows. The registry also retains Codex ownership for stop
// probes without adding those threads to the displayed inventory.

// leftRows keeps h's rows whose conversation is a Claude transcript here, as
// rows not running, once runtime id has no connection any more. Not for a
// daemon: its transcripts are not on this machine. Callers hold b.mu.
func (b *runtimeRegistry) leftRows(h *runtimeConn, id string) {
	if id == "" {
		return
	}
	for _, o := range b.conns {
		if o.id() == id {
			return // another connection of the same runtime (it reconnected before the old one was gone) lists them
		}
	}
	h.mu.Lock()
	now := time.Now()
	a, ok := runtimereg.BuildAway(h.daemon, h.sessions, h.transcripts, h.earlier, now)
	a = runtimereg.RetainCodexThreads(a, h.daemon, h.codexThreads, now)
	h.mu.Unlock()
	if !ok && len(a.CodexThreads) == 0 {
		delete(b.away, id)
		return
	}
	if b.away == nil {
		b.away = map[string]runtimereg.Away{}
	}
	b.away[id] = a
}

// backAgain drops what runtime id kept listing while it was away: its list, now
// that it is back, says what it has. Callers hold b.mu.
func (b *runtimeRegistry) backAgain(id string) {
	delete(b.away, id)
}

// appendAway appends the rows of the runtimes that left within the retention window that no
// connection lists, each id once. Callers hold b.mu.
func (b *runtimeRegistry) appendAway(dst []proto.Session) []proto.Session {
	return runtimereg.AppendAway(dst, b.away, func(sid string) bool { return b.owner[sid] != nil }, time.Now(), runtimereg.UnlistedKeep)
}

// awayEarlier is the earlier sessions of session id when it is a row of a
// runtime that left (appendAway), nil for any other. Callers hold b.mu.
func (b *runtimeRegistry) awayEarlier(id string) []string {
	return runtimereg.AwayEarlier(b.away, id, time.Now(), runtimereg.UnlistedKeep)
}

// awayTranscript is the transcript of session id when it is a row of a runtime
// that left (appendAway), "" for any other. Callers hold b.mu.
func (b *runtimeRegistry) awayTranscript(id string) string {
	return runtimereg.AwayTranscript(b.away, id, time.Now(), runtimereg.UnlistedKeep)
}

func (b *runtimeRegistry) holdsNativeThread(id, thread string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		h.mu.Lock()
		held := runtimereg.NamesNativeThread(id, thread, h.codexThreads, h.transcripts)
		h.mu.Unlock()
		if held {
			return true
		}
	}
	return runtimereg.AwayHoldsThread(b.away, id, thread, time.Now(), runtimereg.UnlistedKeep)
}
