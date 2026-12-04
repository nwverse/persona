package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func takenAt(kind string, handed time.Time, wait time.Duration) db.WorkEvent {
	return db.WorkEvent{At: handed.Add(wait), SessionID: "conv-x", Kind: handoffTakenEvent,
		Detail: map[string]any{"kind": kind, "handed_at": handed.UTC().Format(time.RFC3339Nano)}}
}

func TestHandoffLatencyWithNothingAnswersNoRows(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	got := summarizeHandoffs(14, now.AddDate(0, 0, -13), now, time.UTC, nil, nil)
	if got.Days != 14 || got.Zone != "UTC" || got.Rows == nil || len(got.Rows) != 0 {
		t.Fatalf("empty window = %+v", got)
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), `"rows":[]`) {
		t.Fatalf("no rows is not an empty list: %s", raw)
	}
}

func TestHandoffLatencyBucketsByDayAndKind(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	day1 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	var events []db.WorkEvent
	for _, wait := range []time.Duration{10, 20, 30, 40, 50, 60, 70, 80, 90, 100} {
		events = append(events, takenAt(handoffReturn, day1, wait*time.Second))
	}
	events = append(events,
		takenAt(handoffDecision, day1, 5*time.Minute),
		takenAt(handoffKept, day2, 3*time.Hour),
		takenAt(handoffSend, day2, 0),
		takenAt(handoffSend, day2, -time.Second),                                                     // a clock step: never a negative wait
		takenAt("unknown", day2, time.Second),                                                        // a kind this version does not know
		takenAt(handoffSend, now.AddDate(0, 0, -20), time.Second),                                    // before the window
		db.WorkEvent{At: day2, Kind: handoffTakenEvent, Detail: map[string]any{"kind": handoffSend}}, // no hand-off time
		db.WorkEvent{At: day2, Kind: handoffDroppedEvent, Detail: map[string]any{"kind": handoffKept, "handed_at": day1.Format(time.RFC3339Nano)}},
		db.WorkEvent{At: day2, Kind: "round", Detail: map[string]any{"kind": handoffSend, "handed_at": day2.Format(time.RFC3339Nano)}},
	)
	pending := []handoffPending{{kind: handoffDecision, at: day2}, {kind: handoffKept, at: day1}}
	got := summarizeHandoffs(14, now.AddDate(0, 0, -13), now, time.UTC, events, pending).Rows
	want := []handoffDayKind{
		{Date: "2026-12-04", Kind: handoffDecision, Pending: 1},
		{Date: "2026-12-04", Kind: handoffSend, Samples: 2},
		{Date: "2026-12-04", Kind: handoffKept, Samples: 1, MedianSeconds: 10800, P90Seconds: 10800, MaxSeconds: 10800},
		{Date: "2026-12-03", Kind: handoffReturn, Samples: 10, MedianSeconds: 50, P90Seconds: 90, MaxSeconds: 100},
		{Date: "2026-12-03", Kind: handoffDecision, Samples: 1, MedianSeconds: 300, P90Seconds: 300, MaxSeconds: 300},
		{Date: "2026-12-03", Kind: handoffKept, Pending: 1, Dropped: 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows:\n got %+v\nwant %+v", got, want)
	}
}

// A hand-off counts on the day it was made in the zone asked for.
func TestHandoffLatencyDaysFollowTheZone(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	handed := time.Date(2026, 12, 3, 23, 30, 0, 0, time.UTC)
	events := []db.WorkEvent{takenAt(handoffReturn, handed, time.Minute)}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	for _, tc := range []struct {
		loc  *time.Location
		date string
	}{{time.UTC, "2026-12-03"}, {shanghai, "2026-12-04"}} {
		got := summarizeHandoffs(2, now.AddDate(0, 0, -1), now, tc.loc, events, nil)
		if len(got.Rows) != 1 || got.Rows[0].Date != tc.date || got.Zone != tc.loc.String() {
			t.Fatalf("%s: %+v, want one row on %s", tc.loc, got, tc.date)
		}
	}
	// The window starts at the start of its first day in that zone.
	early := []db.WorkEvent{takenAt(handoffReturn, time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC), time.Minute)}
	if got := summarizeHandoffs(2, now.AddDate(0, 0, -1), now, shanghai, early, nil); len(got.Rows) != 1 || got.Rows[0].Date != "2026-12-03" {
		t.Fatalf("a hand-off early on the window's first day in the zone: %+v", got.Rows)
	}
}

// The read answers counts and seconds only: no words, title, task or conversation of what was handed off. A
// read-only session reads it; an extension does not.
func TestHandoffLatencyRouteLeaksNoContent(t *testing.T) {
	s, _ := newQuietService(t)
	const secret = "the confidential migration plan"
	if _, ok := s.keepRelayLater("lead-secret", relayMsg{From: "sender-secret", FromTitle: "Secret title", Tool: "conversation_send",
		Text: secret, At: time.Now().UTC()}); !ok {
		t.Fatal("could not keep")
	}
	s.handoffDelivered("conv1", relayMsg{From: "sender-secret", FromTitle: "Secret title", Tool: "conversation_send",
		Text: secret, At: time.Now().Add(-90 * time.Second).UTC()})
	get := func(role, query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/handoff-latency"+query, nil)
		if role != "" {
			req.Header.Set(RoleHeader, role)
		}
		s.ServeHTTP(rec, req)
		return rec
	}
	for _, role := range []string{"", roleFull, roleReadOnly} {
		rec := get(role, "?days=3&tz=UTC")
		if rec.Code != http.StatusOK {
			t.Fatalf("role %q: %d %s", role, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, leak := range []string{secret, "Secret title", "sender-secret", "lead-secret", "conv1"} {
			if strings.Contains(body, leak) {
				t.Fatalf("role %q: the read carries %q: %s", role, leak, body)
			}
		}
		var got handoffLatency
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		var send, kept handoffDayKind
		for _, r := range got.Rows {
			switch r.Kind {
			case handoffSend:
				send = r
			case handoffKept:
				kept = r
			}
		}
		if got.Days != 3 || got.Zone != "UTC" || send.Samples != 1 || send.MaxSeconds < 89 || kept.Pending != 1 {
			t.Fatalf("role %q: %+v", role, got)
		}
	}
	if rec := get(roleExtension, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("an extension read it: %d", rec.Code)
	}
	if rec := get("", "?tz=Nowhere/Else"); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown zone: %d", rec.Code)
	}
}

func TestNearestRank(t *testing.T) {
	for _, tc := range []struct {
		n    int
		q    float64
		want int
	}{{1, 0.5, 0}, {1, 0.9, 0}, {2, 0.5, 0}, {2, 0.9, 1}, {10, 0.5, 4}, {10, 0.9, 8}, {11, 0.5, 5}} {
		if got := nearestRank(tc.n, tc.q); got != tc.want {
			t.Errorf("nearestRank(%d, %v) = %d, want %d", tc.n, tc.q, got, tc.want)
		}
	}
}
