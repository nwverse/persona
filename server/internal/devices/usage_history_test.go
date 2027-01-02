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

func TestUsageDayAndHourBounds(t *testing.T) {
	// Days start at midnight in the zone; the last bound is tomorrow's.
	east := time.FixedZone("east", 8*3600)
	now := time.Date(2026, 11, 17, 0, 30, 0, 0, east)
	days := usageDayBounds(now, east, 3)
	if len(days) != 4 || days[0] != time.Date(2026, 11, 15, 0, 0, 0, 0, east) || days[3] != time.Date(2026, 11, 18, 0, 0, 0, 0, east) {
		t.Fatalf("days = %v", days)
	}
	// By the hour: from the first day's midnight to the hour after now's (2 days and 1 hour: 49 hours, 50 bounds).
	hours := usageHourBounds(now, east, 3)
	if len(hours) != 50 || hours[0] != days[0] || hours[49] != time.Date(2026, 11, 17, 1, 0, 0, 0, east) {
		t.Fatalf("%d hours from %v to %v", len(hours)-1, hours[0], hours[len(hours)-1])
	}

	// A zone half an hour off UTC: its own hours, at :30 UTC.
	india := time.FixedZone("india", 5*3600+1800)
	now = time.Date(2026, 11, 17, 10, 45, 0, 0, india)
	hours = usageHourBounds(now, india, 1)
	if len(hours) != 12 || hours[0] != time.Date(2026, 11, 17, 0, 0, 0, 0, india) || hours[11] != time.Date(2026, 11, 17, 11, 0, 0, 0, india) {
		t.Fatalf("%d bounds from %v to %v", len(hours), hours[0], hours[len(hours)-1])
	}

	// The day the clocks go back has 25 hours; the hour that comes twice is there twice.
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	now = time.Date(2026, 11, 2, 0, 10, 0, 0, ny) // ten past midnight the day after
	hours = usageHourBounds(now, ny, 2)
	if len(hours) != 27 { // 25 hours on 1 Nov, the first hour of 2 Nov, and its end
		t.Fatalf("%d bounds", len(hours))
	}
	ones := 0
	for _, h := range hours[:25] {
		if h.In(ny).Hour() == 1 {
			ones++
		}
	}
	if ones != 2 {
		t.Fatalf("1 a.m. %d times", ones)
	}
}

// usageHistoryMemStore keeps the history: it answers UsageSpans with spans and counts the hour rollups.
type usageHistoryMemStore struct {
	*usageMemStore
	spans      []usagestore.UsageSpan // what UsageSpans answers, and agentSpans by agent
	agentSpans []usagestore.UsageSpan
	bounds     []time.Time
	machine    bool // a call asked by machine
}

func (s *usageHistoryMemStore) RollupUsageHours(context.Context, time.Time) (int64, error) {
	return 0, nil
}
func (s *usageHistoryMemStore) UsageSpans(_ context.Context, bounds []time.Time, by usagestore.UsageBy) ([]usagestore.UsageSpan, error) {
	s.bounds, s.machine = bounds, s.machine || by == usagestore.UsageByMachine
	if by == usagestore.UsageByAgent {
		return s.agentSpans, nil
	}
	return s.spans, nil
}

// Without the history in Postgres the days and hours come from memory (the last 26 hours): today is the same sum as
// today's tokens (GET /api/v1/usage), every kind, in the user's zone.
func TestUsageHistoryFromMemory(t *testing.T) {
	loc := time.FixedZone("test", 8*3600)
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Location: func() *time.Location { return loc }})
	now := time.Date(2026, 11, 17, 9, 30, 0, 0, loc)
	minute := now.Unix() / 60 * 60
	for _, m := range []struct {
		id      string
		buckets []proto.UsageBucket
	}{
		{"a", []proto.UsageBucket{
			{Minute: minute - 60, Model: "opus", Launcher: "claude", Agent: "claude", Input: 1, CacheWrite: 2, CacheRead: 300, Output: 4, Requests: 1},
			{Minute: minute - 3*3600, Model: "opus", Launcher: "claude", Agent: "claude", CacheRead: 1000, Output: 5, Requests: 2},
			{Minute: minute - 10*3600, Model: "opus", Output: 70, Requests: 1}, // 23:30 yesterday
		}},
		{"b", []proto.UsageBucket{{Minute: minute - 30*60, Model: "gpt", Launcher: "codex", Agent: "codex", Input: 10, CacheRead: 90, Output: 9, Requests: 1}}},
	} {
		b, _ := json.Marshal(map[string]any{"full": true, "launchers": true, "buckets": m.buckets})
		d.usage.apply(m.id, b, now)
	}
	days, err := d.usageDays(context.Background(), 3, now)
	if err != nil || days.Stored || days.Zone != "test" || len(days.Days) != 3 {
		t.Fatalf("days = %+v, %v", days, err)
	}
	today := days.Days[2]
	if today.Date != "2026-11-17" || today.Total() != d.usage.summary(now, loc).Tokens || today.Total() != 1421 || today.Requests != 4 {
		t.Fatalf("today = %+v, today's tokens = %d", today, d.usage.summary(now, loc).Tokens)
	}
	if y := days.Days[1]; y.Date != "2026-11-16" || y.Output != 70 || days.Days[0].Total() != 0 {
		t.Fatalf("yesterday = %+v, before = %+v", y, days.Days[0])
	}

	hours, err := d.usageHours(context.Background(), 2, now)
	if err != nil || len(hours.Hours) != 34 { // yesterday's 24 and today's 0:00 to 9:00
		t.Fatalf("hours = %d, %v", len(hours.Hours), err)
	}
	if h := hours.Hours[23]; h.Date != "2026-11-16" || h.Hour != 23 || h.Output != 70 {
		t.Fatalf("23:00 yesterday = %+v", h)
	}
	if h := hours.Hours[33]; h.Hour != 9 || h.Total() != 1+2+300+4+10+90+9 {
		t.Fatalf("9:00 = %+v", h)
	}
	if hours.Total.Total() != today.Total()+70 || len(hours.Machines) != 2 || hours.Machines[0].ID != "a" || hours.Machines[1].Total() != 109 {
		t.Fatalf("total %+v machines %+v", hours.Total, hours.Machines)
	}
	// Each agent's share, largest first; usage from an older node is under "".
	if as := hours.Agents; len(as) != 3 || as[0].Agent != "claude" || as[0].Total() != 1312 || as[1].Agent != "codex" || as[1].Total() != 109 ||
		as[2].Agent != "" || as[2].Output != 70 {
		t.Fatalf("agents = %+v", as)
	}
}

// With the history in Postgres the sums are the store's (db.UsageSpans): a day's spans add up, each machine has its
// name, a machine no longer here none.
func TestUsageHistoryFromStore(t *testing.T) {
	loc := time.FixedZone("test", 8*3600)
	st := &usageHistoryMemStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
	d := newTestDevices(t)
	d.opts.Store, d.opts.Location = st, func() *time.Location { return loc }
	entry, _ := json.Marshal(MachineConfig{ID: "a", Name: "Studio", Kind: kindLink})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{entry}})
	now := time.Date(2026, 11, 17, 9, 30, 0, 0, loc)

	st.spans = []usagestore.UsageSpan{{Span: 0, CacheRead: 5}, {Span: 139, Output: 7, Requests: 1}}
	days, err := d.usageDays(context.Background(), usageDaysDefault, now)
	if err != nil || !days.Stored || len(days.Days) != usageDaysDefault || st.machine || len(st.bounds) != usageDaysDefault+1 {
		t.Fatalf("days = %d stored %v (%v), by machine %v", len(days.Days), days.Stored, err, st.machine)
	}
	if days.Days[0].CacheRead != 5 || days.Days[139].Output != 7 || days.Days[139].Date != "2026-11-17" {
		t.Fatalf("first %+v last %+v", days.Days[0], days.Days[139])
	}

	st.spans = []usagestore.UsageSpan{{Span: 1, Machine: "a", Output: 3}, {Span: 2, Machine: "gone", Output: 50}, {Span: 2, Machine: "a", Output: 4}}
	hours, err := d.usageHours(context.Background(), 1, now)
	if err != nil || !st.machine || len(hours.Hours) != 10 || hours.Hours[2].Output != 54 {
		t.Fatalf("hours = %+v, %v", hours.Hours, err)
	}
	if ms := hours.Machines; len(ms) != 2 || ms[0].ID != "gone" || ms[0].Name != "" || ms[1].Name != "Studio" || ms[1].Output != 7 {
		t.Fatalf("machines = %+v", ms)
	}
	if len(hours.Agents) != 0 {
		t.Fatalf("agents without usage by agent = %+v", hours.Agents)
	}
	st.agentSpans = []usagestore.UsageSpan{{Span: 1, Agent: "codex", Output: 3}, {Span: 2, Agent: "claude", Output: 50}, {Span: 2, Agent: "codex", Output: 4},
		{Span: 12, Agent: "pi", Output: 900}} // past the hours asked for
	if hours, _ = d.usageHours(context.Background(), 1, now); len(hours.Agents) != 2 || hours.Agents[0].Agent != "claude" || hours.Agents[1].Output != 7 {
		t.Fatalf("agents = %+v", hours.Agents)
	}
}

func TestUsageHistoryRoutes(t *testing.T) {
	d := newTestDevices(t)
	mux := http.NewServeMux()
	d.usageHistoryRoutes(mux)
	get := func(url string) (int, map[string]json.RawMessage) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		var body struct {
			Usage map[string]json.RawMessage `json:"usage"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body.Usage
	}
	count := func(raw json.RawMessage) int {
		var list []json.RawMessage
		_ = json.Unmarshal(raw, &list)
		return len(list)
	}
	if code, u := get("/api/v1/usage/days"); code != 200 || count(u["days"]) != usageDaysDefault {
		t.Fatalf("days: %d %d", code, count(u["days"]))
	}
	if code, u := get("/api/v1/usage/days?days=371"); code != 200 || count(u["days"]) != 371 {
		t.Fatalf("a year: %d %d", code, count(u["days"]))
	}
	if code, u := get("/api/v1/usage/hours"); code != 200 || count(u["hours"]) < 6*24+1 || string(u["machines"]) != "[]" || string(u["agents"]) != "[]" || u["pace"] != nil {
		t.Fatalf("hours: %d %d %s %s", code, count(u["hours"]), u["machines"], u["agents"])
	}
	for _, bad := range []string{"/api/v1/usage/days?days=0", "/api/v1/usage/days?days=372", "/api/v1/usage/days?days=x", "/api/v1/usage/hours?days=8"} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, code)
		}
	}
}

// usageRowsStore keeps usage rows and sums them between any bounds, as db.UsageSpans does (width_bucket).
type usageRowsStore struct {
	*usageMemStore
	rows []struct {
		at  time.Time
		out int64
	}
}

func (s *usageRowsStore) RollupUsageHours(context.Context, time.Time) (int64, error) { return 0, nil }
func (s *usageRowsStore) UsageSpans(_ context.Context, bounds []time.Time, _ usagestore.UsageBy) ([]usagestore.UsageSpan, error) {
	sums := map[int]int64{}
	for _, r := range s.rows {
		for i := 0; i+1 < len(bounds); i++ {
			if !r.at.Before(bounds[i]) && r.at.Before(bounds[i+1]) {
				sums[i] += r.out
			}
		}
	}
	var out []usagestore.UsageSpan
	for i := range len(bounds) - 1 {
		if v, ok := sums[i]; ok {
			out = append(out, usagestore.UsageSpan{Span: i, Output: v})
		}
	}
	return out, nil
}

// Today's pace (#21788): today so far against the average of the 7 days before it, up to this time of day and whole,
// and their average by the hour on the clock. Usage 8 days ago does not count; without any usage in the 7 days there
// is no pace, and without the history in Postgres none either.
func TestUsagePace(t *testing.T) {
	loc := time.FixedZone("test", 8*3600)
	st := &usageRowsStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
	d := newTestDevices(t)
	d.opts.Store, d.opts.Location = st, func() *time.Location { return loc }
	now := time.Date(2026, 11, 17, 9, 30, 0, 0, loc)
	add := func(day, hour, minute int, out int64) {
		st.rows = append(st.rows, struct {
			at  time.Time
			out int64
		}{time.Date(2026, 11, day, hour, minute, 0, 0, loc), out})
	}

	if hours, err := d.usageHours(context.Background(), 1, now); err != nil || hours.Pace != nil {
		t.Fatalf("no usage before today: pace %+v, %v", hours.Pace, err)
	}
	for day := 10; day <= 16; day++ { // the 7 days before
		add(day, 8, 0, 100)
		add(day, 9, 20, 7)  // before 9:30
		add(day, 9, 40, 70) // after it
		add(day, 14, 0, 300)
	}
	add(9, 8, 0, 1_000_000) // 8 days ago
	add(17, 8, 0, 150)
	add(17, 9, 10, 50)
	hours, err := d.usageHours(context.Background(), 1, now)
	p := hours.Pace
	if err != nil || p == nil {
		t.Fatalf("pace %+v, %v", p, err)
	}
	if p.Today != 200 || p.UsualByNow != 107 || p.UsualDay != 477 || p.Projected != 200+370 || p.Days != 7 {
		t.Fatalf("pace %+v", *p)
	}
	if len(p.UsualHours) != 24 || p.UsualHours[8] != 100 || p.UsualHours[9] != 77 || p.UsualHours[14] != 300 || p.UsualHours[0] != 0 {
		t.Fatalf("usual hours %v", p.UsualHours)
	}

	mem := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Location: func() *time.Location { return loc }})
	if h, err := mem.usageHours(context.Background(), 1, now); err != nil || h.Pace != nil {
		t.Fatalf("from memory: pace %+v, %v", h.Pace, err)
	}
}

// TestUsageHistoryMidnightDST verifies multi-day bounds, date labels, hourly bounds, pace bounds,
// summary/card today cutoff, and skipped date-line days across midnight DST transitions.
func TestUsageHistoryMidnightDST(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatalf("load America/Santiago: %v", err)
	}

	t.Run("three_day_calendar_and_contiguous_bounds", func(t *testing.T) {
		now := time.Date(2024, 9, 9, 12, 0, 0, 0, santiago)
		st := &usageHistoryMemStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
		d := newTestDevices(t)
		d.opts.Store, d.opts.Location = st, func() *time.Location { return santiago }

		days, err := d.usageDays(context.Background(), 3, now)
		if err != nil {
			t.Fatalf("usageDays: %v", err)
		}
		wantDates := []string{"2024-09-07", "2024-09-08", "2024-09-09"}
		if len(days.Days) != 3 {
			t.Fatalf("len(days) = %d, want 3", len(days.Days))
		}
		for i, want := range wantDates {
			if days.Days[i].Date != want {
				t.Fatalf("days[%d].Date = %q, want %q (all=%+v)", i, days.Days[i].Date, want, days.Days)
			}
		}
		wantBounds := []time.Time{
			time.Date(2024, 9, 7, 0, 0, 0, 0, santiago),  // 2024-09-07T04:00:00Z
			time.Date(2024, 9, 8, 1, 0, 0, 0, santiago),  // 2024-09-08T04:00:00Z
			time.Date(2024, 9, 9, 0, 0, 0, 0, santiago),  // 2024-09-09T03:00:00Z
			time.Date(2024, 9, 10, 0, 0, 0, 0, santiago), // 2024-09-10T03:00:00Z
		}
		if len(st.bounds) != len(wantBounds) {
			t.Fatalf("bounds len = %d, want %d", len(st.bounds), len(wantBounds))
		}
		for i := range wantBounds {
			if !st.bounds[i].Equal(wantBounds[i]) {
				t.Fatalf("bounds[%d] = %s, want %s", i, st.bounds[i].Format(time.RFC3339), wantBounds[i].Format(time.RFC3339))
			}
		}
		if st.bounds[1].Sub(st.bounds[0]) != 24*time.Hour || st.bounds[2].Sub(st.bounds[1]) != 23*time.Hour || st.bounds[3].Sub(st.bounds[2]) != 24*time.Hour {
			t.Fatalf("durations = [%v, %v, %v], want [24h, 23h, 24h]",
				st.bounds[1].Sub(st.bounds[0]), st.bounds[2].Sub(st.bounds[1]), st.bounds[3].Sub(st.bounds[2]))
		}
	})

	t.Run("hours_summary_and_card_on_spring_forward_day", func(t *testing.T) {
		now := time.Date(2024, 9, 8, 12, 30, 0, 0, santiago)
		hours := usageHourBounds(now, santiago, 1)
		wantStart := time.Date(2024, 9, 8, 1, 0, 0, 0, santiago)
		if len(hours) != 13 || !hours[0].Equal(wantStart) {
			t.Fatalf("usageHourBounds on 2024-09-08: len=%d start=%s, want len=13 start=%s",
				len(hours), hours[0].Format(time.RFC3339), wantStart.Format(time.RFC3339))
		}
		if hours[0].In(santiago).Format(time.DateOnly) != "2024-09-08" || hours[0].In(santiago).Hour() != 1 {
			t.Fatalf("first hour = %s, want 2024-09-08 01:00", hours[0].In(santiago).Format(time.RFC3339))
		}

		// Memory summary and card on 2024-09-08 must exclude 2024-09-07 23:30 (-04).
		d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Location: func() *time.Location { return santiago }})
		prevEvening := time.Date(2024, 9, 7, 23, 30, 0, 0, santiago).Unix()
		todayMorning := time.Date(2024, 9, 8, 1, 30, 0, 0, santiago).Unix()
		b, _ := json.Marshal(map[string]any{
			"full":      true,
			"launchers": true,
			"buckets": []proto.UsageBucket{
				{Minute: prevEvening, Model: "opus", Agent: "claude", Output: 500, Requests: 1},
				{Minute: todayMorning, Model: "opus", Agent: "claude", Output: 77, Requests: 1},
			},
		})
		d.usage.apply("m1", b, now)
		if got := d.usage.summary(now, santiago).Tokens; got != 77 {
			t.Fatalf("summary.Tokens = %d, want 77 (must not include 2024-09-07 23:30)", got)
		}
		if card := d.usage.card("m1", now, santiago); card == nil || card.Today.Total() != 77 {
			t.Fatalf("card.Today = %+v, want 77", card)
		}
	})

	t.Run("pace_at_0030_day_after_spring_forward_keeps_strictly_ascending_bounds", func(t *testing.T) {
		now := time.Date(2024, 9, 9, 0, 30, 0, 0, santiago)
		var captured [][]time.Time
		st := &usageRowsStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
		d := newTestDevices(t)
		d.opts.Store = &strictBoundsCheckStore{usageRowsStore: st, onBounds: func(b []time.Time) {
			cp := append([]time.Time(nil), b...)
			captured = append(captured, cp)
		}}
		d.opts.Location = func() *time.Location { return santiago }
		// Record usage on 2024-09-08 at 01:00 (after nonexistent 00:30) and today at 00:10.
		st.rows = append(st.rows,
			struct {
				at  time.Time
				out int64
			}{time.Date(2024, 9, 8, 1, 0, 0, 0, santiago), 700},
			struct {
				at  time.Time
				out int64
			}{time.Date(2024, 9, 9, 0, 10, 0, 0, santiago), 50},
		)
		pace, err := d.usagePace(context.Background(), now)
		if err != nil || pace == nil {
			t.Fatalf("usagePace = (%+v, %v), want non-nil", pace, err)
		}
		if len(captured) == 0 {
			t.Fatal("expected UsageSpans calls")
		}
		for callIdx, b := range captured {
			for i := 1; i < len(b); i++ {
				if !b[i].After(b[i-1]) {
					t.Fatalf("call %d bounds not strictly ascending at %d: %s <= %s",
						callIdx, i, b[i].Format(time.RFC3339), b[i-1].Format(time.RFC3339))
				}
			}
		}
		if pace.Today != 50 || pace.UsualByNow != 0 || pace.UsualDay != 100 || pace.Projected != 150 {
			t.Fatalf("pace = %+v, want Today=50 UsualByNow=0 UsualDay=100 Projected=150", *pace)
		}
	})

	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatalf("load Pacific/Apia: %v", err)
	}
	t.Run("skipped_dateline_day_distinct_labels_and_strict_store_bounds", func(t *testing.T) {
		now := time.Date(2011, 12, 31, 12, 0, 0, 0, apia)
		var captured []time.Time
		rows := &usageRowsStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
		rows.rows = append(rows.rows,
			struct {
				at  time.Time
				out int64
			}{time.Date(2011, 12, 29, 12, 0, 0, 0, apia), 11},
			struct {
				at  time.Time
				out int64
			}{time.Date(2011, 12, 31, 12, 0, 0, 0, apia), 31},
		)
		d := newTestDevices(t)
		d.opts.Store = &strictBoundsCheckStore{usageRowsStore: rows, onBounds: func(b []time.Time) {
			captured = append([]time.Time(nil), b...)
		}}
		d.opts.Location = func() *time.Location { return apia }

		days, err := d.usageDays(context.Background(), 3, now)
		if err != nil {
			t.Fatalf("usageDays: %v", err)
		}
		for i := 1; i < len(captured); i++ {
			if !captured[i].After(captured[i-1]) {
				t.Fatalf("store bounds not strictly ascending at %d: %v", i, captured)
			}
		}
		want := []struct {
			date string
			out  int64
		}{{"2011-12-29", 11}, {"2011-12-30", 0}, {"2011-12-31", 31}}
		for i, w := range want {
			if days.Days[i].Date != w.date || days.Days[i].Output != w.out {
				t.Fatalf("days[%d] = %+v, want %+v (all=%+v)", i, days.Days[i], w, days.Days)
			}
		}
	})

	t.Run("projects_and_model_days_labels_across_spring_forward", func(t *testing.T) {
		now := time.Date(2024, 9, 9, 12, 0, 0, 0, santiago)
		d := newTestDevices(t)
		d.opts.Location = func() *time.Location { return santiago }
		projs, err := d.usageProjects(context.Background(), now)
		if err != nil {
			t.Fatalf("usageProjects: %v", err)
		}
		if len(projs.ModelDays) != usageProjectDays {
			t.Fatalf("ModelDays len = %d, want %d", len(projs.ModelDays), usageProjectDays)
		}
		want := []string{"2024-09-03", "2024-09-04", "2024-09-05", "2024-09-06", "2024-09-07", "2024-09-08", "2024-09-09"}
		for i, w := range want {
			if projs.ModelDays[i].Date != w {
				t.Fatalf("ModelDays[%d].Date = %q, want %q", i, projs.ModelDays[i].Date, w)
			}
		}
		detail, err := d.usageProjectDetail(context.Background(), string(devicewire.UsageProjectAssistant), now)
		if err != nil {
			t.Fatalf("usageProjectDetail: %v", err)
		}
		for i, w := range want {
			if detail.Days[i].Date != w {
				t.Fatalf("detail.Days[%d].Date = %q, want %q", i, detail.Days[i].Date, w)
			}
		}
	})
}

type strictBoundsCheckStore struct {
	*usageRowsStore
	onBounds func([]time.Time)
}

func (s *strictBoundsCheckStore) UsageSpans(ctx context.Context, bounds []time.Time, by usagestore.UsageBy) ([]usagestore.UsageSpan, error) {
	if s.onBounds != nil {
		s.onBounds(bounds)
	}
	return s.usageRowsStore.UsageSpans(ctx, bounds, by)
}
