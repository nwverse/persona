package store

import (
	"fmt"
	"testing"
	"time"
)

func failedCalendarAttempt(botID, eventID, meetingNo string, startAt time.Time, errMsg string, at time.Time) MeetingRecord {
	return MeetingRecord{
		BotID:           botID,
		MeetingNo:       meetingNo,
		CalendarEventID: eventID,
		CalendarStartAt: startAt,
		Status:          "failed",
		Error:           errMsg,
		JoinedAt:        at,
		EndedAt:         at,
	}
}

// A calendar join that fails before the meeting starts (Feishu 121014) is
// retried on every scan. Those attempts must collapse onto one failed row per
// bot + calendar instance so a long-running calendar slot cannot evict real
// meeting history.
func TestSaveFailedMeetingAttemptMergesSameCalendarInstance(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)

	first := failedCalendarAttempt("bot1", "ev_weekly_1", "123456789", start, "code 121014: not started", start)
	saved1, err := st.SaveFailedMeetingAttempt(first)
	if err != nil {
		t.Fatalf("first SaveFailedMeetingAttempt: %v", err)
	}
	if saved1.ID == "" {
		t.Fatal("expected an ID on the first failed attempt")
	}

	secondAt := start.Add(5 * time.Minute)
	second := failedCalendarAttempt("bot1", "ev_weekly_1", "123456789", start, "code 121014: still not started", secondAt)
	saved2, err := st.SaveFailedMeetingAttempt(second)
	if err != nil {
		t.Fatalf("second SaveFailedMeetingAttempt: %v", err)
	}
	if saved2.ID != saved1.ID {
		t.Fatalf("expected the existing failed row ID %q to be reused, got %q", saved1.ID, saved2.ID)
	}

	meetings := st.ListMeetings("bot1")
	if len(meetings) != 1 {
		t.Fatalf("expected exactly one failed row, got %d: %+v", len(meetings), meetings)
	}
	got := meetings[0]
	if got.Error != second.Error {
		t.Fatalf("expected the latest error %q, got %q", second.Error, got.Error)
	}
	if !got.EndedAt.Equal(secondAt) {
		t.Fatalf("expected EndedAt %v (latest attempt), got %v", secondAt, got.EndedAt)
	}
	if !got.JoinedAt.Equal(secondAt) {
		t.Fatalf("expected JoinedAt %v (latest attempt), got %v", secondAt, got.JoinedAt)
	}
	if got.Status != "failed" {
		t.Fatalf("expected status failed, got %q", got.Status)
	}

	// The collapsed row survives reopening.
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rows := st2.ListMeetings("bot1"); len(rows) != 1 || rows[0].ID != saved1.ID || rows[0].Error != second.Error {
		t.Fatalf("reopened store mismatch: %+v", rows)
	}
}

func TestSaveFailedMeetingAttemptKeepsDistinctInstancesApart(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	later := start.Add(2 * time.Hour)

	base := failedCalendarAttempt("bot1", "ev_weekly_1", "123456789", start, "not started", start)
	if _, err := st.SaveFailedMeetingAttempt(base); err != nil {
		t.Fatal(err)
	}

	otherEvent := failedCalendarAttempt("bot1", "ev_weekly_2", "123456789", start, "not started", start)
	if _, err := st.SaveFailedMeetingAttempt(otherEvent); err != nil {
		t.Fatal(err)
	}
	otherStart := failedCalendarAttempt("bot1", "ev_weekly_1", "123456789", later, "not started", later)
	if _, err := st.SaveFailedMeetingAttempt(otherStart); err != nil {
		t.Fatal(err)
	}
	otherBot := failedCalendarAttempt("bot2", "ev_weekly_1", "123456789", start, "not started", start)
	if _, err := st.SaveFailedMeetingAttempt(otherBot); err != nil {
		t.Fatal(err)
	}

	// Without a calendar identity (manual number join or invite), attempts keep
	// creating separate rows exactly as SaveMeeting did.
	manual := MeetingRecord{
		BotID:     "bot1",
		MeetingNo: "987654321",
		Status:    "failed",
		Error:     "code 121014: not started",
		JoinedAt:  start,
		EndedAt:   start,
	}
	if _, err := st.SaveFailedMeetingAttempt(manual); err != nil {
		t.Fatal(err)
	}
	manualAgain := manual
	manualAgain.JoinedAt = start.Add(time.Minute)
	manualAgain.EndedAt = manualAgain.JoinedAt
	if _, err := st.SaveFailedMeetingAttempt(manualAgain); err != nil {
		t.Fatal(err)
	}

	rows := st.ListMeetings("")
	if len(rows) != 6 {
		t.Fatalf("expected 6 distinct rows (4 calendar identities + 2 manual), got %d: %+v", len(rows), rows)
	}
}

// 120 failed retries of one not-started calendar instance must never grow the
// history beyond the single failed row, and previously recorded real meetings
// with transcripts must survive the 100-row cap.
func TestSaveFailedMeetingAttemptDoesNotEvictHistoryOnRepeatedFailures(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 99 real finished meetings, each with a persisted transcript.
	realStart := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 99; i++ {
		id := fmt.Sprintf("mt_real_%03d", i)
		joined := realStart.Add(time.Duration(i) * time.Hour)
		rec := MeetingRecord{
			ID:        id,
			BotID:     "bot1",
			MeetingNo: "111000" + string(rune('0'+i%10)),
			Topic:     "real meeting",
			Status:    "ended",
			JoinedAt:  joined,
			EndedAt:   joined.Add(time.Hour),
		}
		if err := st.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMeetingTranscript(id, TranscriptEntry{Text: "transcript line", At: joined}); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	for i := 0; i < 120; i++ {
		at := start.Add(time.Duration(i) * 5 * time.Minute)
		attempt := failedCalendarAttempt("bot1", "ev_long_slot", "123456789", start, "not started", at)
		if _, err := st.SaveFailedMeetingAttempt(attempt); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}

	rows := st.ListMeetings("bot1")
	if len(rows) != 100 {
		t.Fatalf("expected 99 real rows + 1 collapsed failed row, got %d", len(rows))
	}
	failed := 0
	for _, rec := range rows {
		if rec.Status == "failed" {
			failed++
			if rec.CalendarEventID != "ev_long_slot" {
				t.Fatalf("unexpected failed row event %q", rec.CalendarEventID)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("expected exactly 1 failed row after 120 attempts, got %d", failed)
	}

	// Every real meeting row and its transcript must still be present.
	for i := 0; i < 99; i++ {
		id := fmt.Sprintf("mt_real_%03d", i)
		if _, ok := st.FindMeeting("bot1", id); !ok {
			t.Fatalf("real meeting %s was evicted", id)
		}
		entries, err := st.LoadAllMeetingTranscript(id)
		if err != nil {
			t.Fatalf("transcript for %s unreadable: %v", id, err)
		}
		if len(entries) != 1 {
			t.Fatalf("transcript for %s lost: %d entries", id, len(entries))
		}
	}
}
