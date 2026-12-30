package history

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestUndoJournalLifecycle(t *testing.T) {
	dir := t.TempDir()
	hs, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := LatestPendingUndoJournal(hs, UndoOpReplay); !errors.Is(err, ErrUndoJournalNotFound) {
		t.Fatalf("empty undo dir error = %v, want ErrUndoJournalNotFound", err)
	}

	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	p1 := DefaultUndoJournalPath(hs, "replay", "2025-06", t1)
	p2 := DefaultUndoJournalPath(hs, "replay", "2025-07", t2)
	pOther := DefaultUndoJournalPath(hs, "audit-withdraw", "era-history", t2)

	j1 := &UndoJournal{
		Op:         UndoOpReplay,
		Month:      "2025-06",
		CreatedAt:  t1.Format(time.RFC3339Nano),
		AppliedIDs: []string{"h3-1"},
		Snapshots: []EntrySnapshot{{
			ID:      "h3-1",
			Existed: false,
		}},
	}
	j2 := &UndoJournal{
		Op:         UndoOpReplay,
		Month:      "2025-07",
		CreatedAt:  t2.Format(time.RFC3339Nano),
		AppliedIDs: []string{"h3-2"},
		Snapshots: []EntrySnapshot{{
			ID:      "h3-2",
			Existed: true,
			Entry: &entry.Entry{
				ID:     "h3-2",
				Facet:  entry.World,
				Text:   "Synthetic snapshot text",
				Status: entry.Candidate,
			},
		}},
	}
	jOther := &UndoJournal{
		Op:         UndoOpWithdraw,
		CreatedAt:  t2.Format(time.RFC3339Nano),
		AppliedIDs: []string{"h3-3"},
		Snapshots:  []EntrySnapshot{{ID: "h3-3", Existed: true}},
	}

	for path, j := range map[string]*UndoJournal{p1: j1, p2: j2, pOther: jOther} {
		if err := WriteUndoJournal(path, j); err != nil {
			t.Fatalf("WriteUndoJournal(%s): %v", filepath.Base(path), err)
		}
	}

	gotPath, gotJ, err := LatestPendingUndoJournal(hs, UndoOpReplay)
	if err != nil {
		t.Fatalf("LatestPendingUndoJournal: %v", err)
	}
	if gotPath != p2 || gotJ.Month != "2025-07" {
		t.Fatalf("latest replay journal = (%s, %s), want (%s, 2025-07)", gotPath, gotJ.Month, p2)
	}

	if err := MarkUndoJournalConsumed(gotPath, gotJ, t2.Add(time.Second)); err != nil {
		t.Fatalf("MarkUndoJournalConsumed: %v", err)
	}
	// After consuming j2, latest pending falls back to j1.
	gotPath2, gotJ2, err := LatestPendingUndoJournal(hs, UndoOpReplay)
	if err != nil {
		t.Fatalf("LatestPendingUndoJournal after consume: %v", err)
	}
	if gotPath2 != p1 || gotJ2.Month != "2025-06" {
		t.Fatalf("second latest replay journal = (%s, %s), want (%s, 2025-06)", gotPath2, gotJ2.Month, p1)
	}
}

func TestTypedQueueCleanDryRunApplyAndCompact(t *testing.T) {
	dir := t.TempDir()
	hs, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	items := []QueueItem{
		{Chat: "chat-a", Day: "2025-05-01", Fingerprint: "fp-1", Era: EraHistory, Batch: "b1"},
		{Chat: "chat-a", Day: "2025-06-15", Fingerprint: "fp-2", Era: EraHistory, Batch: "b1"},
		{Chat: "chat-b", Day: "2025-05-10", Fingerprint: "fp-3", Era: EraCurrent, Batch: "b1"},
		{Chat: "chat-c", Day: "2025-07-01", Fingerprint: "fp-4", Era: EraHistory, Batch: "b1"},
	}
	for _, it := range items {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}
	// Ack one item so queue.jsonl has a terminal event to compact.
	if err := q.Ack(items[3]); err != nil {
		t.Fatal(err)
	}

	dryRep, err := q.Clean(CleanQueueOptions{
		Apply:   false,
		Compact: true,
		Reason:  "operator_clean",
		Match: func(it QueueItem) bool {
			return it.Day < "2025-06-01"
		},
	})
	if err != nil {
		t.Fatalf("dry clean: %v", err)
	}
	if dryRep.PendingBefore != 3 || dryRep.SkippedCount != 2 || dryRep.PendingAfter != 1 || dryRep.LinesBefore != 5 || dryRep.CompactedLines != 6 {
		t.Fatalf("unexpected dry report: %+v", dryRep)
	}
	// Dry-run must leave pending untouched.
	pendingAfterDry, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingAfterDry) != 3 {
		t.Fatalf("dry clean mutated pending: got %d, want 3", len(pendingAfterDry))
	}

	applyRep, err := q.Clean(CleanQueueOptions{
		Apply:   true,
		Compact: true,
		Reason:  "operator_clean",
		Match: func(it QueueItem) bool {
			return it.Day < "2025-06-01"
		},
	})
	if err != nil {
		t.Fatalf("apply clean: %v", err)
	}
	if applyRep.PendingBefore != 3 || applyRep.SkippedCount != 2 || applyRep.PendingAfter != 1 || applyRep.CompactedLines != 6 {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}
	pendingAfterApply, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingAfterApply) != 1 || pendingAfterApply[0].Fingerprint != "fp-2" {
		t.Fatalf("unexpected remaining pending: %+v", pendingAfterApply)
	}
	counts, err := q.EventCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.Pending != 1 || counts.EnqueuedEvents != 1 || counts.AckedEvents != 0 || counts.SkippedEvents != 0 {
		t.Fatalf("unexpected compacted counts: %+v", counts)
	}
}
