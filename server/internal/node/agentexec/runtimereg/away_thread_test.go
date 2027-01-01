package runtimereg

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCodexHomeRetentionSurvivesDelayedDisconnectPastPruneTTL(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	var ret CodexHomeRetention
	missingRoot := filepath.Join(t.TempDir(), "missing")
	h0 := filepath.Join(missingRoot, "h0")

	// Day 0: external home H0 observed/pruned while runtime stays live holding a raw codex thread.
	if stale := ret.Note([]string{h0}, t0, false); len(stale) != 0 {
		t.Fatalf("unexpected stale candidates with active hold: %v", stale)
	}
	// Over 9 days (>8d TTL), >512 other external homes are noted while runtime is still live (canEvict=false).
	for i := 1; i <= 520; i++ {
		if stale := ret.Note([]string{filepath.Join(missingRoot, fmt.Sprintf("h%d", i))}, t0.Add(9*24*time.Hour), false); len(stale) != 0 {
			t.Fatalf("unexpected stale candidates while live hold active: %v", stale)
		}
	}
	if !slices.Contains(ret.Snapshot(), h0) {
		t.Fatal("H0 must not be evicted while a runtime still holds a live codex thread")
	}

	// Day 9: runtime finally disconnects (delayed disconnect); snapshot homes into Away for the 7-day away window.
	disconnectAt := t0.Add(9 * 24 * time.Hour)
	a := RetainCodexThreads(Away{}, "", map[string]string{"worker": "raw-thread"}, disconnectAt)
	a = RetainCodexHomes(a, ret.Snapshot())
	away := map[string]Away{"rt": a}

	// Day 15 (15 days after prune, 6 days after disconnect — still inside 7-day UnlistedKeep):
	// both retention (canEvict=false while away active) and Away.CodexHomes still match H0.
	day15 := disconnectAt.Add(6 * 24 * time.Hour)
	if !AwayHasCodexThreads(away, day15, UnlistedKeep) {
		t.Fatal("expected away record to stay active 6 days after delayed disconnect")
	}
	if stale := ret.Note([]string{filepath.Join(missingRoot, "new")}, day15, !AwayHasCodexThreads(away, day15, UnlistedKeep)); len(stale) != 0 {
		t.Fatalf("unexpected stale candidates while away hold active: %v", stale)
	}
	if !slices.Contains(ret.Snapshot(), h0) {
		t.Fatal("H0 must not be evicted while an unexpired away record holds codex threads")
	}
	matched := AwayHoldsThreadMatchWithHomes(away, func(extraHomes []string) (func(string) bool, func(string) bool) {
		hasH0 := slices.Contains(extraHomes, h0)
		m := func(raw string) bool { return hasH0 && raw == "raw-thread" }
		return m, m
	}, day15, UnlistedKeep)
	if !matched {
		t.Fatal("expected AwayHoldsThreadMatchWithHomes to match H0 during 7-day away window")
	}

	// Day 17 (8 days after disconnect — away expired, no live holds): absent H0 can be evicted via lock-free stat + recheck.
	day17 := disconnectAt.Add(8 * 24 * time.Hour)
	if AwayHasCodexThreads(away, day17, UnlistedKeep) {
		t.Fatal("expected away record to expire after UnlistedKeep")
	}
	stale := ret.StaleCandidates(day17, true)
	gone := FilterAbsentHomes(stale)
	ret.DropAbsent(gone, day17, true)
	if slices.Contains(ret.Snapshot(), h0) {
		t.Fatal("expected confirmed-absent H0 older than 8d above 512 cap to evict once no live/away hold exists")
	}
}

// Round 3 P0 #3: Above 512 entries with no runtime hold, entries older than 8 days that still exist
// on disk must never be evicted, and re-locking with an active hold or refreshed timestamp must not drop them.
func TestCodexHomeRetentionKeepsExistingDiskHomePastTTL(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	tLater := t0.Add(10 * 24 * time.Hour)
	var ret CodexHomeRetention

	existing := filepath.Join(t.TempDir(), ".codex-on-disk")
	if err := os.MkdirAll(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "already-gone")
	refreshed := filepath.Join(t.TempDir(), "refreshed-gone")

	ret.Note([]string{existing, absent, refreshed}, t0, true)
	for i := range 520 {
		ret.Note([]string{filepath.Join(t.TempDir(), fmt.Sprintf("fill-%d", i))}, tLater, true)
	}
	stale := ret.StaleCandidates(tLater, true)
	gone := FilterAbsentHomes(stale)
	if slices.Contains(gone, existing) {
		t.Fatal("FilterAbsentHomes must not mark an existing on-disk directory as absent")
	}
	if !slices.Contains(gone, absent) {
		t.Fatal("FilterAbsentHomes must mark confirmed-absent directory as gone")
	}

	// Re-check under lock: active hold prevents dropping anything.
	ret.DropAbsent(gone, tLater, false)
	if !slices.Contains(ret.Snapshot(), absent) {
		t.Fatal("DropAbsent must not drop entries when a runtime hold appeared before relock")
	}
	// Re-check under lock: refreshed timestamp prevents dropping refreshed entry.
	ret.Note([]string{refreshed}, tLater, true)
	ret.DropAbsent(gone, tLater, true)

	snap := ret.Snapshot()
	if !slices.Contains(snap, existing) {
		t.Fatal("still-on-disk directory must remain retained past 8d / 512 cap")
	}
	if !slices.Contains(snap, refreshed) {
		t.Fatal("entry refreshed before relock must not be dropped")
	}
	if slices.Contains(snap, absent) {
		t.Fatal("confirmed-absent stale directory should be evicted when no hold exists")
	}
}

func TestAwayHoldsThreadWithoutListingIt(t *testing.T) {
	now := time.Unix(100, 0)
	claims := map[string]string{"worker": "thread"}
	record := RetainCodexThreads(Away{}, "", claims, now)
	delete(claims, "worker")
	away := map[string]Away{"runtime": record}
	if len(record.Rows) != 0 || !AwayHoldsThread(away, "opaque", "thread", now, time.Minute) ||
		AwayHoldsThread(away, "opaque", "other", now, time.Minute) || AwayHoldsThread(away, "opaque", "thread", now.Add(2*time.Minute), time.Minute) {
		t.Fatal("wrong retained claim or display row")
	}
	if !NamesNativeThread("opaque", "thread", nil, map[string]string{"worker": "opaque"}) ||
		!NamesNativeThread("opaque", "thread", nil, map[string]string{"worker": "thread"}) {
		t.Fatal("lost a reverse transcript claim")
	}
	if a := RetainCodexThreads(Away{}, "remote", map[string]string{"worker": "thread"}, now); len(a.CodexThreads) != 0 {
		t.Fatal("retained a remote-only thread")
	}
	matchThread := func(raw string) bool { return raw == "thread" }
	matchNone := func(string) bool { return false }
	if !NamesNativeThreadMatch(matchThread, matchNone, map[string]string{"worker": "thread"}, nil) ||
		NamesNativeThreadMatch(matchNone, matchNone, map[string]string{"worker": "thread"}, nil) {
		t.Fatal("NamesNativeThreadMatch failed to match predicate")
	}
	if !AwayHoldsThreadMatch(away, matchThread, matchNone, now, time.Minute) ||
		AwayHoldsThreadMatch(away, matchNone, matchNone, now, time.Minute) ||
		AwayHoldsThreadMatch(away, matchThread, matchNone, now.Add(2*time.Minute), time.Minute) {
		t.Fatal("AwayHoldsThreadMatch failed retention/predicate check")
	}
}
