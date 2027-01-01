package runtimeowner

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexClaimsOf is what a runtime claims, when its last live connection left (zero while a live connection holds it),
// and the newest connection serial that updated it.
type codexClaimsOf struct {
	claims []codexclaims.Claim
	gone   time.Time
	serial int
}

// hasLiveCodexConnLocked reports whether runtime id still has any live connection. Callers hold b.mu.
func (b *Directory) hasLiveCodexConnLocked(id string) bool {
	for _, o := range b.conns {
		if b.readyMemberLocked(o) && o.ID() == id {
			return true
		}
	}
	return false
}

// SetCodexClaims replaces what h's runtime claims; none: it claims nothing from now on, with no grace.
// A connection already superseded by a newer hello is ignored so a stale hello cannot overwrite newer claims or clear a
// departed claimant's keep timestamp. Returns false when h was ignored.
func (b *Directory) SetCodexClaims(h *Conn, claims []codexclaims.Claim) bool {
	id := h.ID()
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if h.superseded {
		return false
	}
	prev, had := b.codexClaims[id]
	if had && prev.serial > h.serial {
		return false
	}
	for _, o := range b.conns {
		if o != h && !o.superseded && o.serial > h.serial && o.ID() == id {
			return false
		}
	}
	if len(claims) == 0 {
		delete(b.codexClaims, id)
		return true
	}
	if b.codexClaims == nil {
		b.codexClaims = map[string]codexClaimsOf{}
	}
	c := codexClaimsOf{claims: slices.Clone(claims), serial: h.serial}
	if !b.readyMemberLocked(h) && !b.hasLiveCodexConnLocked(id) {
		// h closed while its hello was being answered (remove ran or peer closed first) and no live connection remains:
		// preserve an existing grace timestamp so a dead hello cannot extend or clear it, or start the keep now.
		if had && !prev.gone.IsZero() {
			c.gone = prev.gone
		} else {
			c.gone = b.Clock()
		}
	}
	b.codexClaims[id] = c
	return true
}

// leftCodexClaims notes that runtime id has no live connection any more: its claims stand for codexclaims.Keep. Callers
// hold b.mu.
func (b *Directory) leftCodexClaims(id string) {
	c, ok := b.codexClaims[id]
	if !ok || id == "" {
		return
	}
	if b.hasLiveCodexConnLocked(id) {
		return // another live connection of the same runtime (it reconnected before the old one was gone)
	}
	if c.gone.IsZero() {
		c.gone = b.Clock()
		b.codexClaims[id] = c
	}
}

// HeldCodexClaims is every claim that holds now: those of the connected runtimes, and for codexclaims.Keep those of the
// runtimes that left; ordered by runtime, so the same one is named for an instance two of them claim.
func (b *Directory) HeldCodexClaims() []HeldCodexClaim {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.Clock()
	var out []HeldCodexClaim
	for id, c := range b.codexClaims {
		if !c.gone.IsZero() && now.Sub(c.gone) > codexclaims.Keep {
			delete(b.codexClaims, id)
			continue
		}
		for _, claim := range c.claims {
			out = append(out, HeldCodexClaim{runtime: id, home: claim.Home, endpoint: claim.Endpoint})
		}
	}
	slices.SortStableFunc(out, func(a, b HeldCodexClaim) int { return strings.Compare(a.runtime, b.runtime) })
	return out
}

// AgyConversations is the session each named Antigravity conversation is, as the local runtime answering for the
// session lists it: conversation -> claim; nil when no local runtime session names one. Daemons and the Antigravity
// companion itself are excluded.
func (b *Directory) AgyConversations() map[string]runtimewire.AgyClaim {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[string]runtimewire.AgyClaim
	var used map[string]time.Time
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.daemon == "" && !h.agentTraits.LocalStore && len(h.agyConversations) > 0 {
			for i := range h.sessions {
				s := &h.sessions[i]
				conv := h.agyConversations[s.SessionID]
				if conv == "" || b.owner[s.SessionID] != h {
					continue
				}
				if out == nil {
					out, used = map[string]runtimewire.AgyClaim{}, map[string]time.Time{}
				}
				c := runtimewire.AgyClaim{Session: s.SessionID, Live: s.Status != proto.StatusOffline}
				if p, ok := out[conv]; !ok || RunsAgyBefore(c, s.UpdatedAt, p, used[conv]) {
					out[conv], used[conv] = c, s.UpdatedAt
				}
			}
		}
		h.mu.Unlock()
	}
	return out
}

// RunsAgyBefore: of two sessions naming one Antigravity conversation, a (last used at) is the one it is listed as.
func RunsAgyBefore(a runtimewire.AgyClaim, at time.Time, b runtimewire.AgyClaim, bt time.Time) bool {
	if a.Live != b.Live {
		return a.Live
	}
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return a.Session < b.Session
}

// agyRuntimeColdCallTimeout bounds node -> Antigravity companion calls that may cold-start an agy acp worker.
const agyRuntimeColdCallTimeout = 2 * time.Minute

// leftRows keeps h's rows whose conversation is a Claude transcript here, as
// rows not running, once runtime id has no active connection any more. Not for a
// daemon: its transcripts are not on this machine. Callers hold b.mu.
func (b *Directory) leftRows(h *Conn, id string) {
	if id == "" || h.superseded {
		return
	}
	for _, o := range b.conns {
		if !o.superseded && o.ID() == id {
			return // another active connection of the same runtime lists them
		}
	}
	h.mu.Lock()
	now := b.Clock()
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
func (b *Directory) backAgain(id string) {
	delete(b.away, id)
}

func (b *Directory) NoteCodexHomes(homes ...string) {
	if b == nil || len(homes) == 0 {
		return
	}
	b.codexHomes.NoteAndPruneAbsent(&b.mu, homes, func(now time.Time) bool {
		return !b.holdsThreadLocked(now, runtimereg.AnyCodexThread)
	})
}

func (b *Directory) RetainedCodexHomes() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.codexHomes.RetainedHomes(b.away, b.Clock(), runtimereg.UnlistedKeep)
}

func (b *Directory) HoldsNativeThread(id, thread string) bool {
	return b.HoldsCodexThread(id, thread, "", nil)
}

func (b *Directory) HoldsCodexThread(id, thread, legacy string, homes []string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.holdsThreadLocked(b.Clock(), func(extra []string) (func(string) bool, func(string) bool) {
		return codexhome.ThreadOrOpaqueMatcher(id, thread, legacy, homes, extra)
	})
}

func (b *Directory) holdsThreadLocked(now time.Time, makeMatch func([]string) (func(string) bool, func(string) bool)) bool {
	retained := b.codexHomes.Snapshot()
	mt, mx := makeMatch(retained)
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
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

// CodexThreads is the session each named Codex thread is, as the runtime answering for the session lists it.
func (b *Directory) CodexThreads() map[string]runtimewire.CodexThreadClaim {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[string]runtimewire.CodexThreadClaim
	var used map[string]time.Time
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if len(h.codexThreads) > 0 {
			for i := range h.sessions {
				s := &h.sessions[i]
				t := h.codexThreads[s.SessionID]
				if t == "" || b.owner[s.SessionID] != h {
					continue
				}
				if out == nil {
					out, used = map[string]runtimewire.CodexThreadClaim{}, map[string]time.Time{}
				}
				c := runtimewire.CodexThreadClaim{Session: s.SessionID, Live: s.Status != proto.StatusOffline}
				if p, ok := out[t]; !ok || runtimereg.SelectCodexThread(c.Session, c.Live, s.UpdatedAt, p.Session, p.Live, used[t]) {
					out[t], used[t] = c, s.UpdatedAt
				}
			}
		}
		h.mu.Unlock()
	}
	return out
}

// BackgroundHeldOf is an isolated copy of the background tasks the runtime answering for session id still holds for it.
func (b *Directory) BackgroundHeldOf(id string) (held []string, ok bool) {
	if b == nil || id == "" {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if h == nil || h.superseded {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	held, ok = h.held[id]
	return slices.Clone(held), ok
}

// EarlierOf is an isolated copy of the Claude sessions the conversation of session id ran in before its transcript.
func (b *Directory) EarlierOf(id string) []string {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if h == nil || h.superseded {
		return slices.Clone(runtimereg.AwayEarlier(b.away, id, b.Clock(), runtimereg.UnlistedKeep))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.earlier[id])
}

// setTranscriptsLocked replaces the transcripts this runtime's sessions are in and returns the sessions whose
// transcript changed. Callers hold h.mu.
func (h *Conn) setTranscriptsLocked(m map[string]string) (changed []string) {
	for id, t := range m {
		if h.transcripts[id] != t {
			changed = append(changed, id)
		}
	}
	for id := range h.transcripts {
		if _, ok := m[id]; !ok {
			changed = append(changed, id)
		}
	}
	h.transcripts = m
	return changed
}

// TranscriptOf is the Claude session holding the conversation of session id.
func (b *Directory) TranscriptOf(id string) string {
	if b == nil || id == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if h == nil || h.superseded {
		return runtimereg.AwayTranscript(b.away, id, b.Clock(), runtimereg.UnlistedKeep)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.transcripts[id]
}

// RunsTranscript is h's session whose conversation is Claude session t, as h lists it.
func (h *Conn) RunsTranscript(t string) (s proto.Session, ok bool) {
	if t == "" {
		return proto.Session{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, named := range h.transcripts {
		if named != t {
			continue
		}
		if row, listed := h.rowLocked(id); listed && (!ok || row.UpdatedAt.After(s.UpdatedAt)) {
			s, ok = cloneSession(row), true
		}
	}
	return s, ok
}

// setUnlistedLocked replaces the transcripts runtime id names as its own though it
// does not list them, and says whether they changed. Callers hold b.mu.
func (b *Directory) setUnlistedLocked(id string, m map[string]bool) (changed bool) {
	if id == "" {
		return false
	}
	changed = runtimereg.SetChanged(b.unlisted[id].Set, m)
	if b.unlisted == nil {
		b.unlisted = map[string]runtimereg.Unlisted{}
	}
	b.unlisted[id] = runtimereg.Unlisted{Set: m}
	return changed
}

// leftUnlisted notes that runtime id has no active connection any more: what it named stands for runtimereg.UnlistedKeep.
// Callers hold b.mu.
func (b *Directory) leftUnlisted(id string) {
	u, ok := b.unlisted[id]
	if !ok || id == "" {
		return
	}
	for _, h := range b.conns {
		if !h.superseded && h.ID() == id {
			return // another active connection of the same runtime lists them
		}
	}
	if len(u.Set) == 0 {
		delete(b.unlisted, id)
		return
	}
	if !u.Gone.IsZero() {
		return // already timed from an earlier departure; never extend or resurrect
	}
	u.Gone = b.Clock()
	b.unlisted[id] = u
}

// namesUnlisted: runtime rt names transcript id as a session of its own that it does not list.
// Callers hold b.mu.
func (b *Directory) namesUnlisted(rt, id string) bool {
	u, ok := b.unlisted[rt]
	return ok && runtimereg.Retained(u, id, b.Clock())
}

// UnlistedTranscripts is every transcript a runtime names as a session of its own that it does not list.
func (b *Directory) UnlistedTranscripts() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AllTranscripts(b.unlisted, b.Clock())
}

// SetPools replaces h's pools with its latest report and reports whether the update was accepted.
func (b *Directory) SetPools(h *Conn, pools []runtimereg.PoolReport) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	h.mu.Lock()
	if !h.ready {
		h.mu.Unlock()
		return false
	}
	h.pools = slices.Clone(pools)
	h.mu.Unlock()
	return true
}

// RuntimePools is every connected runtime's last pool report, newest connection first per runtime.
func (b *Directory) RuntimePools() []proto.RuntimePool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	conns := make([]*Conn, 0, len(b.conns))
	for _, h := range b.conns {
		if !h.superseded {
			conns = append(conns, h)
		}
	}
	b.mu.Unlock()
	sort.Slice(conns, func(i, j int) bool { return conns[i].serial > conns[j].serial })
	var out []proto.RuntimePool
	seen := map[string]bool{}
	for _, h := range conns {
		h.mu.Lock()
		pools, runtime, live := slices.Clone(h.pools), h.hello.Runtime, h.ready && !h.updateOnly && h.daemon == ""
		h.mu.Unlock()
		if !live || len(pools) == 0 || runtime == "" || seen[runtime] {
			continue
		}
		seen[runtime] = true
		var launchers []string
		for _, l := range h.LauncherList() {
			launchers = append(launchers, l.Name)
		}
		for _, p := range pools {
			out = append(out, proto.RuntimePool{Runtime: runtime, Name: p.Name, Launchers: slices.Clone(launchers),
				Limit: p.Limit, Busy: p.Busy, Waiting: p.Waiting})
		}
	}
	return out
}
