package kbhistory

import (
	"context"
	"encoding/json"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func newResumeBackoffHistory(t *testing.T) *historyTest {
	t.Helper()
	src := &fakeHistory{
		info:  history.ArchiveSource{ID: testSource, History: true},
		chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]history.SourceMessage{
			"a": historyConv("a", 10, recentStart(10, time.Hour), time.Hour),
		},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	return ht
}

func resumeBackoffPace(mult float64, waiting string, until time.Time) *historyPaceState {
	return &historyPaceState{Mult: mult, Waiting: waiting, NotBefore: until, BatchLeft: 40}
}

func mustCallResume(t *testing.T, ht *historyTest, args string) {
	t.Helper()
	if _, err := ht.driver.Call(context.Background(), "kb_history_resume", []byte(args)); err != nil {
		t.Fatalf("kb_history_resume %s: %v", args, err)
	}
}

func assertAdaptivePaceReset(t *testing.T, label string, ps *historyPaceState) {
	t.Helper()
	if ps == nil {
		t.Fatalf("%s: missing pace state", label)
	}
	if ps.Mult != 1 {
		t.Fatalf("%s: mult = %v, want 1", label, ps.Mult)
	}
	if !ps.NotBefore.IsZero() || ps.Waiting != "" {
		t.Fatalf("%s: adaptive wait survived: not_before=%v waiting=%q", label, ps.NotBefore, ps.Waiting)
	}
}

func TestHistoryResumeExplicitNormalResetsAdaptiveBackoff(t *testing.T) {
	ht := newResumeBackoffHistory(t)
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := updateStatus(ht.data, testSource, func(st *sourceStatus) {
		st.State, st.Until = "resting", until
		st.Pace = resumeBackoffPace(10, "resting", until)
		st.LocalPace = resumeBackoffPace(8, "resting", until)
	}); err != nil {
		t.Fatal(err)
	}

	mustCallResume(t, ht, `{"source":"chat","slow":false}`)

	st := readStatus(ht.data)[testSource]
	if st.BackoffResetVersion != 1 {
		t.Fatalf("reset version = %d, want 1", st.BackoffResetVersion)
	}
	if st.State != "idle" || !st.Until.IsZero() {
		t.Fatalf("source wait = %q until %v, want idle with no deadline", st.State, st.Until)
	}
	assertAdaptivePaceReset(t, "remote", st.Pace)
	assertAdaptivePaceReset(t, "local", st.LocalPace)

	// The next import process restores the already-reset JSON rather than recovering the old multiplier.
	now := time.Now().UTC()
	pc := newHistoryPacer(historyProfile(historyProfileStandard), ht.d.rng, time.UTC, now, time.Time{})
	pc.restore(*st.Pace, now)
	if pc.mult != 1 || !pc.notBefore.IsZero() || pc.waiting != "" {
		t.Fatalf("restored remote pacer = mult %v, not_before %v, waiting %q", pc.mult, pc.notBefore, pc.waiting)
	}
}

func TestHistoryResumeOmittedSlowConservesBackoffUnlessExplicitlyRequested(t *testing.T) {
	ht := newResumeBackoffHistory(t)
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := updateStatus(ht.data, testSource, func(st *sourceStatus) {
		st.State, st.Until = "resting", until
		st.Pace = resumeBackoffPace(10, "resting", until)
	}); err != nil {
		t.Fatal(err)
	}

	mustCallResume(t, ht, `{"source":"chat"}`)
	st := readStatus(ht.data)[testSource]
	if st.BackoffResetVersion != 0 || st.Pace.Mult != 10 || !st.Pace.NotBefore.Equal(until) {
		t.Fatalf("omitted slow cleared state: version=%d pace=%+v", st.BackoffResetVersion, st.Pace)
	}
	if st.State != "resting" || !st.Until.Equal(until) {
		t.Fatalf("omitted slow changed source wait: %q until %v", st.State, st.Until)
	}

	mustCallResume(t, ht, `{"source":"chat","reset_backoff":true}`)
	st = readStatus(ht.data)[testSource]
	if st.BackoffResetVersion != 1 {
		t.Fatalf("explicit reset_backoff version = %d, want 1", st.BackoffResetVersion)
	}
	assertAdaptivePaceReset(t, "remote after reset_backoff", st.Pace)

	// slow=true keeps its two-hour slow start even if a reset alias is also present.
	if err := updateStatus(ht.data, testSource, func(st *sourceStatus) {
		st.Pace = resumeBackoffPace(10, "resting", until)
	}); err != nil {
		t.Fatal(err)
	}
	mustCallResume(t, ht, `{"source":"chat","slow":true,"reset_backoff":true}`)
	st = readStatus(ht.data)[testSource]
	if st.BackoffResetVersion != 1 || !st.SlowPending || st.Pace.Mult != 10 {
		t.Fatalf("slow resume did not win: version=%d pending=%v mult=%v", st.BackoffResetVersion, st.SlowPending, st.Pace.Mult)
	}
}

func TestHistoryResumeResetPreservesHardAndQuietWaits(t *testing.T) {
	ht := newResumeBackoffHistory(t)
	now := time.Now().UTC()
	pausedUntil := now.Add(2 * time.Hour).Truncate(time.Second)
	quietUntil := now.Add(3 * time.Hour).Truncate(time.Second)
	if err := updateStatus(ht.data, testSource, func(st *sourceStatus) {
		st.State, st.Until = "paused", pausedUntil
		st.Pace = resumeBackoffPace(10, "paused", pausedUntil)
		st.LocalPace = resumeBackoffPace(8, "quiet", quietUntil)
	}); err != nil {
		t.Fatal(err)
	}

	mustCallResume(t, ht, `{"source":"chat","slow":false}`)
	st := readStatus(ht.data)[testSource]
	if st.Pace.Mult != 1 || !st.Pace.NotBefore.Equal(pausedUntil) || st.Pace.Waiting != "paused" {
		t.Fatalf("source rate-limit pause was weakened: %+v", st.Pace)
	}
	if st.LocalPace.Mult != 1 || !st.LocalPace.NotBefore.Equal(quietUntil) || st.LocalPace.Waiting != "quiet" {
		t.Fatalf("scheduled quiet period was weakened: %+v", st.LocalPace)
	}
	if st.State != "paused" || !st.Until.Equal(pausedUntil) {
		t.Fatalf("top-level hard pause changed to %q until %v", st.State, st.Until)
	}

	// A per-chat retry deadline has its own source-level state and must survive too.
	retryUntil := now.Add(4 * time.Hour).Truncate(time.Second)
	if err := updateStatus(ht.data, testSource, func(st *sourceStatus) {
		st.State, st.Until = "retry_wait", retryUntil
	}); err != nil {
		t.Fatal(err)
	}
	mustCallResume(t, ht, `{"source":"chat","reset":true}`)
	st = readStatus(ht.data)[testSource]
	if st.State != "retry_wait" || !st.Until.Equal(retryUntil) {
		t.Fatalf("retry wait changed to %q until %v", st.State, st.Until)
	}

	// An unknown future waiting value is not assumed to be a local rest.
	unknown := resumeBackoffPace(6, "future_hard_limit", pausedUntil)
	unknown.resetAdaptiveBackoff(true)
	if unknown.Mult != 1 || unknown.Waiting != "future_hard_limit" || !unknown.NotBefore.Equal(pausedUntil) {
		t.Fatalf("unknown wait was cleared: %+v", unknown)
	}
}

type legacyResumePace struct {
	NotBefore time.Time `json:"not_before"`
	Waiting   string    `json:"waiting"`
	Mult      float64   `json:"mult"`
	BatchLeft int       `json:"batch_left"`
}

type legacyResumeStatus struct {
	State     string            `json:"state"`
	Until     time.Time         `json:"until"`
	Pace      *legacyResumePace `json:"pace"`
	LocalPace *legacyResumePace `json:"local_pace"`
}

func TestHistoryResumeLegacyStatusJSONAndRestart(t *testing.T) {
	ht := newResumeBackoffHistory(t)
	pausedUntil := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	restingUntil := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	old := map[string]any{testSource: map[string]any{
		"state": "paused",
		"until": pausedUntil,
		"pace": map[string]any{
			"not_before": pausedUntil, "waiting": "paused", "mult": 10, "batch_left": 40,
		},
		"local_pace": map[string]any{
			"not_before": restingUntil, "waiting": "resting", "mult": 8, "batch_left": 40,
		},
	}}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	path := historyStatusPath(ht.data)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}

	mustCallResume(t, ht, `{"source":"chat","slow":false}`)

	// The current reader accepts the old document without a reset version or other newer fields.
	current := readStatus(ht.data)[testSource]
	if current.Pace.Mult != 1 || !current.Pace.NotBefore.Equal(pausedUntil) || current.Pace.Waiting != "paused" {
		t.Fatalf("legacy hard pause changed: %+v", current.Pace)
	}
	assertAdaptivePaceReset(t, "legacy local", current.LocalPace)

	// An N-1 reader ignores the additive reset version and understands the reset mult/not_before values.
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]legacyResumeStatus
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatalf("N-1 reader cannot decode reset status: %v", err)
	}
	got := legacy[testSource]
	if got.Pace == nil || got.Pace.Mult != 1 || !got.Pace.NotBefore.Equal(pausedUntil) {
		t.Fatalf("N-1 remote pace = %+v", got.Pace)
	}
	if got.LocalPace == nil || got.LocalPace.Mult != 1 || !got.LocalPace.NotBefore.IsZero() {
		t.Fatalf("N-1 local pace = %+v", got.LocalPace)
	}

	// Restart restoration keeps the hard pause while the cleared local track starts at the base interval.
	now := time.Now().UTC()
	remote := newHistoryPacer(historyProfile(historyProfileStandard), ht.d.rng, time.UTC, now, time.Time{})
	remote.restore(*current.Pace, now)
	if remote.mult != 1 || !remote.notBefore.Equal(pausedUntil) || remote.waiting != "paused" {
		t.Fatalf("restored hard pause = mult %v, not_before %v, waiting %q", remote.mult, remote.notBefore, remote.waiting)
	}
	local := newHistoryPacer(historyProfile(historyProfileLocal), ht.d.rng, time.UTC, now, time.Time{})
	local.restore(*current.LocalPace, now)
	if local.mult != 1 || !local.notBefore.IsZero() || local.waiting != "" {
		t.Fatalf("restored local reset = mult %v, not_before %v, waiting %q", local.mult, local.notBefore, local.waiting)
	}
}

func TestObserveBackoffResetBeforeSnapshot(t *testing.T) {
	now := time.Now().UTC()
	rng := func() *mrand.Rand { return mrand.New(mrand.NewPCG(1, 2)) }
	remote := newHistoryPacer(historyProfile(historyProfileStandard), rng(), time.UTC, now, time.Time{})
	local := newHistoryPacer(historyProfile(historyProfileLocal), rng(), time.UTC, now, time.Time{})
	remote.mult, local.mult = 10, 8
	remote.notBefore, remote.waiting = now.Add(time.Hour), "resting"
	local.notBefore, local.waiting = now.Add(2*time.Hour), "paused"
	d := &historyDriver{remotePacer: remote, localPacer: local, localPaceUsed: true}
	st := sourceStatus{BackoffResetVersion: 1}

	d.savePaceStates(&st)

	if remote.mult != 1 || !remote.notBefore.IsZero() || remote.waiting != "" {
		t.Fatalf("remote was not reset: %+v", remote)
	}
	if local.mult != 1 || !local.notBefore.Equal(now.Add(2*time.Hour)) || local.waiting != "paused" {
		t.Fatalf("local hard pause was reset: %+v", local)
	}
	if st.Pace == nil || st.LocalPace == nil || st.Pace.Mult != 1 || st.LocalPace.Mult != 1 {
		t.Fatalf("snapshot would overwrite the reset: %+v %+v", st.Pace, st.LocalPace)
	}
}
