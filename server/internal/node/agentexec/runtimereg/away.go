package runtimereg

import (
	"errors"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// AwayOf is what a runtime that left still lists: its rows whose conversation
// is a transcript here, as not-running rows, the transcript of each by session
// id, the sessions each ran in before it (earlier_transcripts), and when its
// last connection left.
type awayOf struct {
	// CodexThreads only vetoes stop probes. These IDs must not become away
	// display rows or addresses for the Claude transcript reader.
	CodexThreads map[string]bool
	// CodexHomes snapshots observed/retired non-legacy codex homes at disconnect
	// so retained raw thread IDs stay mappable across hub reconnects and delayed disconnects.
	CodexHomes  []string
	Rows        []proto.Session
	Transcripts map[string]string
	Earlier     map[string][]string
	Gone        time.Time
}

// Away is the node kernel's retained away-runtime record.
type Away = awayOf

// awayRow turns a row of a runtime that left into the not-running row the node
// keeps listing: no work the runtime said it ran, no takeover under way, and
// only read/send controls.
func awayRow(s proto.Session) proto.Session {
	s.Status, s.Queued, s.Background = proto.StatusOffline, nil, nil
	s.SetQueuedInternal(0)
	if s.Hierarchy != nil && len(s.Hierarchy.QueuedUnconfirmed) > 0 {
		h := *s.Hierarchy
		h.QueuedUnconfirmed = nil
		s.Hierarchy = &h
	}
	s.Starting, s.StartError = false, ""
	if p := s.AskingParentSessionID(); p != "" {
		s.SetAskingParentSessionID("")
		s.IsSubagent, s.ParentSessionID = true, p
	}
	if c := s.Capabilities; c != nil {
		cp := *c
		cp.SupervisionPolicy = false
		cp.Fork = false
		cp.Interrupt, cp.Close, cp.Rename, cp.Modes, cp.Model = false, proto.CanModes(false), proto.CanModes(false), proto.CanModes(false), proto.CanModes(false)
		cp.Rewind, cp.RewindCode = proto.CanModes(false), proto.CanModes(false)
		cp.EditInPlace = false
		cp.QueueEdit, cp.QueueSendNow = cp.Close, cp.Close
		s.Capabilities = &cp
	}
	return s
}

// BuildAway collects h's transcript-backed rows into an Away record. daemon
// runtimes have no transcripts on this machine, so they produce nothing.
func BuildAway(daemon string, sessions []proto.Session, transcripts map[string]string, earlier map[string][]string, now time.Time) (Away, bool) {
	var a Away
	if daemon != "" {
		return a, false
	}
	for _, s := range sessions {
		t := transcripts[s.SessionID]
		if t == "" {
			continue
		}
		if a.Transcripts == nil {
			a.Transcripts = map[string]string{}
		}
		a.Rows = append(a.Rows, awayRow(s))
		a.Transcripts[s.SessionID] = t
		if e := earlier[s.SessionID]; e != nil {
			if a.Earlier == nil {
				a.Earlier = map[string][]string{}
			}
			a.Earlier[s.SessionID] = e
		}
	}
	if len(a.Rows) == 0 {
		return a, false
	}
	a.Gone = now
	return a, true
}

// withinRetention reports whether gone is at or before now and within keep.
// Negative elapsed durations (backward wall-clock steps) are treated as expired.
func withinRetention(gone, now time.Time, keep time.Duration) bool {
	elapsed := now.Sub(gone)
	return elapsed >= 0 && elapsed <= keep
}

// activeAwayIDs returns the runtimes that left within keep, id-sorted, without
// mutating away.
func activeAwayIDs(away map[string]Away, now time.Time, keep time.Duration) []string {
	ids := make([]string, 0, len(away))
	for id, a := range away {
		if withinRetention(a.Gone, now, keep) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// awayIDs returns the runtimes that left within keep, id-sorted, and drops
// those past the window.
func awayIDs(away map[string]Away, now time.Time, keep time.Duration) []string {
	ids := make([]string, 0, len(away))
	for id, a := range away {
		if !withinRetention(a.Gone, now, keep) {
			delete(away, id)
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// AppendAway appends the rows of runtimes that left within keep that are not
// owned by any connected runtime, deduplicated by session id.
func AppendAway(dst []proto.Session, away map[string]Away, owned func(string) bool, now time.Time, keep time.Duration) []proto.Session {
	if len(away) == 0 {
		return dst
	}
	var seen map[string]bool
	for _, id := range awayIDs(away, now, keep) {
		for i := range away[id].Rows {
			sid := away[id].Rows[i].SessionID
			if (owned != nil && owned(sid)) || seen[sid] {
				continue
			}
			if seen == nil {
				seen = map[string]bool{}
			}
			seen[sid] = true
			dst = append(dst, away[id].Rows[i])
		}
	}
	return dst
}

// AwayEarlier returns the earlier sessions of id when it is a transcript row
// of a runtime that left within keep, using the same runtime-id order as
// AppendAway.
func AwayEarlier(away map[string]Away, id string, now time.Time, keep time.Duration) []string {
	for _, rtID := range activeAwayIDs(away, now, keep) {
		a := away[rtID]
		if a.Transcripts[id] != "" {
			return a.Earlier[id]
		}
	}
	return nil
}

// AwayTranscript returns the transcript of id when it is a row of a runtime
// that left within keep, "" otherwise, using the same runtime-id order as
// AppendAway.
func AwayTranscript(away map[string]Away, id string, now time.Time, keep time.Duration) string {
	for _, rtID := range activeAwayIDs(away, now, keep) {
		if t := away[rtID].Transcripts[id]; t != "" {
			return t
		}
	}
	return ""
}

// RetainCodexThreads remembers local ownership across a runtime disconnect
// until the runtime republishes its inventory or the normal away window ends.
func RetainCodexThreads(a Away, daemon string, threads map[string]string, now time.Time) Away {
	if daemon == "" && len(threads) > 0 {
		a.CodexThreads = make(map[string]bool, len(threads))
		for _, id := range threads {
			a.CodexThreads[id] = true
		}
		a.Gone = now
	}
	return a
}

// NamesNativeThread checks the reverse mapping, including claims shared by
// multiple runtime rows. Picking a single display owner can hide a live claim.
func NamesNativeThread(id, thread string, claims, transcripts map[string]string) bool {
	return NamesNativeThreadMatch(func(raw string) bool { return raw == thread },
		func(raw string) bool { return raw == id || raw == thread }, claims, transcripts)
}

// NamesNativeThreadMatch checks runtime claims and transcripts with caller-supplied predicates.
func NamesNativeThreadMatch(matchClaim, matchTranscript func(string) bool, claims, transcripts map[string]string) bool {
	if matchClaim != nil {
		for _, raw := range claims {
			if matchClaim(raw) {
				return true
			}
		}
	}
	if matchTranscript != nil {
		for _, raw := range transcripts {
			if matchTranscript(raw) {
				return true
			}
		}
	}
	return false
}

// AwayHoldsThread includes a disconnected runtime until its retention window expires.
func AwayHoldsThread(away map[string]Away, id, thread string, now time.Time, keep time.Duration) bool {
	return AwayHoldsThreadMatch(away, func(raw string) bool { return raw == thread },
		func(raw string) bool { return raw == id || raw == thread }, now, keep)
}

// AwayHoldsThreadMatch checks retained away-runtime Codex threads and transcripts with caller-supplied predicates.
func AwayHoldsThreadMatch(away map[string]Away, matchThread, matchTranscript func(string) bool, now time.Time, keep time.Duration) bool {
	for _, a := range away {
		if !withinRetention(a.Gone, now, keep) {
			continue
		}
		if matchThread != nil {
			for raw := range a.CodexThreads {
				if matchThread(raw) {
					return true
				}
			}
		}
		if NamesNativeThreadMatch(nil, matchTranscript, nil, a.Transcripts) {
			return true
		}
	}
	return false
}

// AnyCodexThread matches any raw codex thread ID (used to detect whether any live or away codex hold exists).
func AnyCodexThread([]string) (func(string) bool, func(string) bool) {
	return func(string) bool { return true }, nil
}

// AwayHoldsThreadMatchWithHomes checks each unexpired away record using matchers built with
// that record's disconnect-time CodexHomes snapshot.
func AwayHoldsThreadMatchWithHomes(away map[string]Away, matchFor func(extraHomes []string) (func(string) bool, func(string) bool), now time.Time, keep time.Duration) bool {
	if matchFor == nil {
		return false
	}
	for _, a := range away {
		if !withinRetention(a.Gone, now, keep) {
			continue
		}
		mt, mx := matchFor(a.CodexHomes)
		if mt != nil {
			for raw := range a.CodexThreads {
				if mt(raw) {
					return true
				}
			}
		}
		if NamesNativeThreadMatch(nil, mx, nil, a.Transcripts) {
			return true
		}
	}
	return false
}

// AwayHasCodexThreads reports whether any unexpired away record holds raw codex thread IDs.
func AwayHasCodexThreads(away map[string]Away, now time.Time, keep time.Duration) bool {
	for _, a := range away {
		if withinRetention(a.Gone, now, keep) && len(a.CodexThreads) > 0 {
			return true
		}
	}
	return false
}

// AwayCodexHomes returns the deduplicated sorted external codex homes snapshotted on unexpired away records.
func AwayCodexHomes(away map[string]Away, now time.Time, keep time.Duration) []string {
	var seen map[string]bool
	var out []string
	for _, a := range away {
		if !withinRetention(a.Gone, now, keep) {
			continue
		}
		for _, h := range a.CodexHomes {
			if h == "" || seen[h] {
				continue
			}
			if seen == nil {
				seen = map[string]bool{}
			}
			seen[h] = true
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

// RetainCodexHomes attaches observed/retired external codex homes to an away record that holds codex threads.
func RetainCodexHomes(a Away, homes []string) Away {
	if len(a.CodexThreads) == 0 || len(homes) == 0 {
		return a
	}
	cp := make([]string, 0, len(homes))
	seen := make(map[string]bool, len(homes))
	for _, h := range homes {
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		cp = append(cp, h)
	}
	sort.Strings(cp)
	a.CodexHomes = cp
	return a
}

// CodexHomeRetention remembers non-legacy codex homes on the resident runtime registry
// so raw runtime thread holds stay mappable across hub reconnects and delayed disconnects.
// Entries are never evicted while any live or unexpired away codex thread hold exists.
type CodexHomeRetention struct {
	homes map[string]time.Time
}

const (
	codexHomeRetentionCap = 512
	codexHomeRetentionTTL = 8 * 24 * time.Hour
)

// Note records non-legacy codex homes and returns stale candidates older than
// codexHomeRetentionTTL above codexHomeRetentionCap when canEvict is true.
// Callers must verify each candidate is absent on disk outside any lock via
// FilterAbsentHomes before calling DropAbsent under lock.
func (r *CodexHomeRetention) Note(homes []string, now time.Time, canEvict bool) []string {
	if r == nil {
		return nil
	}
	for _, h := range homes {
		if h == "" {
			continue
		}
		if r.homes == nil {
			r.homes = map[string]time.Time{}
		}
		r.homes[h] = now
	}
	return r.StaleCandidates(now, canEvict)
}

// StaleCandidates returns retained homes older than codexHomeRetentionTTL above
// codexHomeRetentionCap when canEvict is true, without deleting them.
func (r *CodexHomeRetention) StaleCandidates(now time.Time, canEvict bool) []string {
	if r == nil || !canEvict || len(r.homes) <= codexHomeRetentionCap {
		return nil
	}
	var stale []string
	for h, at := range r.homes {
		if now.Sub(at) > codexHomeRetentionTTL {
			stale = append(stale, h)
		}
	}
	return stale
}

// FilterAbsentHomes returns only those candidate paths confirmed absent on disk (os.ErrNotExist).
// Run this outside locks so still-on-disk homes are never evicted and I/O never blocks lock holders.
func FilterAbsentHomes(candidates []string) []string {
	var gone []string
	for _, h := range candidates {
		if _, err := os.Stat(h); errors.Is(err, os.ErrNotExist) {
			gone = append(gone, h)
		}
	}
	return gone
}

// DropAbsent deletes confirmed-absent homes only when canEvict still holds and each entry
// remains older than codexHomeRetentionTTL.
func (r *CodexHomeRetention) DropAbsent(gone []string, now time.Time, canEvict bool) {
	if r == nil || !canEvict {
		return
	}
	for _, h := range gone {
		if at, ok := r.homes[h]; ok && now.Sub(at) > codexHomeRetentionTTL {
			delete(r.homes, h)
		}
	}
}

// NoteAndPruneAbsent records homes under mu, verifies stale candidates are absent on disk
// outside mu via FilterAbsentHomes, and re-locks mu to drop confirmed-absent entries only
// if canEvict(now) still holds.
func (r *CodexHomeRetention) NoteAndPruneAbsent(mu sync.Locker, homes []string, canEvict func(time.Time) bool) {
	if r == nil || len(homes) == 0 {
		return
	}
	now := time.Now()
	mu.Lock()
	stale := r.Note(homes, now, canEvict(now))
	mu.Unlock()
	if gone := FilterAbsentHomes(stale); len(gone) > 0 {
		now = time.Now()
		mu.Lock()
		r.DropAbsent(gone, now, canEvict(now))
		mu.Unlock()
	}
}

// Snapshot returns the retained non-legacy codex homes in sorted order.
func (r *CodexHomeRetention) Snapshot() []string {
	if r == nil || len(r.homes) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.homes))
	for h := range r.homes {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// RetainedHomes returns retained non-legacy homes merged with any unexpired away-record homes.
func (r *CodexHomeRetention) RetainedHomes(away map[string]Away, now time.Time, keep time.Duration) []string {
	return append(r.Snapshot(), AwayCodexHomes(away, now, keep)...)
}
