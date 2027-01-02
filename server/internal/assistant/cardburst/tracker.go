package cardburst

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultWindow is the sliding window over which repeated similar cards are counted.
	DefaultWindow = 5 * time.Minute
	// DefaultCooldown is how long a burst pattern stays in its noticed/cooldown cycle before resetting.
	DefaultCooldown = 3 * time.Minute
	// DefaultCoalesceAt is the hit count within the window at which redundant notifications and
	// supervisor wakes are coalesced while keeping the card visible in apps.
	DefaultCoalesceAt = 3
	// DefaultNoticeAt is the hit count within the window at which the supervisor is notified once per cycle.
	DefaultNoticeAt = 6
	// DefaultMaxBuckets bounds in-memory burst state across long-running hub processes.
	DefaultMaxBuckets = 512
	// DefaultMaxTrackedIDs bounds per-interaction verdict entries kept for notification suppression
	// and idempotent Observe calls (including inline fail-closed hook-wait IDs).
	DefaultMaxTrackedIDs = 2048
)

type bucketKey struct {
	scope       string
	fingerprint string
}

type bucket struct {
	label        string
	latestSample string
	hits         []time.Time
	openUntil    time.Time
	totalInCycle int
	suppressed   int
	lastSeen     time.Time
}

// Verdict is the immutable decision returned by Tracker.Observe for one interaction.
// It carries no exported fields; callers inspect it through its methods.
type Verdict struct {
	tracked           bool
	coalesced         bool
	noticeOpen        bool
	justNoticed       bool
	scope             string
	fingerprint       string
	label             string
	sample            string
	count             int
	suppressed        int
	window            time.Duration
	cooldownRemaining time.Duration
}

// AllowNormal reports whether the card should be announced and routed without burst suppression.
func (v Verdict) AllowNormal() bool { return !v.coalesced }

// Coalesced reports whether redundant user pushes and supervisor wakes should be suppressed while
// keeping the card visible for manual review (never auto-allowed).
func (v Verdict) Coalesced() bool { return v.coalesced }

// NoticeOpen reports whether the burst threshold cycle is open for this pattern: similar cards are merged
// and duplicate alerts folded while the supervisor has been notified once.
func (v Verdict) NoticeOpen() bool { return v.noticeOpen }

// JustNoticed reports whether this exact observation crossed the notice threshold (true at most once per
// cycle), so callers relay the supervisor notification a single time instead of for every duplicate.
func (v Verdict) JustNoticed() bool { return v.justNoticed }

// SuppressNotification reports whether individual phone pushes, channel alerts, and repeated
// supervisor wakes should be suppressed for this card.
func (v Verdict) SuppressNotification() bool { return v.coalesced }

// CooldownRemaining is how long the notice cycle stays open.
func (v Verdict) CooldownRemaining() time.Duration { return v.cooldownRemaining }

// Scope is the canonical task or session scope key.
func (v Verdict) Scope() string { return v.scope }

// Fingerprint is the normalized risk-preserving pattern fingerprint.
func (v Verdict) Fingerprint() string { return v.fingerprint }

// Label is the concise human-readable pattern description.
func (v Verdict) Label() string { return v.label }

// Sample is a bounded single-line snippet of the latest triggering request.
func (v Verdict) Sample() string { return v.sample }

// Count is the total number of matching requests seen in the current burst or open breaker cycle.
func (v Verdict) Count() int { return v.count }

// Suppressed is how many matching requests have been coalesced (duplicate pushes/relays folded) in this cycle.
func (v Verdict) Suppressed() int { return v.suppressed }

// CoalesceNote returns a concise suffix describing the coalesced burst for display on the card.
func (v Verdict) CoalesceNote() string {
	if !v.Coalesced() {
		return ""
	}
	return fmt.Sprintf("[similar request repeated %dx within %s; duplicate alerts coalesced]", v.count, formatShortDuration(v.window))
}

func formatShortDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	if d >= time.Minute {
		mins := d / time.Minute
		secs := (d % time.Minute) / time.Second
		if secs == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm%ds", mins, secs)
	}
	return fmt.Sprintf("%ds", max(int(d/time.Second), 1))
}

type trackedID struct {
	key     bucketKey
	verdict Verdict
	seenAt  time.Time
}

// Tracker maintains bounded in-memory sliding-window burst counts and short-window coalescing/notice
// cooldowns per (scope, normalized pattern). It never denies a card. It is safe for concurrent use.
type Tracker struct {
	mu            sync.Mutex
	window        time.Duration
	cooldown      time.Duration
	coalesceAt    int
	noticeAt      int
	maxBuckets    int
	maxTrackedIDs int
	now           func() time.Time
	buckets       map[bucketKey]*bucket
	byID          map[string]trackedID
}

// New creates a Tracker with default burst thresholds and wall-clock time.
func New() *Tracker {
	return NewWith(DefaultWindow, DefaultCooldown, DefaultCoalesceAt, DefaultNoticeAt, time.Now)
}

// NewWith creates a Tracker with explicit thresholds and clock (intended for tests or custom tuning).
// Non-positive values fall back to safe defaults; noticeAt is always kept >= coalesceAt.
func NewWith(window, cooldown time.Duration, coalesceAt, noticeAt int, now func() time.Time) *Tracker {
	if window <= 0 {
		window = DefaultWindow
	}
	if cooldown <= 0 {
		cooldown = DefaultCooldown
	}
	if coalesceAt <= 1 {
		coalesceAt = DefaultCoalesceAt
	}
	if noticeAt <= coalesceAt {
		noticeAt = max(DefaultNoticeAt, coalesceAt+1)
	}
	if now == nil {
		now = time.Now
	}
	return &Tracker{
		window:        window,
		cooldown:      cooldown,
		coalesceAt:    coalesceAt,
		noticeAt:      noticeAt,
		maxBuckets:    DefaultMaxBuckets,
		maxTrackedIDs: DefaultMaxTrackedIDs,
		now:           now,
		buckets:       map[bucketKey]*bucket{},
		byID:          map[string]trackedID{},
	}
}

// Observe records a newly arriving interaction in scope and returns its coalescing/notice verdict.
// Observing the exact same interaction ID a second time is idempotent and returns its stored verdict
// without double-counting (so resumable reconnects and multi-stage announce hooks never inflate counts).
func (t *Tracker) Observe(scope string, ix proto.Interaction) Verdict {
	if t == nil || strings.TrimSpace(scope) == "" || !Eligible(ix) {
		return Verdict{}
	}
	fp, label, sample := Pattern(ix)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureMapsLocked()
	if ix.ID != "" {
		if existing, ok := t.byID[ix.ID]; ok {
			return existing.verdict
		}
	}
	now := t.now()
	t.pruneExpiredLocked(now)
	key := bucketKey{scope: scope, fingerprint: fp}
	b := t.buckets[key]
	if b == nil {
		if len(t.buckets) >= t.maxBuckets {
			t.evictOldestLocked()
		}
		b = &bucket{}
		t.buckets[key] = b
	}
	b.label = label
	b.latestSample = sample
	b.lastSeen = now

	// A previous notice cycle expired: reset its counts before counting this fresh request.
	if !b.openUntil.IsZero() && !now.Before(b.openUntil) {
		b.openUntil = time.Time{}
		b.hits = nil
		b.totalInCycle = 0
		b.suppressed = 0
	}
	if !b.openUntil.IsZero() && b.openUntil.Sub(now) > t.cooldown {
		b.openUntil = now.Add(t.cooldown)
	}

	// Notice cycle already open: the card is still displayed and merged; no second supervisor wake.
	if !b.openUntil.IsZero() && now.Before(b.openUntil) {
		b.totalInCycle++
		b.suppressed++
		v := Verdict{
			tracked:           true,
			coalesced:         true,
			noticeOpen:        true,
			scope:             scope,
			fingerprint:       fp,
			label:             b.label,
			sample:            b.latestSample,
			count:             b.totalInCycle,
			suppressed:        b.suppressed,
			window:            t.window,
			cooldownRemaining: b.openUntil.Sub(now),
		}
		t.recordIDLocked(ix.ID, key, v, now)
		return v
	}

	// Prune hits outside the sliding window (including future-dated hits after a backward clock step).
	cutoff := now.Add(-t.window)
	keep := b.hits[:0]
	for _, ts := range b.hits {
		if !ts.Before(cutoff) && !ts.After(now) {
			keep = append(keep, ts)
		}
	}
	b.hits = append(keep, now)
	if len(b.hits) == 1 {
		b.totalInCycle = 1
		b.suppressed = 0
	} else {
		b.totalInCycle = len(b.hits)
	}

	coalesced := len(b.hits) >= t.coalesceAt
	crossed := len(b.hits) >= t.noticeAt
	if crossed {
		b.openUntil = now.Add(t.cooldown)
		b.suppressed++
	} else if coalesced {
		b.suppressed++
	}
	v := Verdict{
		tracked:           true,
		coalesced:         coalesced || crossed,
		noticeOpen:        crossed,
		justNoticed:       crossed,
		scope:             scope,
		fingerprint:       fp,
		label:             b.label,
		sample:            b.latestSample,
		count:             b.totalInCycle,
		suppressed:        b.suppressed,
		window:            t.window,
		cooldownRemaining: t.cooldown,
	}
	t.recordIDLocked(ix.ID, key, v, now)
	return v
}

// ShouldSuppressNotification returns the recorded burst verdict for ixID when notifications and
// repeated supervisor wakes should be suppressed for this interaction.
func (t *Tracker) ShouldSuppressNotification(ixID string) (Verdict, bool) {
	if t == nil || ixID == "" {
		return Verdict{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec, ok := t.byID[ixID]
	if !ok || !rec.verdict.SuppressNotification() {
		return Verdict{}, false
	}
	return rec.verdict, true
}

// ShouldSuppressNonOwnerRelay reports whether a non-owner internal reviewer relay should be
// suppressed for ixID. The noticed/cooldown cycle suppresses duplicate wakes. A coalesced
// verdict suppresses wakes only when the internal route can still fall back before expiry; routes
// held through expiry (such as unattended Inbox or scheduled permissions with standaloneUntil ==
// ExpiresAt) have no owner-fallback release path, so skipping their reviewer relay would deadlock
// the caller until expiry or timeout.
func (t *Tracker) ShouldSuppressNonOwnerRelay(ixID string, heldThroughExpiry bool) (Verdict, bool) {
	v, suppressed := t.ShouldSuppressNotification(ixID)
	if !suppressed {
		return Verdict{}, false
	}
	// The threshold card itself is routed to the supervisor once even though owner pushes fold.
	if v.JustNoticed() {
		return Verdict{}, false
	}
	// Routes held through expiry have no owner-fallback release path; folding their relay could deadlock.
	if heldThroughExpiry {
		return Verdict{}, false
	}
	return v, true
}

// OnResolved updates burst state when ix resolves with resolution r and status.
// Positive resolutions (approved/answered) cleanly reset the pattern's burst window and cooldown.
// Denials, dismissals, cancellations, and expirations clear only the interaction-ID mapping while
// preserving burst history so repeated retries of denied commands still coalesce and trip.
func (t *Tracker) OnResolved(scope string, ix proto.Interaction, r proto.Resolution, status string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var key bucketKey
	foundKey := false
	if ix.ID != "" {
		if rec, ok := t.byID[ix.ID]; ok {
			key = rec.key
			foundKey = true
			delete(t.byID, ix.ID)
		}
	}
	if !PositiveResolution(ix, r, status) {
		return false
	}
	if !foundKey && strings.TrimSpace(scope) != "" && Eligible(ix) {
		fp, _, _ := Pattern(ix)
		key = bucketKey{scope: scope, fingerprint: fp}
		foundKey = true
	}
	if !foundKey {
		return false
	}
	_, existed := t.buckets[key]
	delete(t.buckets, key)
	for id, rec := range t.byID {
		if rec.key == key {
			delete(t.byID, id)
		}
	}
	return existed
}

// OnFinished drops the interaction-ID tracking entry once a card leaves pending without a positive
// resolution (for example withdrawn or expired), leaving the pattern's sliding-window counts intact.
func (t *Tracker) OnFinished(ixID string) {
	if t == nil || ixID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.byID, ixID)
}

// ResetPattern clears the burst bucket and tracked IDs for ix's normalized pattern in scope
// (for example when the owner explicitly hands a Codex card back to the computer).
func (t *Tracker) ResetPattern(scope string, ix proto.Interaction) {
	if t == nil || strings.TrimSpace(scope) == "" || !Eligible(ix) {
		return
	}
	fp, _, _ := Pattern(ix)
	key := bucketKey{scope: scope, fingerprint: fp}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.buckets, key)
	t.deleteBucketIDsLocked(key)
}

// ResetScope clears all burst buckets and cooldown cycles for a scope (for example when a task closes).
func (t *Tracker) ResetScope(scope string) {
	if t == nil || strings.TrimSpace(scope) == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.buckets {
		if k.scope == scope {
			delete(t.buckets, k)
		}
	}
	for id, rec := range t.byID {
		if rec.key.scope == scope {
			delete(t.byID, id)
		}
	}
}

func (t *Tracker) ensureMapsLocked() {
	if t.buckets == nil {
		t.buckets = map[bucketKey]*bucket{}
	}
	if t.byID == nil {
		t.byID = map[string]trackedID{}
	}
	if t.window <= 0 {
		t.window = DefaultWindow
	}
	if t.cooldown <= 0 {
		t.cooldown = DefaultCooldown
	}
	if t.coalesceAt <= 1 {
		t.coalesceAt = DefaultCoalesceAt
	}
	if t.noticeAt <= t.coalesceAt {
		t.noticeAt = max(DefaultNoticeAt, t.coalesceAt+1)
	}
	if t.maxBuckets <= 0 {
		t.maxBuckets = DefaultMaxBuckets
	}
	if t.maxTrackedIDs <= 0 {
		t.maxTrackedIDs = DefaultMaxTrackedIDs
	}
	if t.now == nil {
		t.now = time.Now
	}
}

func (t *Tracker) recordIDLocked(id string, key bucketKey, verdict Verdict, now time.Time) {
	if id == "" {
		return
	}
	if _, exists := t.byID[id]; !exists && len(t.byID) >= t.maxTrackedIDs {
		t.evictOldestIDLocked()
	}
	t.byID[id] = trackedID{key: key, verdict: verdict, seenAt: now}
}

func (t *Tracker) deleteBucketIDsLocked(key bucketKey) {
	for id, rec := range t.byID {
		if rec.key == key {
			delete(t.byID, id)
		}
	}
}

func (t *Tracker) pruneExpiredLocked(now time.Time) {
	cutoff := now.Add(-t.window)
	for k, b := range t.buckets {
		if !b.openUntil.IsZero() && now.Before(b.openUntil) {
			if b.openUntil.Sub(now) > t.cooldown {
				b.openUntil = now.Add(t.cooldown)
			}
			if b.lastSeen.After(now) {
				b.lastSeen = now
			}
			continue
		}
		if b.lastSeen.After(now) {
			b.lastSeen = now
		}
		if b.lastSeen.Before(cutoff) {
			delete(t.buckets, k)
			t.deleteBucketIDsLocked(k)
		}
	}
	idCutoff := now.Add(-max(t.window, t.cooldown))
	for id, rec := range t.byID {
		if rec.seenAt.After(now) {
			rec.seenAt = now
			t.byID[id] = rec
		}
		if rec.seenAt.Before(idCutoff) {
			delete(t.byID, id)
		}
	}
}

func (t *Tracker) evictOldestLocked() {
	var oldestKey bucketKey
	var oldestAt time.Time
	first := true
	for k, b := range t.buckets {
		if first || b.lastSeen.Before(oldestAt) {
			oldestKey = k
			oldestAt = b.lastSeen
			first = false
		}
	}
	if !first {
		delete(t.buckets, oldestKey)
		t.deleteBucketIDsLocked(oldestKey)
	}
}

func (t *Tracker) evictOldestIDLocked() {
	var oldestID string
	var oldestAt time.Time
	first := true
	for id, rec := range t.byID {
		if first || rec.seenAt.Before(oldestAt) {
			oldestID = id
			oldestAt = rec.seenAt
			first = false
		}
	}
	if !first {
		delete(t.byID, oldestID)
	}
}

// BreakerSnapshots returns read-only snapshots of active card-burst cooldown cycles (the breakerreg display).
func (t *Tracker) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if t == nil {
		return breakerreg.SummarizeClosed("assistant.card_burst", nil, breakerreg.DefaultMaxActive)
	}
	t.mu.Lock()
	if now.IsZero() && t.now != nil {
		now = t.now()
	}
	if now.IsZero() {
		now = time.Now()
	}
	var active []breakerreg.Snapshot
	for k, b := range t.buckets {
		if !b.openUntil.IsZero() && now.Before(b.openUntil) {
			var since time.Time
			if t.cooldown > 0 {
				openUntil := b.openUntil
				if openUntil.Sub(now) > t.cooldown {
					openUntil = now.Add(t.cooldown)
				}
				since = openUntil.Add(-t.cooldown)
			}
			// Never emit b.label (may contain raw command/question/plan text); derive safe enum from fingerprint kind.
			kind, _, _ := strings.Cut(k.fingerprint, ":")
			reason := "approval_card_burst"
			if kind != "" {
				reason = "card_burst:" + kind
			}
			scope := strings.ReplaceAll(k.scope, "\x00", "/") + "/" + k.fingerprint
			active = append(active, breakerreg.NewSnapshot("assistant.card_burst", scope, breakerreg.StateOpen, since, reason))
		}
	}
	t.mu.Unlock()
	return breakerreg.SummarizeClosed("assistant.card_burst", active, breakerreg.DefaultMaxActive)
}
