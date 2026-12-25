package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestDailyCancelProgress_HeartbeatProgressVsStall verifies two invariants:
//  1. When checkpoint-persisted counters advance (e.g. during S3 replay with
//     zero model calls), HeartbeatOnce persists updated_at and logs progress.
//  2. When nothing advances (a genuine stall), HeartbeatOnce emits a heartbeat
//     log with increasing since_progress seconds WITHOUT touching meta.json's
//     updated_at, and preserves the existing meta.json JSON schema (0.7.62
//     compatibility).
func TestDailyCancelProgress_HeartbeatProgressVsStall(t *testing.T) {
	dir := t.TempDir()
	nowMu := sync.Mutex{}
	cur := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	now := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		cur = cur.Add(d)
		nowMu.Unlock()
	}

	var logMu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	cp, err := openDailyCheckpoint(dir, "2026-12-20", false, now, logf)
	if err != nil {
		t.Fatalf("openDailyCheckpoint: %v", err)
	}
	defer cp.stop(true, "test-done")

	prog := newPassProgress("2026-12-20", cp, time.Hour, now, logf)
	cp.setProgress(prog)
	cp.begin(DailyStageS3)

	// Record one reply so meta has a known key, then simulate a replay lookup.
	req := model.Request{Step: "consolidate", User: "synthetic consolidate batch 1"}
	key := cp.replyKey(req)
	cp.recordReply(key, "consolidate", model.Response{Text: `{"decisions":[]}`, Model: "synth"})
	cp.flushMetaIfDirty()

	metaBeforeStall, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta before stall: %v", err)
	}
	updatedBeforeStall := metaBeforeStall.UpdatedAt
	if updatedBeforeStall == "" {
		t.Fatal("expected non-empty updated_at after initial record")
	}

	// Verify meta.json schema contains only expected legacy keys (no new fields).
	rawMeta, err := os.ReadFile(filepath.Join(cp.dir, dailyMetaFile))
	if err != nil {
		t.Fatalf("read raw meta.json: %v", err)
	}
	var rawObj map[string]any
	if err := json.Unmarshal(rawMeta, &rawObj); err != nil {
		t.Fatalf("unmarshal raw meta.json: %v", err)
	}
	for _, forbidden := range []string{"heartbeat_at", "since_progress", "replay_misses", "items"} {
		if _, exists := rawObj[forbidden]; exists {
			t.Fatalf("meta.json schema added unexpected key %q", forbidden)
		}
	}

	// Stall for 60s and 120s with zero progress: updated_at MUST NOT move,
	// while heartbeat logs report increasing since_progress.
	advance(60 * time.Second)
	prog.HeartbeatOnce()
	metaAfterStall1, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta after 60s stall: %v", err)
	}
	if metaAfterStall1.UpdatedAt != updatedBeforeStall {
		t.Fatalf("stall heartbeat mutated updated_at: got %q want %q", metaAfterStall1.UpdatedAt, updatedBeforeStall)
	}

	advance(60 * time.Second)
	prog.HeartbeatOnce()
	metaAfterStall2, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta after 120s stall: %v", err)
	}
	if metaAfterStall2.UpdatedAt != updatedBeforeStall {
		t.Fatalf("second stall heartbeat mutated updated_at: got %q want %q", metaAfterStall2.UpdatedAt, updatedBeforeStall)
	}

	// Real progress via replay hit (zero model calls): metaDirty becomes true
	// and the next heartbeat flushes meta.json with an advanced updated_at.
	advance(30 * time.Second)
	if _, ok := cp.lookupForStep(key, "consolidate"); !ok {
		t.Fatal("expected replay hit for recorded consolidate key")
	}
	prog.HeartbeatOnce()
	metaAfterReplay, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta after replay: %v", err)
	}
	if metaAfterReplay.UpdatedAt == updatedBeforeStall {
		t.Fatalf("heartbeat did not flush updated_at after genuine replay progress (%q)", metaAfterReplay.UpdatedAt)
	}
	if metaAfterReplay.Replayed != 1 {
		t.Fatalf("replayed = %d, want 1", metaAfterReplay.Replayed)
	}

	// Inspect logged heartbeat lines.
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "since_progress=60s") {
		t.Fatalf("expected 60s stall heartbeat in logs, got:\n%s", joined)
	}
	if !strings.Contains(joined, "since_progress=120s") {
		t.Fatalf("expected 120s stall heartbeat in logs, got:\n%s", joined)
	}
	if !strings.Contains(joined, "stage=S3_consolidate") || !strings.Contains(joined, "replayed=1") {
		t.Fatalf("expected stage and replayed counters in heartbeat logs, got:\n%s", joined)
	}
}

// TestDailyCancelProgress_StageLogsAndReplayKeyMiss checks that an uninterrupted
// pass emits structured, content-free stage start/done logs for S1..S4c and
// that a resumed pass with a drifted request key logs a replay key miss.
func TestDailyCancelProgress_StageLogsAndReplayKeyMiss(t *testing.T) {
	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openCkptCurator(t, dir, mdl, ckptClock(), true)
	var logMu sync.Mutex
	var logs []string
	c.Logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	c.DailyHeartbeatInterval = 20 * time.Millisecond

	if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}

	logMu.Lock()
	allLogs := strings.Join(logs, "\n")
	logMu.Unlock()

	for _, want := range []string{
		"stage S1 start",
		"stage read+triage done:",
		"stage S2 start:",
		"stage S2 done:",
		"stage S3 start:",
		"stage S3 sub=clean_relations start",
		"stage S3 sub=learn_types start",
		"stage S3 sub=settle start",
		"stage S3 done:",
		"stage S4a start",
		"stage S4a done:",
		"stage S4c start",
		"stage S4c done:",
	} {
		if !strings.Contains(allLogs, want) {
			t.Errorf("missing expected stage log %q in:\n%s", want, allLogs)
		}
	}
	// Verify no fixture text/title/body leaked into stage/heartbeat logs.
	for _, sensitive := range []string{"Before servicing the", "placeholder"} {
		if strings.Contains(allLogs, sensitive) {
			t.Fatalf("stage/heartbeat logs leaked sensitive text %q", sensitive)
		}
	}

	// Replay key miss detection on a resumed checkpoint.
	cpDir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC) }
	var missLogs []string
	missLogf := func(format string, args ...any) {
		missLogs = append(missLogs, fmt.Sprintf(format, args...))
	}
	cp1, err := openDailyCheckpoint(cpDir, "2026-12-20", false, now, missLogf)
	if err != nil {
		t.Fatalf("openDailyCheckpoint 1: %v", err)
	}
	cp1.begin(DailyStageS3)
	origKey := cp1.replyKey(model.Request{Step: "consolidate", User: "original-batch-payload"})
	cp1.recordReply(origKey, "consolidate", model.Response{Text: `{"decisions":[]}`, Model: "synth"})
	cp1.stop(true, "interrupted")

	cp2, err := openDailyCheckpoint(cpDir, "2026-12-20", false, now, missLogf)
	if err != nil {
		t.Fatalf("openDailyCheckpoint 2: %v", err)
	}
	defer cp2.stop(true, "test-done")
	cp2.begin(DailyStageS3)
	driftedKey := cp2.replyKey(model.Request{Step: "consolidate", User: "drifted-batch-payload"})
	if _, ok := cp2.lookupForStep(driftedKey, "consolidate"); ok {
		t.Fatal("expected drifted key to miss stored checkpoint reply")
	}
	_, _, misses := cp2.replayStats()
	if misses != 1 {
		t.Fatalf("replay misses = %d, want 1", misses)
	}
	joinedMiss := strings.Join(missLogs, "\n")
	if !strings.Contains(joinedMiss, "replay key miss: stage=S3_consolidate step=consolidate misses=1") {
		t.Fatalf("expected replay key miss log, got:\n%s", joinedMiss)
	}
}

// TestDailyCancelProgress_StreamingTailCancelWithinStride verifies that each
// S3 tail loop checks cancellation every dailyYieldStride items and aborts
// cleanly without writing to disk.
func TestDailyCancelProgress_StreamingTailCancelWithinStride(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-20"
	st.Lock()
	const nEntries = dailyYieldStride*2 + 64
	for i := 0; i < nEntries; i++ {
		id := fmt.Sprintf("synth-tail-%04d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Status: entry.Candidate,
			Origin: entry.Behavior,
			Type:   "review",
			Text:   fmt.Sprintf("Synthetic tail rule %04d for cancel test", i),
			First:  "2026-12-01",
			Last:   day,
			Count:  1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/tail-%04d", i),
				Day:    day,
				N:      1,
			}},
		}
		if i > 0 {
			e.Parent = fmt.Sprintf("synth-tail-%04d", i-1)
		}
		if i%3 == 0 {
			e.Facet = entry.World
			e.Predicate = "owns"
			e.Subject = "Owner"
			e.Object = fmt.Sprintf("item-%04d", i)
		}
		st.S.Entries[id] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	savesBefore := st.StateSaveCount()
	st.Unlock()
	defer st.Close()

	c := &Curator{
		St:   st,
		Cfg:  Defaults(),
		Loc:  time.UTC,
		Now:  func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Logf: func(string, ...any) {},
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("cleanRelationsStreaming", func(t *testing.T) {
		st.Lock()
		defer st.Unlock()
		run := &store.Run{ID: "tail-clean", Counts: map[string]int{}}
		err := c.cleanRelationsStreaming(canceledCtx, false, run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cleanRelationsStreaming err = %v, want context.Canceled", err)
		}
	})
	t.Run("learnTypesStreaming", func(t *testing.T) {
		st.Lock()
		defer st.Unlock()
		run := &store.Run{ID: "tail-learn", Counts: map[string]int{}}
		err := c.learnTypesStreaming(canceledCtx, false, run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("learnTypesStreaming err = %v, want context.Canceled", err)
		}
	})
	t.Run("expandTouchedWithAncestorsStreaming", func(t *testing.T) {
		st.Lock()
		defer st.Unlock()
		touched := make(map[string]bool, nEntries)
		for i := 0; i < nEntries; i++ {
			touched[fmt.Sprintf("synth-tail-%04d", i)] = true
		}
		_, err := c.expandTouchedWithAncestorsStreaming(canceledCtx, false, touched)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expandTouchedWithAncestorsStreaming err = %v, want context.Canceled", err)
		}
	})
	t.Run("settleSubsetStreaming", func(t *testing.T) {
		st.Lock()
		defer st.Unlock()
		run := &store.Run{ID: "tail-cancel", Counts: map[string]int{}}
		err := c.settleSubsetStreaming(canceledCtx, false, day, run, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("settleSubsetStreaming err = %v, want context.Canceled", err)
		}
	})
	t.Run("backgroundPaused", func(t *testing.T) {
		c.IsPaused = func() bool { return true }
		defer func() { c.IsPaused = nil }()
		st.Lock()
		defer st.Unlock()
		run := &store.Run{ID: "tail-pause", Counts: map[string]int{}}
		err := c.cleanRelationsStreaming(context.Background(), true, run)
		if !errors.Is(err, ErrBackgroundPaused) {
			t.Fatalf("cleanRelationsStreaming paused err = %v, want ErrBackgroundPaused", err)
		}
	})
	if got := st.StateSaveCount() - savesBefore; got != 0 {
		t.Fatalf("streaming tail cancellation wrote state.json %d time(s), want 0", got)
	}
}

// TestDailyCancelProgress_MidS3TailCancelAndResumeEquivalence cancels a real
// daily pass inside the S3 tail (after S3 consolidation batches finish, before
// S5 commit) and verifies: zero disk writes on the aborted pass, and resuming
// produces an identical final state to an uninterrupted pass.
func TestDailyCancelProgress_MidS3TailCancelAndResumeEquivalence(t *testing.T) {
	refDir := t.TempDir()
	refModel := newCkptStepModel(ckptClock())
	ref := openCkptCurator(t, refDir, refModel, ckptClock(), true)
	if _, err := ref.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	wantPrint := ckptFingerprint(t, refDir)

	dir := t.TempDir()
	first := newCkptStepModel(ckptClock())
	c1 := openCkptCurator(t, dir, first, ckptClock(), true)
	preRunPrint := ckptFingerprint(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c1.DailyStageHook = func(stage string) {
		if stage == DailyStageS3 {
			cancel()
		}
	}
	savesBefore := c1.St.StateSaveCount()
	if _, err := c1.RunDaily(ctx, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled S3 RunDaily err = %v, want context.Canceled", err)
	}
	if got := c1.St.StateSaveCount() - savesBefore; got != 0 {
		t.Fatalf("aborted S3 pass saved state.json %d time(s), want 0", got)
	}
	if midPrint := ckptFingerprint(t, dir); midPrint != preRunPrint {
		t.Fatalf("aborted S3 pass left partial state on disk:\n--- got\n%s\n--- want\n%s", midPrint, preRunPrint)
	}

	second := newCkptStepModel(ckptClock())
	c2 := openCkptCurator(t, dir, second, ckptClock(), false)
	if _, err := c2.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("resumed RunDaily: %v", err)
	}
	if gotPrint := ckptFingerprint(t, dir); gotPrint != wantPrint {
		t.Fatalf("resumed pass after S3 cancel differed from uninterrupted:\n--- got\n%s\n--- want\n%s", gotPrint, wantPrint)
	}
}

// TestDailyCancelProgress_SoleRecordingIndexAndNoRevisionGate verifies:
//   - No-revision early gate (MinutesVersion==0, SourceRev=="", !dirty, !hasPriorDone)
//     performs 0 cold scans.
//   - Multiple recordings in one pass reuse a single pass-scoped cold+hot scan.
//   - Results match a brute-force scan over hot+cold entries (same sorted IDs).
//   - Context cancellation during scan aborts cleanly.
func TestDailyCancelProgress_SoleRecordingIndexAndNoRevisionGate(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-20"
	st.Lock()

	// Seed old Candidate entries (tiered cold) for rec-a (superseded), rec-b (mixed multi-source: must NOT be sole),
	// rec-c (same rev: must NOT be superseded), plus a Stable control (must NEVER be eligible), and hot Candidate entries.
	seedRec := func(id, ref, rev string, minVer int, status entry.Status, lastDay string, extraEv *entry.Evidence) {
		evs := []entry.Evidence{{
			Source: entry.SrcRecording, Ref: ref, Day: lastDay, N: 1,
			SourceRev: rev, MinutesVersion: minVer,
		}}
		if extraEv != nil {
			evs = append(evs, *extraEv)
		}
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Grain: entry.Action,
			Status: status, Origin: entry.Behavior,
			Text: "Synthetic recording entry " + id,
			First: lastDay, Last: lastDay, Count: 1,
			Evidence: evs,
		}
	}
	seedRec("cold-rec-a-1", "recordings/rec-a", "1|1|sum1", 1, entry.Candidate, "2026-01-01", nil)
	seedRec("cold-rec-a-2", "recordings/rec-a", "1|1|sum1", 1, entry.Candidate, "2026-01-01", nil)
	seedRec("cold-rec-a-stable", "recordings/rec-a", "1|1|sum1", 1, entry.Stable, "2026-01-01", nil)
	seedRec("cold-rec-b-mixed", "recordings/rec-b", "1|1|sum1", 1, entry.Candidate, "2026-01-01", &entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/other", Day: "2026-01-02", N: 1,
	})
	seedRec("cold-rec-c-same", "recordings/rec-c", "2|2|sum2", 2, entry.Candidate, "2026-01-01", nil)
	seedRec("hot-rec-a-3", "recordings/rec-a", "1|1|sum1", 1, entry.Candidate, day, nil)
	seedRec("hot-rec-d-1", "recordings/rec-d", "1|1|sum1", 1, entry.Candidate, day, nil)

	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier(day); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if !st2.S.HasColdStore() {
		t.Fatal("expected cold store after retier")
	}

	var scans atomic.Int64
	st2.S.ColdStreamHook = func() { scans.Add(1) }

	c := &Curator{St: st2, Cfg: Defaults(), Loc: time.UTC}
	var idx *soleRecordingIndex

	// 1. No-revision early gate: 0 cold scans.
	st2.Lock()
	gotGate, err := c.soleRecordingCandidates(context.Background(), &idx, false, "recordings/rec-new", recordingVersionInfo{}, false, false)
	st2.Unlock()
	if err != nil {
		t.Fatalf("no-revision gate err: %v", err)
	}
	if len(gotGate) != 0 {
		t.Fatalf("no-revision gate returned %d entries, want 0", len(gotGate))
	}
	if scans.Load() != 0 {
		t.Fatalf("no-revision gate triggered %d cold scans, want 0", scans.Load())
	}

	// 2. Multiple recordings in one pass: only 1 cold scan total.
	st2.Lock()
	gotA, err := c.soleRecordingCandidates(context.Background(), &idx, false, "recordings/rec-a", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	if err != nil {
		st2.Unlock()
		t.Fatalf("rec-a: %v", err)
	}
	gotB, err := c.soleRecordingCandidates(context.Background(), &idx, false, "recordings/rec-b", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	if err != nil {
		st2.Unlock()
		t.Fatalf("rec-b: %v", err)
	}
	gotC, err := c.soleRecordingCandidates(context.Background(), &idx, false, "recordings/rec-c", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, false, true)
	if err != nil {
		st2.Unlock()
		t.Fatalf("rec-c: %v", err)
	}
	gotD, err := c.soleRecordingCandidates(context.Background(), &idx, false, "recordings/rec-d", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	st2.Unlock()
	if err != nil {
		t.Fatalf("rec-d: %v", err)
	}
	if scans.Load() != 1 {
		t.Fatalf("pass-scoped soleRecordingIndex ran %d cold scans for 4 recordings, want 1", scans.Load())
	}

	idsOf := func(xs []*entry.Entry) []string {
		out := make([]string, len(xs))
		for i, e := range xs {
			out[i] = e.ID
		}
		return out
	}
	wantA := []string{"cold-rec-a-1", "cold-rec-a-2", "hot-rec-a-3"}
	sort.Strings(wantA)
	if !slices.Equal(idsOf(gotA), wantA) {
		t.Fatalf("rec-a candidates = %v, want %v", idsOf(gotA), wantA)
	}
	if len(gotB) != 0 {
		t.Fatalf("mixed-source rec-b candidates = %v, want empty", idsOf(gotB))
	}
	if len(gotC) != 0 {
		t.Fatalf("unchanged-rev rec-c candidates = %v, want empty", idsOf(gotC))
	}
	if !slices.Equal(idsOf(gotD), []string{"hot-rec-d-1"}) {
		t.Fatalf("rec-d candidates = %v, want [hot-rec-d-1]", idsOf(gotD))
	}

	// 3. Cancellation aborts index build cleanly.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	var cancelIdx *soleRecordingIndex
	st2.Lock()
	_, err = c.soleRecordingCandidates(canceled, &cancelIdx, false, "recordings/rec-a", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	st2.Unlock()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled soleRecordingCandidates err = %v, want context.Canceled", err)
	}
}

// timeoutTestKB is a synthetic Source whose RPCs can block until ctx.Done()
// (proving genuine timeout cancellation with zero goroutine leaks) or return
// synthetic entries.
type timeoutTestKB struct {
	mu           sync.Mutex
	owner        wire.KBOwner
	recent       []wire.KBEntry
	recentBlock  bool
	listBlock    map[string]bool
	unitAttempts map[string]int
	unitTimeouts map[string]int // how many initial attempts should block until callCtx.Done()
	unitCtxDone  map[string]int // counts genuine callCtx cancellations observed
	details      map[string]wire.KBDetail
	days         map[string]wire.KBDayResult
	onGet        func(ctx context.Context, kind, id string)
}

func (k *timeoutTestKB) Owner(ctx context.Context) (wire.KBOwner, error) {
	if err := ctx.Err(); err != nil {
		return wire.KBOwner{}, err
	}
	return k.owner, nil
}

func (k *timeoutTestKB) Recent(ctx context.Context, _, _ time.Time) ([]wire.KBEntry, error) {
	k.mu.Lock()
	block := k.recentBlock
	out := slices.Clone(k.recent)
	k.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return out, nil
}

func (k *timeoutTestKB) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	k.mu.Lock()
	block := k.listBlock[kind]
	k.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

func (k *timeoutTestKB) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if k.onGet != nil {
		k.onGet(ctx, kind, id)
	}
	key := kind + "/" + id
	k.mu.Lock()
	if k.unitAttempts == nil {
		k.unitAttempts = map[string]int{}
	}
	if k.unitCtxDone == nil {
		k.unitCtxDone = map[string]int{}
	}
	k.unitAttempts[key]++
	attempt := k.unitAttempts[key]
	shouldTimeout := attempt <= k.unitTimeouts[key]
	d := k.details[key]
	k.mu.Unlock()

	if shouldTimeout {
		<-ctx.Done()
		k.mu.Lock()
		k.unitCtxDone[key]++
		k.mu.Unlock()
		return wire.KBDetail{}, ctx.Err()
	}
	return d, nil
}

func (k *timeoutTestKB) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	if err := ctx.Err(); err != nil {
		return wire.KBDayResult{}, err
	}
	k.mu.Lock()
	d := k.days[chat+"/"+day]
	k.mu.Unlock()
	return d, nil
}

func (k *timeoutTestKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func newTimeoutTestCurator(t *testing.T, kb *timeoutTestKB) (*Curator, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := Defaults()
	cfg.Language = "en"
	cfg.ModelPrimary = []string{"synth-primary"}
	m := &funcModel{answer: func(string, map[string]any) any { return map[string]any{} }}
	return &Curator{
		Src:               kb,
		St:                st,
		Model:             m,
		Cfg:               cfg,
		Loc:               time.UTC,
		Now:               func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Logf:              func(string, ...any) {},
		Stage1ReadTimeout: 40 * time.Millisecond,
	}, st
}

func synthTimeoutKBEntries(day string, ids ...string) (*timeoutTestKB, time.Time) {
	ts := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	kb := &timeoutTestKB{
		owner:        wire.KBOwner{Name: "Synthetic Owner"},
		unitTimeouts: map[string]int{},
		listBlock:    map[string]bool{},
		details:      map[string]wire.KBDetail{},
		days:         map[string]wire.KBDayResult{},
	}
	for _, id := range ids {
		kb.recent = append(kb.recent, wire.KBEntry{
			Kind: "chats", ID: id, Name: "Synthetic " + id, Updated: ts,
		})
		kb.details["chats/"+id] = wire.KBDetail{
			Kind: "chats", ID: id,
			Meta: json.RawMessage(fmt.Sprintf(`{"id":%q,"name":"Synthetic %s","kind":"dm"}`, id, id)),
		}
		kb.days[id+"/"+day] = wire.KBDayResult{
			Day: day,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: "10:00 Me: Synthetic note for " + id},
			},
		}
	}
	return kb, ts
}

// TestDailyStage1ReadTimeouts verifies all Stage-1 platform read timeout rules:
//   - single-unit timeout continues reading remaining units, retries ONCE at
//     end of Stage 1, and succeeds when the retry completes;
//   - single-unit timeout that still times out on retry fails the whole day
//     with ErrDailyStage1ReadTimeout, refusedSkipped == 0, and Done untouched;
//   - 3 consecutive unit timeouts abort immediately without reading later units;
//   - list read timeout (kb.recent, kb.list:recordings) fails immediately;
//   - parent context cancellation is never misclassified as a timeout.
func TestDailyStage1ReadTimeouts(t *testing.T) {
	const day = "2026-12-20"

	t.Run("single_unit_timeout_recovers_on_end_of_s1_retry", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2", "c3")
		kb.unitTimeouts["chats/c1"] = 1 // times out first try, succeeds on end-of-S1 retry
		c, _ := newTimeoutTestCurator(t, kb)

		s1Ctx := withStage1ReadBudget(context.Background(), day, c.stage1ReadTimeout())
		units, refused, err := c.unitsWhereForKindsWithStatsAndResolutions(s1Ctx, day, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("expected recovery on end-of-S1 retry, got err: %v", err)
		}
		if refused != 0 {
			t.Fatalf("refusedSkipped = %d, want 0", refused)
		}
		if len(units) != 3 {
			t.Fatalf("got %d units, want 3", len(units))
		}
		kb.mu.Lock()
		attempts1 := kb.unitAttempts["chats/c1"]
		attempts2 := kb.unitAttempts["chats/c2"]
		attempts3 := kb.unitAttempts["chats/c3"]
		canceled1 := kb.unitCtxDone["chats/c1"]
		kb.mu.Unlock()
		if attempts1 != 2 || canceled1 != 1 {
			t.Fatalf("c1 attempts=%d ctxDone=%d, want 2/1", attempts1, canceled1)
		}
		if attempts2 != 1 || attempts3 != 1 {
			t.Fatalf("remaining units should still be read once: c2=%d c3=%d", attempts2, attempts3)
		}
	})

	t.Run("single_unit_timeout_fails_retry_never_marks_done_or_refused", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2")
		kb.unitTimeouts["chats/c1"] = 5 // times out on initial read AND retry
		c, st := newTimeoutTestCurator(t, kb)

		_, err := c.RunDaily(context.Background(), day, false)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("RunDaily err = %v, want ErrDailyStage1ReadTimeout", err)
		}
		if !strings.Contains(err.Error(), "1 unit(s)") {
			t.Fatalf("error should report timed-out unit count, got: %v", err)
		}
		if dc, derr := st.DoneCount(); derr != nil || dc != 0 {
			t.Fatalf("DoneCount after Stage-1 timeout = %d (err=%v), want 0", dc, derr)
		}
		kb.mu.Lock()
		attempts1 := kb.unitAttempts["chats/c1"]
		attempts2 := kb.unitAttempts["chats/c2"]
		kb.mu.Unlock()
		if attempts1 != 2 {
			t.Fatalf("c1 attempts = %d, want exactly 2 (initial + single retry)", attempts1)
		}
		if attempts2 != 1 {
			t.Fatalf("c2 should have been read once before end-of-S1 retry, got %d", attempts2)
		}
	})

	t.Run("three_consecutive_unit_timeouts_abort_immediately", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2", "c3", "c4", "c5")
		kb.unitTimeouts["chats/c1"] = 5
		kb.unitTimeouts["chats/c2"] = 5
		kb.unitTimeouts["chats/c3"] = 5
		c, _ := newTimeoutTestCurator(t, kb)

		s1Ctx := withStage1ReadBudget(context.Background(), day, c.stage1ReadTimeout())
		_, refused, err := c.unitsWhereForKindsWithStatsAndResolutions(s1Ctx, day, nil, nil, nil, nil)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("err = %v, want ErrDailyStage1ReadTimeout", err)
		}
		if refused != 0 {
			t.Fatalf("refusedSkipped = %d, want 0", refused)
		}
		kb.mu.Lock()
		a4 := kb.unitAttempts["chats/c4"]
		a5 := kb.unitAttempts["chats/c5"]
		a1 := kb.unitAttempts["chats/c1"]
		kb.mu.Unlock()
		if a4 != 0 || a5 != 0 {
			t.Fatalf("expected immediate abort after 3 consecutive timeouts, but c4=%d c5=%d", a4, a5)
		}
		if a1 != 1 {
			t.Fatalf("expected no retry after 3 consecutive timeouts, c1 attempts=%d", a1)
		}
	})

	t.Run("list_timeout_fails_day_immediately", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1")
		kb.recentBlock = true
		c, st := newTimeoutTestCurator(t, kb)

		_, err := c.RunDaily(context.Background(), day, false)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("kb.recent timeout err = %v, want ErrDailyStage1ReadTimeout", err)
		}
		if dc, derr := st.DoneCount(); derr != nil || dc != 0 {
			t.Fatalf("DoneCount = %d (err=%v), want 0", dc, derr)
		}

		kb2, _ := synthTimeoutKBEntries(day, "c1")
		kb2.listBlock["recordings"] = true
		c2, _ := newTimeoutTestCurator(t, kb2)
		_, err = c2.RunDaily(context.Background(), day, false)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("kb.list:recordings timeout err = %v, want ErrDailyStage1ReadTimeout", err)
		}
	})

	t.Run("parent_cancel_is_not_classified_as_timeout", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2")
		kb.unitTimeouts["chats/c1"] = 5
		c, _ := newTimeoutTestCurator(t, kb)
		c.Stage1ReadTimeout = 5 * time.Second // long budget so parent cancel wins first

		ctx, cancel := context.WithCancel(context.Background())
		kb.onGet = func(_ context.Context, kind, id string) {
			if kind == "chats" && id == "c1" {
				go func() {
					time.Sleep(15 * time.Millisecond)
					cancel()
				}()
			}
		}

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("parent cancel err = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("parent cancel must NOT be classified as ErrDailyStage1ReadTimeout: %v", err)
		}
	})
}
