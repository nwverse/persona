package curate

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type failingAfterUsageModel struct {
	err error
}

func (m *failingAfterUsageModel) Complete(_ context.Context, _ model.Request) (model.Response, error) {
	return model.Response{}, m.err
}

type failingDaySource struct {
	kbsrc.Source
	err error
}

func (f *failingDaySource) Day(_ context.Context, _, _ string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, f.err
}

// TestRunDailyFailureZeroWritesEmitsZeroPublishAndSnapshotMatchesDisk proves that
// when a daily pass aborts after poisoning the in-memory transaction with zero
// durable writes (no pause, no usage note), rollback emits 0 Publish() calls,
// the live snapshot already matches reloaded disk state, and lazy sidecar reads
// remain operational on both states.
func TestRunDailyFailureZeroWritesEmitsZeroPublishAndSnapshotMatchesDisk(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	c.Live = &Live{}

	c.St.Lock()
	c.St.S.Entries["e-lazy-noop-1"] = &entry.Entry{
		ID: "e-lazy-noop-1", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
		Text: "Use staged checks before releasing orchard builds", Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/meadow-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "check early"},
			{Source: entry.SrcChat, Ref: "chats/meadow-2", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", Quote: "check twice"},
		},
		MemberSummary: &entry.MemberSummary{
			Resolved: 2, AllTagged: true,
		},
	}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatalf("Save seed: %v", err)
	}
	if _, err := c.St.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		c.St.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	c.St.Unlock()
	_ = c.St.Close()

	serveSt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	t.Cleanup(func() { _ = serveSt.Close() })
	c.St = serveSt
	c.St.Lock()
	c.Publish()
	c.St.Unlock()

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	reloadsBefore := c.St.TxnReloads()
	// Fail during KB read with a transient timeout (pause == nil, noted == 0) after
	// poisoning the daily transaction, matching the production KB read-timeout path.
	c.Src = &failingDaySource{Source: c.Src, err: context.DeadlineExceeded}
	_, err = c.RunDaily(context.Background(), ckptDay, false)
	if err == nil {
		t.Fatal("expected RunDaily to fail on KB read timeout")
	}
	if c.St.TxnReloads() <= reloadsBefore {
		t.Fatalf("expected poisoned daily transaction to trigger ReloadFromDiskLocked (reloads %d -> %d)", reloadsBefore, c.St.TxnReloads())
	}

	if got := publishCalls.Load(); got != 0 {
		t.Fatalf("Publish() calls on zero-write daily failure = %d, want 0", got)
	}

	// Prove live snapshot equals reloaded disk state and lazy reads still work on both.
	snap := c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		t.Fatal("live snapshot is nil after rollback")
	}
	c.St.Lock()
	defer c.St.Unlock()
	if len(snap.State.Entries) != len(c.St.S.Entries) {
		t.Fatalf("live entries=%d != disk entries=%d", len(snap.State.Entries), len(c.St.S.Entries))
	}
	for id, diskE := range c.St.S.Entries {
		liveE := snap.State.Entries[id]
		if liveE == nil {
			t.Fatalf("entry %s missing from live snapshot", id)
		}
		liveEv := snap.State.EntryEvidence(liveE)
		diskEv := c.St.S.EntryEvidence(diskE)
		lb, _ := json.Marshal(liveEv)
		db, _ := json.Marshal(diskEv)
		if string(lb) != string(db) {
			t.Fatalf("entry %s evidence mismatch: live=%s disk=%s", id, lb, db)
		}
		if liveE.Text != diskE.Text || liveE.Status != diskE.Status || liveE.Count != diskE.Count {
			t.Fatalf("entry %s core fields differ between live and disk", id)
		}
		if id == "e-lazy-noop-1" {
			if len(liveEv) != 2 {
				t.Fatalf("expected lazy sidecar read on live snapshot to return 2 rows, got %d", len(liveEv))
			}
			ms := snap.State.MemberSummaryOf(liveE)
			if ms == nil || ms.Resolved != 2 || !ms.AllTagged {
				t.Fatalf("expected lazy MemberSummary read on live snapshot to succeed, got %+v", ms)
			}
		}
	}
}

// TestRunDailyFailureWithQuotaPauseEmitsSinglePublish verifies that when a daily
// pass fails with a quota pause (writing pause state to disk), it publishes
// once (never twice).
func TestRunDailyFailureWithQuotaPauseEmitsSinglePublish(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	c.Live = &Live{}
	c.St.Lock()
	c.Publish()
	c.St.Unlock()

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	c.Model = &failingAfterUsageModel{err: &model.RateLimitError{
		StatusCode: 429,
		Message:    "synthetic quota exceeded",
	}}
	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if err == nil || (!strings.Contains(err.Error(), "rate") && !strings.Contains(err.Error(), "quota")) {
		t.Fatalf("expected rate-limit error from RunDaily, got %v", err)
	}
	if got := publishCalls.Load(); got != 1 {
		t.Fatalf("Publish() calls on quota-paused daily failure = %d, want 1", got)
	}
}
