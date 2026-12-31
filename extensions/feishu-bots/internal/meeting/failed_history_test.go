package meeting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func failedJoinServer(t *testing.T, code int, msg string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	joins := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			joins.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": msg})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, joins
}

func newFailedHistoryManager(t *testing.T, srv *httptest.Server) (*Manager, *feishu.Client, store.BotConfig, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	bot := store.BotConfig{ID: "bot1", Name: "Bot One", Enabled: true, AppID: "cli_1", AppSecret: "sec_1"}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(srv.URL)
	return mgr, client, bot, st
}

// Repeated calendar-triggered failures for the same instance reuse one failed
// history row and refresh its error and timestamp.
func TestCalendarFailedJoinAttemptsCollapseToOneHistoryRow(t *testing.T) {
	srv, joins := failedJoinServer(t, 121014, "meeting not started")
	mgr, client, bot, st := newFailedHistoryManager(t, srv)
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	mgr.now = func() time.Time { return start }

	opts := JoinOptions{CalendarEventID: "ev_long_slot", CalendarStartAt: start}
	var firstID string
	for i := 0; i < 3; i++ {
		mgr.now = func() time.Time { return start.Add(time.Duration(i) * 5 * time.Minute) }
		rec, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "123456789", "", "Long Slot", opts)
		if err == nil {
			t.Fatalf("attempt %d expected join error", i)
		}
		if rec.Status != "failed" {
			t.Fatalf("attempt %d status = %q, want failed", i, rec.Status)
		}
		if firstID == "" {
			firstID = rec.ID
		} else if rec.ID != firstID {
			t.Fatalf("attempt %d reused a different record ID %q, want %q", i, rec.ID, firstID)
		}
	}
	if joins.Load() != 3 {
		t.Fatalf("expected 3 join API calls, got %d", joins.Load())
	}

	rows := st.ListMeetings("bot1")
	if len(rows) != 1 {
		t.Fatalf("expected exactly one history row, got %d: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.ID != firstID || row.Status != "failed" {
		t.Fatalf("unexpected row: %+v", row)
	}
	if !row.EndedAt.Equal(start.Add(10 * time.Minute)) {
		t.Fatalf("EndedAt = %v, want latest attempt %v", row.EndedAt, start.Add(10*time.Minute))
	}
	if row.Error == "" {
		t.Fatal("expected the latest error to be stored")
	}
}

// Manual number joins and invite joins carry no calendar identity, so each
// failed attempt keeps its own row (current behavior).
func TestManualAndInviteFailedJoinsKeepSeparateRows(t *testing.T) {
	srv, _ := failedJoinServer(t, 121014, "meeting not started")
	mgr, client, bot, st := newFailedHistoryManager(t, srv)
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)

	for i := 0; i < 2; i++ {
		mgr.now = func() time.Time { return start.Add(time.Duration(i) * time.Minute) }
		if _, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "987654321", "", "Manual", JoinOptions{}); err == nil {
			t.Fatal("expected manual join error")
		}
	}

	invite := feishu.MeetingInvitedEvent{
		CallID:    "call_1",
		MeetingNo: "987654321",
		MeetingID: "vc_1",
		Topic:     "Invited",
	}
	bot.Meeting.AcceptInvites = true
	for i := 0; i < 2; i++ {
		mgr.now = func() time.Time { return start.Add(time.Duration(i) * time.Minute) }
		if _, err := mgr.JoinByInvite(context.Background(), bot, client, invite); err == nil {
			t.Fatal("expected invite join error")
		}
	}

	if rows := st.ListMeetings("bot1"); len(rows) != 4 {
		t.Fatalf("manual and invite failures must not be merged, got %d rows: %+v", len(rows), rows)
	}
}

// Different calendar instances, event ids and bots keep separate failed rows.
func TestCalendarFailedJoinRowsStayDistinct(t *testing.T) {
	srv, _ := failedJoinServer(t, 121014, "meeting not started")
	mgr, client, bot, st := newFailedHistoryManager(t, srv)
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)

	join := func(botID, eventID string, instanceStart, attemptAt time.Time) {
		mgr.now = func() time.Time { return attemptAt }
		b := bot
		b.ID = botID
		if _, err := mgr.JoinByNumberWithOptions(context.Background(), b, client, "123456789", "", "Slot", JoinOptions{
			CalendarEventID: eventID,
			CalendarStartAt: instanceStart,
		}); err == nil {
			t.Fatalf("expected join error for %s/%s", botID, eventID)
		}
	}

	join("bot1", "ev_a", start, start)
	join("bot1", "ev_a", start, start.Add(5*time.Minute)) // same instance: merged
	join("bot1", "ev_b", start, start)                    // different event id
	join("bot1", "ev_a", start.Add(2*time.Hour), start)   // different start time
	join("bot2", "ev_a", start, start)                    // different bot

	rows := st.ListMeetings("")
	if len(rows) != 4 {
		t.Fatalf("expected 4 distinct failed rows, got %d: %+v", len(rows), rows)
	}
}

// After the calendar instance actually starts and a join succeeds, the active
// meeting gets its own new record instead of overwriting the failed row.
func TestSuccessfulCalendarJoinCreatesNewRecordAfterFailures(t *testing.T) {
	var joins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			if joins.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121014, "msg": "meeting not started"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_live_1"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(srv.Close)

	mgr, client, bot, st := newFailedHistoryManager(t, srv)
	mgr.pollInterval = time.Hour
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	mgr.now = func() time.Time { return start }

	opts := JoinOptions{CalendarEventID: "ev_long_slot", CalendarStartAt: start}
	failed, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "123456789", "", "Slot", opts)
	if err == nil {
		t.Fatal("expected failed join before meeting start")
	}
	if failed.Status != "failed" {
		t.Fatalf("status = %q, want failed", failed.Status)
	}

	success, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "123456789", "", "Slot", opts)
	if err != nil {
		t.Fatalf("successful join failed: %v", err)
	}
	if success.ID == failed.ID {
		t.Fatalf("successful join reused failed record ID %q", failed.ID)
	}
	if success.Status != "active" {
		t.Fatalf("success status = %q, want active", success.Status)
	}

	rows := st.ListMeetings("bot1")
	var failedRows, activeRows int
	for _, row := range rows {
		switch row.Status {
		case "failed":
			failedRows++
			if row.ID != failed.ID {
				t.Fatalf("failed row ID changed: %q want %q", row.ID, failed.ID)
			}
		case "active":
			activeRows++
			if row.ID != success.ID {
				t.Fatalf("active row ID = %q want %q", row.ID, success.ID)
			}
		}
	}
	if failedRows != 1 || activeRows != 1 {
		t.Fatalf("expected one failed + one active row, got failed=%d active=%d (all=%+v)", failedRows, activeRows, rows)
	}

	mgr.StopBot(bot.ID)
}
