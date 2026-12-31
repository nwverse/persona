package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func TestH02_MultiDayCancelBeatsRefusedNoFirstDaySkip(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("c1", "2025-05-01", []string{"10:00 A: first day message long enough for admission"}, "")
	kb.addDay("c1", "2025-05-02", []string{"10:00 A: second day message long enough for admission"}, "")
	q := hs.TypedQueue()
	for _, it := range []QueueItem{
		{Chat: "c1", Day: "2025-05-01", Fingerprint: "fp1", Era: EraHistory, Kind: QueueKindEnqueued},
		{Chat: "c1", Day: "2025-05-02", Fingerprint: "fp2", Era: EraHistory, Kind: QueueKindEnqueued},
	} {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		calls.Add(1)
		// Cancel context AND return ErrRefused simultaneously on the multi-day composite!
		cancel()
		return "", model.ErrRefused
	})

	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }

	rep, err := RunExecute(ctx, ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("RunExecute: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	if rep.SkippedByRefusal != 0 || rep.Acked != 0 {
		t.Fatalf("H02 violation: SkippedByRefusal=%d Acked=%d, want 0/0 when ctx canceled on multi-day pack", rep.SkippedByRefusal, rep.Acked)
	}
	for _, oc := range rep.Outcomes {
		if oc.Reason == skipReasonModelRefused {
			t.Fatalf("H02 violation: day %s marked %s despite ctx cancellation", oc.Day, oc.Reason)
		}
		if oc.Status != "skipped" {
			t.Fatalf("day %s status = %q, want skipped", oc.Day, oc.Status)
		}
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("H02 violation: pending queue len = %d, want 2 (no day may be Acked)", len(pending))
	}
	var doneRecords []ExtractDoneRecord
	if err := hs.ExtractDoneLog().Stream(func(line []byte) error {
		var rec ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		doneRecords = append(doneRecords, rec)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(doneRecords) != 0 {
		t.Fatalf("H02 violation: extract-done log has %d record(s), want 0: %+v", len(doneRecords), doneRecords)
	}
}

func TestH06_DeferredFlushUnderActiveTxnDoesNotAckQueue(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("c1", "2025-05-10", []string{"10:00 A: Prefer dark mode on every workstation."}, "")
	q := hs.TypedQueue()
	if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: "2025-05-10", Fingerprint: "fp10", Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
		t.Fatal(err)
	}

	sink := &deferredFlushSink{}
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		return `{"observations":[{"facet":"preference","text":"Prefer dark mode on every workstation.","evidence":[{"n":1,"quote":"Prefer dark mode on every workstation.","speaker":"A"}]}]}`, nil
	})

	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Sink = sink
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if sink.flushCalls.Load() == 0 {
		t.Fatalf("expected FlushHistory to be invoked")
	}
	if rep.Acked != 0 {
		t.Fatalf("H06 violation: Acked = %d, want 0 when FlushHistory defers (returns false,nil with pending bytes)", rep.Acked)
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("H06 violation: pending len = %d, want 1 (must remain unacked until durable save)", len(pending))
	}
}

type deferredFlushSink struct {
	committed  atomic.Int64
	flushCalls atomic.Int64
}

func (s *deferredFlushSink) CommitHistoryUnit(_ context.Context, p *UnitProjection, _ RunMode) error {
	if p != nil && len(p.Entries) > 0 {
		s.committed.Add(int64(len(p.Entries)))
	}
	return nil
}

func (s *deferredFlushSink) PendingHistoryBytes() int64 {
	if s.committed.Load() > 0 {
		return 512
	}
	return 0
}

func (s *deferredFlushSink) NeedsHistoryPublish() bool {
	return s.committed.Load() > 0
}

func (s *deferredFlushSink) FlushHistory() (bool, error) {
	s.flushCalls.Add(1)
	// Simulates Store.TxnActive(): deferred without error while bytes remain pending.
	return false, nil
}

func TestH08_RepackAfterFreshReadAndFingerprintVerify(t *testing.T) {
	t.Run("repacks_when_fresh_read_exceeds_8k_budget", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		// Each day is ~5000 tokens (~20000 ASCII chars); together ~10000 > 8000 DefaultPackMaxBodyTokens.
		// Enqueue with stale small Tokens=500 so scan-time packing bundles both days into 1 work item!
		bigBody := strings.Repeat("harbor deploy status report ", 750) // ~21000 chars -> ~5250 tokens
		kb := newFakeKB()
		kb.addDay("c1", "2025-06-01", []string{"10:00 A: " + bigBody}, "")
		kb.addDay("c1", "2025-06-02", []string{"10:00 A: " + bigBody}, "")
		q := hs.TypedQueue()
		for _, it := range []QueueItem{
			{Chat: "c1", Day: "2025-06-01", Fingerprint: "fp-big-1", Era: EraHistory, Kind: QueueKindEnqueued},
			{Chat: "c1", Day: "2025-06-02", Fingerprint: "fp-big-2", Era: EraHistory, Kind: QueueKindEnqueued},
		} {
			if _, err := q.EnqueueIfNew(it); err != nil {
				t.Fatal(err)
			}
		}

		var calls atomic.Int32
		var maxCallLines atomic.Int32
		caller := funcCaller(func(_ context.Context, req ContractRequest) (string, error) {
			calls.Add(1)
			var in schema.DailyInput
			if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
				return "", err
			}
			n := int32(len(in.Lines))
			for {
				cur := maxCallLines.Load()
				if n <= cur || maxCallLines.CompareAndSwap(cur, n) {
					break
				}
			}
			return `{"observations":[],"facts":[]}`, nil
		})

		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("H08 violation: model calls = %d, want 2 (re-packed after fresh read exceeded 8K budget)", calls.Load())
		}
		if maxCallLines.Load() != 1 {
			t.Fatalf("H08 violation: expected each re-packed call to carry 1 day (1 line), got max %d lines", maxCallLines.Load())
		}
		if rep.Shadow != 2 || rep.DoneMarked != 2 {
			t.Fatalf("shadow/done = %d/%d, want 2/2", rep.Shadow, rep.DoneMarked)
		}
	})

	t.Run("fails_closed_on_canonical_sha256_fingerprint_drift", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		origMsgs := []KBMessage{{N: 1, Text: "10:00 A: original message content for fp check"}}
		origFP := FingerprintDay("c1", "2025-06-05", CanonicalDayLines(origMsgs), time.Time{}).Fingerprint
		// Mutate message on disk after scan/enqueue!
		kb := newFakeKB()
		kb.addDay("c1", "2025-06-05", []string{"10:00 A: mutated message content on disk"}, "")
		q := hs.TypedQueue()
		if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: "2025-06-05", Fingerprint: origFP, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int32
		caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
			calls.Add(1)
			return `{"observations":[],"facts":[]}`, nil
		})

		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("H08 violation: model calls = %d, want 0 on fingerprint drift", calls.Load())
		}
		if rep.Acked != 0 || len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "error" || !strings.Contains(rep.Outcomes[0].Error, "fingerprint mismatch") {
			t.Fatalf("H08 violation: expected fingerprint mismatch error without Ack, got rep=%+v", rep)
		}
	})
}

func TestH09_RateLimitDoesNotBisectAndMidBisectCancelStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "rate_limited_429", err: model.ErrRateLimited},
		{name: "paused", err: model.ErrPaused},
		{name: "unavailable", err: model.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kb := newFakeKB()
			q := hs.TypedQueue()
			for i := 1; i <= 4; i++ {
				day := fmt.Sprintf("2025-07-%02d", i)
				kb.addDay("c1", day, []string{"10:00 A: day content long enough to pass admission " + day}, "")
				if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: day, Fingerprint: "fp-" + day, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
					t.Fatal(err)
				}
			}

			var calls atomic.Int32
			caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
				calls.Add(1)
				return "", tc.err
			})

			cfg := DefaultExecConfig()
			cfg.Mode = ModeShadow
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.MaxUnitsPerRun = 10
			cfg.MemorySample = func() int64 { return 10 }
			cfg.Sleep = func(context.Context, time.Duration) error { return nil }

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("H09 violation (%s): model calls = %d, want 1 (must NOT bisect on transient/rate-limit error)", tc.name, calls.Load())
			}
			if rep.Acked != 0 {
				t.Fatalf("H09 violation (%s): Acked = %d, want 0", tc.name, rep.Acked)
			}
			pending, err := q.Pending()
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 4 {
				t.Fatalf("H09 violation (%s): pending len = %d, want 4", tc.name, len(pending))
			}
		})
	}

	t.Run("mid_bisect_cancel_stops_right_subtree", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		q := hs.TypedQueue()
		for i := 1; i <= 4; i++ {
			day := fmt.Sprintf("2025-08-%02d", i)
			kb.addDay("c1", day, []string{"10:00 A: day content long enough to pass admission " + day}, "")
			if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: day, Fingerprint: "fp-" + day, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
				t.Fatal(err)
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
			n := calls.Add(1)
			if n == 1 {
				// Bisectable content error on 4-day pack -> splits into left [1..2] and right [3..4].
				return "", errors.New("truncated composite response")
			}
			// On left subtree call, cancel ctx so right subtree MUST NOT run!
			cancel()
			return "", context.Canceled
		})

		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }

		rep, err := RunExecute(ctx, ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("RunExecute: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("H09 violation: model calls = %d, want 2 (1 composite + 1 canceled left subtree; right subtree must not execute)", calls.Load())
		}
		if rep.Acked != 0 {
			t.Fatalf("H09 violation: Acked = %d, want 0", rep.Acked)
		}
		// H14: even when bisect stops early on cancellation, parent + left calls reconcile!
		outcomeCalls := 0
		for _, oc := range rep.Outcomes {
			outcomeCalls += oc.ModelCalls
		}
		if outcomeCalls != rep.ModelCalls || rep.ModelCalls != 2 {
			t.Fatalf("H14 violation: mid-bisect cancel sum(outcome.ModelCalls)=%d rep.ModelCalls=%d, want 2/2", outcomeCalls, rep.ModelCalls)
		}
	})
}

func TestH13_DuplicateDayMultipleFingerprintsNeverPackTogether(t *testing.T) {
	// 1. Unit check on buildChatDayPacks: same chat & same Day with two fingerprints
	//    must split into 2 distinct packs so dayIdxByDay[day] never collides.
	cands := []packCandidate{
		{
			Ranked: RankedQueueItem{Item: QueueItem{Chat: "dup-chat", Day: "2025-09-01", Fingerprint: "fp-a", Era: EraHistory}},
			Day:    KBDay{Day: "2025-09-01", Messages: []KBMessage{{N: 1, Text: "09:00 A: first fingerprint version of day"}}},
			Tokens: 20,
		},
		{
			Ranked: RankedQueueItem{Item: QueueItem{Chat: "dup-chat", Day: "2025-09-01", Fingerprint: "fp-b", Era: EraHistory}},
			Day:    KBDay{Day: "2025-09-01", Messages: []KBMessage{{N: 1, Text: "09:00 A: second fingerprint version of day"}}},
			Tokens: 20,
		},
		{
			Ranked: RankedQueueItem{Item: QueueItem{Chat: "dup-chat", Day: "2025-09-02", Fingerprint: "fp-c", Era: EraHistory}},
			Day:    KBDay{Day: "2025-09-02", Messages: []KBMessage{{N: 1, Text: "09:00 A: next distinct calendar day"}}},
			Tokens: 20,
		},
	}
	packs := buildChatDayPacks(cands, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
	if len(packs) != 2 {
		t.Fatalf("H13 violation: expected 2 packs ([fp-a], [fp-b, fp-c]) so duplicate day never collides, got %d", len(packs))
	}
	for pi, pk := range packs {
		seenDay := map[string]bool{}
		for _, d := range pk.Days {
			if seenDay[d.Ranked.Item.Day] {
				t.Fatalf("H13 violation: pack %d contains duplicate day %s", pi, d.Ranked.Item.Day)
			}
			seenDay[d.Ranked.Item.Day] = true
		}
	}

	// 2. End-to-end RunExecute: two queued fingerprints for the same day both run
	//    and write distinct archive keys without overwriting each other.
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("dup-chat", "2025-09-01", []string{"09:00 A: Same day message long enough for admission."}, "")
	q := hs.TypedQueue()
	for _, fp := range []string{"fp-dup-1", "fp-dup-2"} {
		if _, err := q.EnqueueIfNew(QueueItem{Chat: "dup-chat", Day: "2025-09-01", Fingerprint: fp, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		calls.Add(1)
		return `{"observations":[],"facts":[]}`, nil
	})
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute dup-day: %v", err)
	}
	if calls.Load() != 2 || rep.Shadow != 2 || rep.Archived != 2 || rep.DoneMarked != 2 {
		t.Fatalf("H13 violation: duplicate-day multi-fingerprint execution wrong: calls=%d rep=%+v", calls.Load(), rep)
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	if err := arch.StreamMonth("2025-09", func(e RawEntry) error {
		keys[e.Key] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("H13 violation: expected 2 distinct archived keys for same-day multi-fingerprint items, got %d (%v)", len(keys), keys)
	}
}
