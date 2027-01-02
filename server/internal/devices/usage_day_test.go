package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices/usagestore"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The day is yesterday in the user's zone without a date, else the one named: any of the calendar's days, today
// included, and nothing else.
func TestUsageDayDate(t *testing.T) {
	loc := time.FixedZone("test", 8*3600)
	now := time.Date(2026, 11, 17, 0, 30, 0, 0, loc) // 16:30 UTC the day before: the zone's day decides
	for _, c := range []struct {
		in   string
		want time.Time
		ok   bool
	}{
		{"", time.Date(2026, 11, 16, 0, 0, 0, 0, loc), true},
		{"2026-11-17", time.Date(2026, 11, 17, 0, 0, 0, 0, loc), true},
		{"2026-11-01", time.Date(2026, 11, 1, 0, 0, 0, 0, loc), true},
		{"2025-11-12", time.Date(2025, 11, 12, 0, 0, 0, 0, loc), true}, // the calendar's first day (371 days)
		{"2025-11-11", time.Time{}, false},
		{"2026-11-18", time.Time{}, false}, // tomorrow
		{"2026-11-31", time.Time{}, false},
		{"17/11/2026", time.Time{}, false},
		{"yesterday", time.Time{}, false},
	} {
		got, ok := usageDayDate(c.in, now, loc)
		if ok != c.ok || !got.Equal(c.want) {
			t.Errorf("%q: %v %v, want %v %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// Without Postgres the day comes from memory (the last 26 hours): its total is the calendar's for the same day, and
// each machine's and each model's part add up to it, largest first.
func TestUsageDayFromMemory(t *testing.T) {
	loc := time.FixedZone("test", 8*3600)
	d := newTestDevices(t)
	d.opts.Location = func() *time.Location { return loc }
	entry, _ := json.Marshal(MachineConfig{ID: "a", Name: "Studio", Kind: kindLink})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{entry}})
	now := time.Date(2026, 11, 17, 9, 30, 0, 0, loc)
	minute := now.Unix() / 60 * 60
	for _, m := range []struct {
		id      string
		buckets []proto.UsageBucket
	}{
		{"a", []proto.UsageBucket{
			{Minute: minute - 11*3600, Model: "opus", Agent: "claude", Dir: "~/code/app", Input: 1, CacheRead: 100, Output: 9, Requests: 1}, // 22:30 yesterday
			{Minute: minute - 11*3600, Model: "opus", Agent: "claude", Dir: "~", Output: 10, Requests: 1},
			{Minute: minute - 12*3600, Model: "sonnet", Agent: "claude", CacheWrite: 5, Output: 15, Requests: 2},
			{Minute: minute - 60, Model: "opus", Agent: "claude", Output: 1000, Requests: 1}, // today
		}},
		{"gone", []proto.UsageBucket{{Minute: minute - 15*3600, Model: "gpt", Agent: "codex", Input: 30, Output: 20, Requests: 1}}},
	} {
		b, _ := json.Marshal(map[string]any{"full": true, "launchers": true, "buckets": m.buckets})
		d.onUsage(m.id, b, now)
	}
	day, ok := usageDayDate("", now, loc)
	if !ok {
		t.Fatal("no yesterday")
	}
	out, err := d.usageDay(context.Background(), day, loc)
	if err != nil || out.Stored || out.Date != "2026-11-16" || out.Zone != "test" {
		t.Fatalf("day = %+v, %v", out, err)
	}
	days, err := d.usageDays(context.Background(), 2, now)
	if err != nil || tokensTotal(out.Total) != days.Days[0].Total() || tokensTotal(out.Total) != 190 || out.Total.Requests != 5 {
		t.Fatalf("total %+v, the calendar's %+v (%v)", out.Total, days.Days[0], err)
	}
	if ms := out.Machines; len(ms) != 2 || ms[0].Key != "a" || ms[0].Name != "Studio" || tokensTotal(ms[0].Tokens) != 140 ||
		ms[1].Key != "gone" || ms[1].Name != "" || tokensTotal(ms[1].Tokens) != 50 {
		t.Fatalf("machines = %+v", ms)
	}
	if ms := out.Models; len(ms) != 3 || ms[0].Key != "opus" || tokensTotal(ms[0].Tokens) != 120 || ms[0].Tokens.Requests != 2 ||
		ms[1].Key != "gpt" || ms[2].Key != "sonnet" || ms[2].Tokens.CacheWrite != 5 || ms[0].Name != "" {
		t.Fatalf("models = %+v", ms)
	}

	// A day with nothing: empty lists, not null.
	empty, _ := usageDayDate("2026-11-10", now, loc)
	out, err = d.usageDay(context.Background(), empty, loc)
	if err != nil || tokensTotal(out.Total) != 0 || out.Machines == nil || out.Models == nil || len(out.Machines)+len(out.Models) != 0 {
		t.Fatalf("an empty day = %+v, %v", out, err)
	}
}

// usageDayStore keeps the history: it answers UsageDirSpans with spans and records what it was asked.
type usageDayStore struct {
	*usageMemStore
	spans  []usagestore.UsageDirSpan
	bounds []time.Time
	detail bool
	dirs   []string
}

func (s *usageDayStore) UsageDirs(context.Context) ([]usagestore.UsageDirRow, error) { return nil, nil }
func (s *usageDayStore) UsageDirSpans(_ context.Context, bounds []time.Time, detail bool, dirs []string) ([]usagestore.UsageDirSpan, error) {
	s.bounds, s.detail, s.dirs = bounds, detail, dirs
	return s.spans, nil
}

// With the history in Postgres the day is one read of the rows by machine and model, midnight to midnight in the
// user's zone (a day the clocks change is 23 or 25 hours long).
func TestUsageDayFromStore(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	st := &usageDayStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
	d := newTestDevices(t)
	d.opts.Store, d.opts.Location = st, func() *time.Location { return ny }
	st.spans = []usagestore.UsageDirSpan{
		{Span: 0, Machine: "a", Dir: "~/x", Model: "opus", Output: 7, Requests: 1},
		{Span: 0, Machine: "b", Dir: "~/y", Model: "opus", CacheRead: 3},
		{Span: 0, Machine: "b", Dir: "~/y", Model: "", Input: 2},
		{Span: 1, Machine: "c", Model: "late", Output: 900}, // past the day: never in it
	}
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, ny) // the clocks go back: 25 hours
	out, err := d.usageDay(context.Background(), day, ny)
	if err != nil || !out.Stored || out.Date != "2026-11-01" || !st.detail || st.dirs != nil || len(st.bounds) != 2 ||
		st.bounds[1].Sub(st.bounds[0]) != 25*time.Hour {
		t.Fatalf("day = %+v (%v), asked %v detail %v dirs %v", out, err, st.bounds, st.detail, st.dirs)
	}
	if tokensTotal(out.Total) != 12 || len(out.Machines) != 2 || out.Machines[0].Key != "a" || len(out.Models) != 2 ||
		out.Models[0].Key != "opus" || tokensTotal(out.Models[0].Tokens) != 10 || out.Models[1].Key != "" {
		t.Fatalf("total %+v machines %+v models %+v", out.Total, out.Machines, out.Models)
	}
}

// The route answers as the other usage routes do: yesterday without a date, and a date that is not one of the
// calendar's days is refused.
func TestUsageDayRoute(t *testing.T) {
	d := newTestDevices(t)
	mux := http.NewServeMux()
	d.usageDayRoutes(mux)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	before := time.Now().AddDate(0, 0, -1).Format(time.DateOnly) // the zone's: time.Local without Options.Location
	w := get("/api/v1/usage/day")
	after := time.Now().AddDate(0, 0, -1).Format(time.DateOnly)
	var body devicewire.UsageDayReply
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if body.Usage.Date != before && body.Usage.Date != after {
		t.Fatalf("date %s, want yesterday %s", body.Usage.Date, after)
	}
	var raw struct {
		Usage map[string]json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &raw)
	if string(raw.Usage["machines"]) != "[]" || string(raw.Usage["models"]) != "[]" || raw.Usage["cost"] != nil {
		t.Fatalf("usage = %s", w.Body)
	}
	if w := get("/api/v1/usage/day?date=" + time.Now().Format(time.DateOnly)); w.Code != 200 {
		t.Fatalf("today: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"?date=x", "?date=" + time.Now().AddDate(0, 0, 2).Format(time.DateOnly), "?date=2020-01-01"} {
		if w := get("/api/v1/usage/day" + bad); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, w.Code)
		}
	}
}

// TestUsageDayMidnightDST verifies zones where local midnight does not exist (spring-forward
// at 00:00, e.g. America/Santiago 2024-09-08), repeats on East-of-UTC fall-back (Asia/Amman
// 2021-10-29), or is skipped across the date line (Pacific/Apia 2011-12-30).
func TestUsageDayMidnightDST(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatalf("load America/Santiago: %v", err)
	}
	now := time.Date(2024, 9, 9, 12, 0, 0, 0, santiago)
	wantStart := time.Date(2024, 9, 8, 1, 0, 0, 0, santiago) // 2024-09-08T04:00:00Z
	wantEnd := time.Date(2024, 9, 9, 0, 0, 0, 0, santiago)   // 2024-09-09T03:00:00Z

	for _, tc := range []struct {
		name string
		in   string
	}{
		{"empty_yesterday", ""},
		{"explicit_spring_forward_date", "2024-09-08"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			day, ok := usageDayDate(tc.in, now, santiago)
			if !ok {
				t.Fatalf("usageDayDate(%q) = ok=false, want true", tc.in)
			}
			if !day.Equal(wantStart) {
				t.Fatalf("usageDayDate(%q) = %s, want %s", tc.in, day.Format(time.RFC3339), wantStart.Format(time.RFC3339))
			}

			st := &usageDayStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
			st.spans = []usagestore.UsageDirSpan{{Span: 0, Machine: "a", Dir: "~/p", Model: "opus", Output: 42, Requests: 1}}
			d := newTestDevices(t)
			d.opts.Store, d.opts.Location = st, func() *time.Location { return santiago }

			out, err := d.usageDay(context.Background(), day, santiago)
			if err != nil {
				t.Fatalf("usageDay: %v", err)
			}
			if out.Date != "2024-09-08" {
				t.Fatalf("out.Date = %q, want %q", out.Date, "2024-09-08")
			}
			if len(st.bounds) != 2 || !st.bounds[0].Equal(wantStart) || !st.bounds[1].Equal(wantEnd) {
				t.Fatalf("bounds = %v, want [%s, %s)", st.bounds, wantStart.Format(time.RFC3339), wantEnd.Format(time.RFC3339))
			}
			if got := st.bounds[1].Sub(st.bounds[0]); got != 23*time.Hour {
				t.Fatalf("day duration = %v, want 23h", got)
			}
			if tokensTotal(out.Total) != 42 {
				t.Fatalf("total = %d, want 42", tokensTotal(out.Total))
			}
		})
	}

	// The day before spring-forward (2024-09-07) must keep its full 24 hours up to 2024-09-08T04:00:00Z.
	t.Run("day_before_spring_forward_keeps_23h_hour", func(t *testing.T) {
		day7, ok := usageDayDate("2024-09-07", now, santiago)
		if !ok {
			t.Fatal("usageDayDate(2024-09-07) = false")
		}
		st := &usageDayStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
		d := newTestDevices(t)
		d.opts.Store, d.opts.Location = st, func() *time.Location { return santiago }
		out, err := d.usageDay(context.Background(), day7, santiago)
		if err != nil {
			t.Fatalf("usageDay: %v", err)
		}
		wantDay7Start := time.Date(2024, 9, 7, 0, 0, 0, 0, santiago)
		if out.Date != "2024-09-07" || len(st.bounds) != 2 || !st.bounds[0].Equal(wantDay7Start) || !st.bounds[1].Equal(wantStart) {
			t.Fatalf("day7 = %+v, bounds = %v, want [%s, %s)", out, st.bounds, wantDay7Start.Format(time.RFC3339), wantStart.Format(time.RFC3339))
		}
		if got := st.bounds[1].Sub(st.bounds[0]); got != 24*time.Hour {
			t.Fatalf("day7 duration = %v, want 24h", got)
		}
	})

	// Earliest selectable calendar boundary (371-day window) landing directly on 2024-09-08.
	t.Run("earliest_window_boundary_on_spring_forward", func(t *testing.T) {
		now371 := time.Date(2025, 9, 13, 12, 0, 0, 0, santiago) // 370 days after 2024-09-08
		day, ok := usageDayDate("2024-09-08", now371, santiago)
		if !ok || !day.Equal(wantStart) {
			t.Fatalf("earliest 2024-09-08: got (%s, %v), want (%s, true)", day.Format(time.RFC3339), ok, wantStart.Format(time.RFC3339))
		}
		if _, ok := usageDayDate("2024-09-07", now371, santiago); ok {
			t.Fatalf("2024-09-07 should be before the 371-day window")
		}
	})

	// East-of-UTC repeated midnight on fall-back (Asia/Amman 2021-10-29: 00:00+03 -> 00:00+02, 25 hours).
	amman, err := time.LoadLocation("Asia/Amman")
	if err != nil {
		t.Fatalf("load Asia/Amman: %v", err)
	}
	t.Run("east_of_utc_repeated_midnight_fallback", func(t *testing.T) {
		nowAmman := time.Date(2021, 10, 30, 12, 0, 0, 0, amman)
		day, ok := usageDayDate("2021-10-29", nowAmman, amman)
		if !ok {
			t.Fatal("usageDayDate(2021-10-29) = false")
		}
		wantFirstMidnight := time.Date(2021, 10, 28, 21, 0, 0, 0, time.UTC).In(amman) // 2021-10-29T00:00:00+03:00
		if !day.Equal(wantFirstMidnight) {
			t.Fatalf("amman day start = %s, want %s", day.Format(time.RFC3339), wantFirstMidnight.Format(time.RFC3339))
		}
		st := &usageDayStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
		d := newTestDevices(t)
		d.opts.Store, d.opts.Location = st, func() *time.Location { return amman }
		out, err := d.usageDay(context.Background(), day, amman)
		if err != nil {
			t.Fatalf("usageDay: %v", err)
		}
		if out.Date != "2021-10-29" || len(st.bounds) != 2 || st.bounds[1].Sub(st.bounds[0]) != 25*time.Hour {
			t.Fatalf("amman out=%+v bounds=%v dur=%v", out, st.bounds, st.bounds[1].Sub(st.bounds[0]))
		}
	})

	// Skipped date-line calendar day (Pacific/Apia 2011-12-30): calendar lookup accepts the date
	// and usageDayFor returns an empty zero-token day labeled "2011-12-30" without querying 12-31.
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatalf("load Pacific/Apia: %v", err)
	}
	t.Run("skipped_dateline_day_returns_empty_with_own_label", func(t *testing.T) {
		nowApia := time.Date(2011, 12, 31, 12, 0, 0, 0, apia)
		for _, in := range []string{"", "2011-12-30"} {
			cal, ok := usageDayCalendar(in, nowApia, apia)
			if !ok || cal.Format(time.DateOnly) != "2011-12-30" {
				t.Fatalf("usageDayCalendar(%q) = (%s, %v), want (2011-12-30, true)", in, cal.Format(time.DateOnly), ok)
			}
			st := &usageDayStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
			st.spans = []usagestore.UsageDirSpan{{Span: 0, Machine: "a", Dir: "~/p", Model: "opus", Output: 99, Requests: 1}}
			d := newTestDevices(t)
			d.opts.Store, d.opts.Location = st, func() *time.Location { return apia }
			out, err := d.usageDayFor(context.Background(), cal, apia)
			if err != nil {
				t.Fatalf("usageDayFor(%q): %v", in, err)
			}
			if out.Date != "2011-12-30" || !out.Stored || tokensTotal(out.Total) != 0 || out.Machines == nil || out.Models == nil || len(st.bounds) != 0 {
				t.Fatalf("skipped day (%q) = %+v, store bounds = %v", in, out, st.bounds)
			}
		}
	})
}
