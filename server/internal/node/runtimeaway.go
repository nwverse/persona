package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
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
	a = runtimereg.RetainCodexHomes(runtimereg.RetainCodexThreads(a, h.daemon, h.codexThreads, now), b.codexHomes.Snapshot())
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

func (b *runtimeRegistry) noteCodexHomes(homes ...string) {
	if b == nil || len(homes) == 0 {
		return
	}
	b.codexHomes.NoteAndPruneAbsent(&b.mu, homes, func(now time.Time) bool {
		return !b.holdsThreadLocked(now, runtimereg.AnyCodexThread)
	})
}

func (b *runtimeRegistry) retainedCodexHomes() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.codexHomes.RetainedHomes(b.away, time.Now(), runtimereg.UnlistedKeep)
}

func (b *runtimeRegistry) holdsNativeThread(id, thread string) bool {
	return b.holdsCodexThread(id, thread, "", nil)
}

func (b *runtimeRegistry) holdsCodexThread(id, thread, legacy string, homes []string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.holdsThreadLocked(time.Now(), func(extra []string) (func(string) bool, func(string) bool) {
		return codexhome.ThreadOrOpaqueMatcher(id, thread, legacy, homes, extra)
	})
}

func (b *runtimeRegistry) holdsThreadLocked(now time.Time, makeMatch func([]string) (func(string) bool, func(string) bool)) bool {
	retained := b.codexHomes.Snapshot()
	mt, mx := makeMatch(retained)
	for _, h := range b.conns {
		h.mu.Lock()
		held := runtimereg.NamesNativeThreadMatch(mt, mx, h.codexThreads, h.transcripts)
		h.mu.Unlock()
		if held {
			return true
		}
	}
	return runtimereg.AwayHoldsThreadMatchWithHomes(b.away, func(extra []string) (func(string) bool, func(string) bool) {
		return makeMatch(append(retained[:len(retained):len(retained)], extra...))
	}, now, runtimereg.UnlistedKeep)
}
