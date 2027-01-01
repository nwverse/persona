package meeting

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func seedFinishedMeetings(t *testing.T, st *store.Store, start time.Time) {
	t.Helper()
	for i := 0; i < 99; i++ {
		id := fmt.Sprintf("mt_finished_%d", i)
		at := start.Add(time.Duration(i-100) * time.Hour)
		if err := st.SaveMeeting(store.MeetingRecord{ID: id, BotID: "bot1", Status: "ended", JoinedAt: at, EndedAt: at.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMeetingTranscript(id, store.TranscriptEntry{At: at, Text: id}); err != nil {
			t.Fatal(err)
		}
	}
}

func checkFullHistory(t *testing.T, st *store.Store, failedID string) {
	t.Helper()
	rows := st.ListMeetings("")
	if len(rows) != 100 {
		t.Fatalf("got %d rows, want 100", len(rows))
	}
	failures := 0
	for _, row := range rows {
		if row.Status == "failed" {
			failures++
		}
	}
	if failures != 1 {
		t.Errorf("got %d failures, want one", failures)
	}
	if row, ok := st.FindMeeting("bot1", failedID); !ok || row.Status != "failed" {
		t.Errorf("missing original failure %s", failedID)
	}
	for i := 0; i < 99; i++ {
		id := fmt.Sprintf("mt_finished_%d", i)
		if row, ok := st.FindMeeting("bot1", id); !ok || row.Status != "ended" {
			t.Fatalf("lost %s", id)
		}
		lines, err := st.LoadAllMeetingTranscript(id)
		if err != nil || len(lines) != 1 || lines[0].Text != id {
			t.Fatalf("lost transcript for %s: %v", id, err)
		}
	}
}

func TestCalendarHistorySurvives120FailedJoins(t *testing.T) {
	srv, joins := failedJoinServer(t, 121014, "not started")
	mgr, client, bot, st := newFailedHistoryManager(t, srv)
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	seedFinishedMeetings(t, st, start)
	now := start
	mgr.now = func() time.Time { return now }
	var id string
	for i := 0; i < 120; i++ {
		now = start.Add(time.Duration(i) * 5 * time.Minute)
		if i == 119 {
			last, _ := failedJoinServer(t, 121014, "latest failure")
			client = client.WithBaseURL(last.URL)
		}
		rec, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "123456789", "", "", JoinOptions{CalendarEventID: "slot", CalendarStartAt: start})
		if err == nil || rec.Status != "failed" {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if i == 0 {
			id = rec.ID
		}
	}
	if joins.Load() != 119 {
		t.Fatalf("first server received %d calls", joins.Load())
	}
	checkFullHistory(t, st, id)
	row, _ := st.FindMeeting(bot.ID, id)
	if !row.EndedAt.Equal(now) || !row.JoinedAt.Equal(now) || !strings.Contains(row.Error, "latest failure") {
		t.Fatalf("stale row: %+v", row)
	}
}
