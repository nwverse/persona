package store

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAuditWeakRetryPreservesStrongCalendarID(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	for i, event := range []string{"A", "", "B"} {
		_, err := s.SaveFailedMeetingAttempt(failedCalendarAttempt("bot", event, "123456789", at, "failed", at.Add(time.Duration(i)*time.Minute)))
		if err != nil {
			t.Fatal(err)
		}
	}
	rows := s.ListMeetings("bot")
	ids := map[string]string{}
	for _, r := range rows {
		ids[r.CalendarEventID] = r.ID
	}
	if len(rows) != 2 || ids["A"] == "" || ids["B"] == "" || ids["A"] == ids["B"] {
		t.Fatalf("distinct event lost: %v", ids)
	}
}

func TestAuditOldFailureArrivesLast(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	newer := failedCalendarAttempt("bot", "A", "123456789", at, "new", at.Add(time.Minute))
	older := failedCalendarAttempt("bot", "A", "123456789", at, "old", at)
	ready, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() { close(ready); <-release; _, err := s.SaveFailedMeetingAttempt(older); result <- err }()
	<-ready
	first, err := s.SaveFailedMeetingAttempt(newer)
	close(release)
	lateErr := <-result
	if err != nil || lateErr != nil {
		t.Fatalf("save: %v / %v", err, lateErr)
	}
	rows := s.ListMeetings("bot")
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].Error != "new" || !rows[0].EndedAt.Equal(newer.EndedAt) {
		t.Fatal("late write replaced a newer failure")
	}
}

func TestAuditConcurrentFailureAndRollback(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	r := failedCalendarAttempt("bot", "A", "123456789", at, "first", at)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := s.SaveFailedMeetingAttempt(r); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	rows := s.ListMeetings("bot")
	if len(rows) != 1 {
		t.Fatalf("rows=%d", len(rows))
	}
	savedPath := s.path
	s.path = filepath.Join(dir, "missing", "state.json")
	r.Error = "retry"
	r.EndedAt = at.Add(time.Minute)
	r.JoinedAt = r.EndedAt
	_, err = s.SaveFailedMeetingAttempt(r)
	s.path = savedPath
	if err == nil || s.ListMeetings("bot")[0].Error != "first" {
		t.Fatal("failed persistence changed history")
	}
	saved, err := s.SaveFailedMeetingAttempt(r)
	if err != nil || saved.ID != rows[0].ID {
		t.Fatalf("retry forked record: %v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.ListMeetings("bot"); len(got) != 1 || got[0].Error != "retry" {
		t.Fatal("durable state diverged")
	}
}

func TestCalendarAttemptSequenceBeatsLaterEndTime(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	newer := failedCalendarAttempt("bot", "A", "123456789", at, "new", at.Add(time.Minute))
	older := failedCalendarAttempt("bot", "A", "123456789", at, "old", at.Add(2*time.Minute))
	newer.ID = "mt_new"
	newer.CalendarAttemptSeq = 2
	older.CalendarAttemptSeq = 1
	for _, r := range []MeetingRecord{newer, older} {
		if _, err := s.SaveFailedMeetingAttempt(r); err != nil {
			t.Fatal(err)
		}
	}
	rows := s.ListMeetings("bot")
	if len(rows) != 1 || rows[0].ID != newer.ID || rows[0].Error != "new" || !rows[0].EndedAt.Equal(newer.EndedAt) {
		t.Fatal("later end time overrode attempt order")
	}
}
