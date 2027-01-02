package work

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
)

func newReceiptTestState(now time.Time) (*State, *[]string) {
	var logs []string
	s := New(
		WithJudging(&roundbind.Judging{}),
		WithClock(func() time.Time { return now }),
		WithLogf(func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }),
	)
	return s, &logs
}

func TestReceiptIsReservedWithItsWork(t *testing.T) {
	start := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	s, logs := newReceiptTestState(start)
	todo := todobook.Todo{ID: "task-1", CreatedAt: start}

	_, first, leave1, ok := s.ReserveReceipt(context.Background(), todo, false)
	if !ok {
		t.Fatal("first settlement did not reserve its receipt")
	}
	if !first.since.Equal(start) || first.worked {
		t.Fatalf("receipt read %+v, want Since=%v Worked=false", first, start)
	}
	if first.reserved.IsZero() {
		t.Fatal("reservation has no time")
	}
	if !s.cfg.judging.Has("task-1") {
		t.Fatal("Track did not count the active settlement")
	}

	// A later work start supersedes an older reservation; an inverted comparison rejects that takeover.
	newerStart := start.Add(3 * time.Minute)
	olderReserved := start.Add(30 * time.Second)
	s.mu.Lock()
	s.working["task-1"] = newerStart
	s.receipted["task-1"] = olderReserved
	s.mu.Unlock()
	s.cfg.now = func() time.Time { return newerStart }
	_, newer, leaveNewer, ok := s.ReserveReceipt(context.Background(), todo, false)
	if !ok {
		t.Fatalf("new work did not take the reserve: %q", strings.Join(*logs, "\n"))
	}
	if !newer.since.Equal(newerStart) {
		t.Fatalf("new receipt since %v, want %v", newer.since, newerStart)
	}
	if s.ReleaseReceipt("task-1", olderReserved) {
		t.Fatal("old release deleted the new reservation")
	}
	if !s.ReleaseReceipt("task-1", newer.reserved) {
		t.Fatal("new reservation is not the stored value")
	}
	leaveNewer()
	// Restore the equal-time stretch for the duplicate assertion below.
	s.mu.Lock()
	delete(s.working, "task-1")
	s.receipted["task-1"] = start
	s.mu.Unlock()
	s.cfg.now = func() time.Time { return start }

	// A second settlement for the same round is refused while the first reservation is live; the rejection is
	// observable through ok and the retained reservation, not a diagnostic line.
	_, secondReceipt, _, ok := s.ReserveReceipt(context.Background(), todo, false)
	if ok {
		t.Fatalf("second settlement reserved the same stretch: %+v", secondReceipt)
	}
	if got, exists := s.ReceiptAt("task-1"); !exists || !got.Equal(first.reserved) {
		t.Fatalf("rejected settlement changed the reservation: at=%v exists=%v, want %v", got, exists, first.reserved)
	}
	if !s.cfg.judging.Has("task-1") {
		t.Fatal("rejected settlement changed the judging count")
	}
	leave1()
	if s.cfg.judging.Has("task-1") {
		t.Fatal("leave did not end the Track")
	}

	// After the failed second look releases the reservation, the next acquisition succeeds.
	if !s.ReleaseReceipt("task-1", first.reserved) {
		t.Fatal("release of the live reservation failed")
	}
	next := start.Add(time.Minute)
	s.cfg.now = func() time.Time { return next }
	_, second, leave2, ok := s.ReserveReceipt(context.Background(), todo, false)
	if !ok {
		t.Fatal("next acquisition after release was refused")
	}
	if !second.reserved.Equal(next) {
		t.Fatalf("reserved %v, want %v", second.reserved, next)
	}
	leave2()

	// Missed turn while another judge owns the task: judging refuses it.
	judgeCtx, judgeLeave, judged := s.cfg.judging.Track(context.Background(), "task-1")
	if !judged {
		t.Fatal("setup judge Track failed")
	}
	if _, _, _, ok := s.ReserveReceipt(judgeCtx, todo, true); ok {
		t.Fatal("missed reserve ignored the active judge")
	}
	judgeLeave()

	// Missed turn for a new work start takes the reserve; the old release cannot delete the new value.
	newStart := start.Add(2 * time.Minute)
	oldReserved := start.Add(30 * time.Second)
	s.mu.Lock()
	s.working["task-1"] = newStart
	s.receipted["task-1"] = oldReserved
	s.mu.Unlock()
	_, missed, leave3, ok := s.ReserveReceipt(context.Background(), todo, true)
	if !ok {
		t.Fatal("missed reserve for new work was refused without a judge")
	}
	if !missed.since.Equal(newStart) || !missed.worked {
		t.Fatalf("missed receipt %+v did not read the new stretch %v", missed, newStart)
	}
	if s.ReleaseReceipt("task-1", oldReserved) {
		t.Fatal("old release deleted the new reservation")
	}
	if !s.ReleaseReceipt("task-1", missed.reserved) {
		t.Fatal("new reservation is not the stored value")
	}
	leave3()
}

func TestRecheckClaimKeepsEarliest(t *testing.T) {
	s, _ := newReceiptTestState(time.Now())
	ref := SessionRef{MachineID: "box", SessionID: "sess"}
	at1 := time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC)
	at2 := at1.Add(time.Minute)

	release1, ok := s.ClaimRecheck(ref, at1, false)
	if !ok {
		t.Fatal("first recheck claim rejected")
	}
	if _, ok := s.ClaimRecheck(ref, at2, false); ok {
		t.Fatal("later deadline replaced the earliest claim")
	}
	s.mu.Lock()
	got := s.limitLooks[ref]
	s.mu.Unlock()
	if !got.Equal(at1) {
		t.Fatalf("earliest claim = %v, want %v", got, at1)
	}

	release3, ok := s.ClaimRecheck(ref, at2, true)
	if !ok {
		t.Fatal("superseding persisted timer rejected")
	}
	release1() // stale callback must not remove the replaced claim
	s.mu.Lock()
	got = s.limitLooks[ref]
	_, present := s.limitLooks[ref]
	s.mu.Unlock()
	if !present || !got.Equal(at2) {
		t.Fatalf("replaced claim = %v present=%v", got, present)
	}
	release3()
	s.mu.Lock()
	_, present = s.limitLooks[ref]
	s.mu.Unlock()
	if present {
		t.Fatal("matching release did not remove the claim")
	}

	// A release that no longer names the claim is a no-op even after a later claim exists.
	release4, _ := s.ClaimRecheck(ref, at1, false)
	_, _ = s.ClaimRecheck(ref, at2, true)
	release4()
	s.mu.Lock()
	got, present = s.limitLooks[ref]
	s.mu.Unlock()
	if !present || !got.Equal(at2) {
		t.Fatalf("stale release removed the replacement claim: %v present=%v", got, present)
	}
}

func TestRecoveredWorkDoesNotReplaceLiveStart(t *testing.T) {
	base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	live := base.Add(time.Minute)
	s := New()
	s.mu.Lock()
	s.working["task-1"] = live
	s.mu.Unlock()

	got := s.ResumeWork("task-1", base)
	if !got.Equal(live) {
		t.Fatalf("recovery overwrote live start: got %v want %v", got, live)
	}
	if stored := s.WorkStarted("task-1"); !stored.Equal(live) {
		t.Fatalf("stored work moved to %v, want %v", stored, live)
	}

	// A missing key backfills the receipt's work time and persists it.
	fresh := New()
	backfilled := fresh.ResumeWork("task-2", base)
	if !backfilled.Equal(base) {
		t.Fatalf("missing stretch returned %v, want %v", backfilled, base)
	}
	if stored := fresh.WorkStarted("task-2"); !stored.Equal(base) {
		t.Fatalf("backfill did not store %v (got %v)", base, stored)
	}
}

func TestOutcomeClaimWindow(t *testing.T) {
	base := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	s := New()
	if !s.ClaimOutcome("task-1", base, base) {
		t.Fatal("first outcome claim rejected")
	}
	if s.ClaimOutcome("task-1", base, base.Add(time.Hour)) {
		t.Fatal("same completion claimed twice inside the window")
	}
	expired := base.Add(outcomeKeep + time.Minute)
	if !s.ClaimOutcome("task-2", base, expired) {
		t.Fatal("new completion claim rejected after expiry")
	}
	if !s.ClaimOutcome("task-1", base, expired) {
		t.Fatal("expired completion key was not reclaimable")
	}
	if !s.ClaimOutcome("task-1", base.Add(time.Hour), expired) {
		t.Fatal("a different doneAt is a different completion key")
	}
}
