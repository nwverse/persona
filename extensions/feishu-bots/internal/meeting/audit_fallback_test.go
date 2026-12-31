package meeting

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestCalendarFailureAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
		legacy bool
	}{
		{"restart", time.Minute, false}, {"clockRollback", -time.Minute, false}, {"legacySequence", -time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st := openDedupStore(t, dir)
			srv, _ := failedJoinServer(t, 121014, "new failure")
			_, client, bot, _ := newFailedHistoryManager(t, srv)
			start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
			old := start.Add(time.Hour)
			rec := store.MeetingRecord{ID: "mt_previous", BotID: bot.ID, MeetingNo: "123456789", CalendarEventID: "slot", CalendarStartAt: start, CalendarAttemptSeq: 50, JoinedAt: old, EndedAt: old, Status: "failed", Error: "previous"}
			if _, err := st.SaveFailedMeetingAttempt(rec); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "state.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			key := []byte(`"calendar_attempt_seq"`)
			if bytes.Contains(raw, key) {
				t.Error("process sequence persisted")
			} else if tc.legacy {
				// Simulate a file written by 0.1.30.
				raw = bytes.Replace(raw, []byte(`"calendar_event_id"`), []byte(`"calendar_attempt_seq":50,"calendar_event_id"`), 1)
				if !bytes.Contains(raw, key) {
					t.Fatal("missing legacy fixture")
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			st = openDedupStore(t, dir)
			mgr := NewManager(st, nil, nil)
			now := old.Add(tc.offset)
			mgr.now = func() time.Time { return now }
			_, err = mgr.JoinByNumberWithOptions(context.Background(), bot, client, rec.MeetingNo, "", "", JoinOptions{CalendarEventID: rec.CalendarEventID, CalendarStartAt: start})
			if err == nil || !strings.Contains(err.Error(), "new failure") {
				t.Fatalf("join: %v", err)
			}
			rows := openDedupStore(t, dir).ListMeetings("")
			if len(rows) != 1 || rows[0].ID != rec.ID || rows[0].Error != err.Error() || !rows[0].EndedAt.Equal(now) || !rows[0].JoinedAt.Equal(now) {
				t.Fatalf("want same row updated at %v, got %+v", now, rows)
			}
		})
	}
}

func TestAuditCalendarFailureNeverFallsBackToAppend(t *testing.T) {
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	srv, joins := failedJoinServer(t, 121014, "new failure")
	_, client, bot, _ := newFailedHistoryManager(t, srv)
	start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	seedFinishedMeetings(t, st, start)
	rec := store.MeetingRecord{ID: "mt_previous", BotID: bot.ID, MeetingNo: "123456789", CalendarEventID: "slot", CalendarStartAt: start, JoinedAt: start, EndedAt: start, Status: "failed", Error: "previous"}
	if err := st.SaveMeeting(rec); err != nil {
		t.Fatal(err)
	}
	// Block the atomic rename, then restore the file synchronously when
	// the manager reports the write error. A fallback append can now succeed.
	path := filepath.Join(dir, "state.json")
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	failures := 0
	mgr := NewManager(st, nil, func(format string, args ...any) {
		if !strings.Contains(fmt.Sprintf(format, args...), "write state.json") {
			return
		}
		failures++
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	})
	mgr.now = func() time.Time { return start.Add(time.Minute) }
	_, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, rec.MeetingNo, "", "", JoinOptions{CalendarEventID: rec.CalendarEventID, CalendarStartAt: start})
	if err == nil || joins.Load() != 1 || failures != 1 {
		t.Fatalf("joins=%d write failures=%d error=%v", joins.Load(), failures, err)
	}
	for _, s := range []*store.Store{st, openDedupStore(t, dir)} {
		checkFullHistory(t, s, rec.ID)
		if row, _ := s.FindMeeting(bot.ID, rec.ID); row.Error != rec.Error || !row.EndedAt.Equal(start) {
			t.Fatal("failed write changed original row")
		}
	}
}
