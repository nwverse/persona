package mcp

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

func TestUsageSummaryHour(t *testing.T) {
	st := store.Open("")
	at := func(hour, minute int) int64 {
		return time.Date(2026, 11, 12, hour, minute, 0, 0, loc).Unix()
	}
	for machine, buckets := range map[string][]store.Bucket{
		"desk": {
			{Minute: at(-1, 59), Model: "alpha", Input: 700},
			{Minute: at(23, 59), Model: "alpha", Requests: 1},
			{Minute: at(0, 0), Model: "alpha", Requests: 2, Input: 10},
			{Minute: at(0, 14), Model: "alpha", Launcher: "cli", Input: 900},
			{Minute: at(9, 15), Model: "beta", Output: 800},
			{Minute: at(24, 0), Model: "alpha", Requests: 1, Output: 300},
		},
		"laptop": {{Minute: at(0, 59), Model: "alpha", CacheWrite: 30, CacheRead: 40, Output: 20, Requests: 1}},
	} {
		if _, err := st.Merge(machine, buckets, loc); err != nil {
			t.Fatal(err)
		}
	}
	const prefix = `{"name":"usage_summary","arguments":{"range":"yesterday","filter":{"model":"alpha","launcher":""},"include_coverage":true`
	hourly := usageReply(t, st, prefix+`,"group_by":"hour"}}`)
	want := []any{
		map[string]any{"start": "2026-11-12T00:00:00+08:00", "in": 10.0, "cache_write": 30.0, "cache_read": 40.0, "out": 20.0, "token_count": 100.0, "req": 3.0},
		map[string]any{"start": "2026-11-12T23:00:00+08:00", "in": 0.0, "cache_write": 0.0, "cache_read": 0.0, "out": 0.0, "token_count": 0.0, "req": 1.0},
	}
	if !reflect.DeepEqual(hourly["by_hour"], want) || hourly["token_count"] != 100.0 || hourly["recorded_days"] != 1.0 {
		t.Fatalf("wrong hours: %v", hourly)
	}
	legacy := usageReply(t, st, prefix+`}}`)
	if _, present := legacy["by_hour"]; present {
		t.Fatal("default summaries gained an hourly breakdown")
	}
	for _, key := range []string{"by_machine", "by_launcher", "by_day", "by_model"} {
		delete(legacy, key)
	}
	delete(hourly, "by_hour")
	if !reflect.DeepEqual(hourly, legacy) {
		t.Fatalf("hourly selection changed the summary: %v vs %v", hourly, legacy)
	}
	empty := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"today","group_by":"hour","filter":{"machine":"absent"}}}`)
	if !reflect.DeepEqual(empty["by_hour"], []any{}) || empty["recorded_days"] != 0.0 || empty["start_date"] != "2026-11-13" ||
		empty["time_zone"] != loc.String() || empty["before"] == nil {
		t.Fatalf("wrong empty report: %v", empty)
	}
}

func TestUsageSummaryHourClockChanges(t *testing.T) {
	for _, tc := range []struct {
		zone, date    string
		first, second string
		want          []string
	}{
		{"America/New_York", "2026-11-01", "01:40:00-04:00", "01:10:00-05:00", []string{"01:00:00-04:00", "01:00:00-05:00"}},
		{"Australia/Lord_Howe", "2026-10-04", "02:36:00+11:00", "03:05:00+11:00", []string{"02:30:00+11:00", "03:00:00+11:00"}},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			zone, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			at := func(clock string) time.Time {
				v, err := time.Parse(time.RFC3339, tc.date+"T"+clock)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			st := store.Open("")
			if _, err := st.Merge("desk", []store.Bucket{
				{Minute: at(tc.second).Unix(), Model: "alpha", Input: 20},
				{Minute: at(tc.first).Unix(), Model: "alpha", Input: 50},
			}, zone); err != nil {
				t.Fatal(err)
			}
			s := server{st: st, loc: zone, now: nowAt}
			for _, stage := range []string{"minutes", "compacted"} {
				if stage == "compacted" {
					if _, err := st.Merge("desk", []store.Bucket{{Minute: nowAt().Unix(), Model: "beta", Input: 1}}, zone); err != nil {
						t.Fatal(err)
					}
					if err := st.View(func(st *store.State) error {
						if !st.Days[0].Hourly {
							t.Error("fixture did not reach hourly storage")
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				result, err := s.run("usage_summary", json.RawMessage(`{"range":"date","date":"`+tc.date+`","group_by":"hour"}`))
				if err != nil {
					t.Fatal(err)
				}
				rows := result.(map[string]any)["by_hour"].([]usage.HourTotal)
				if len(rows) != 2 || rows[0].Start != tc.date+"T"+tc.want[0] || rows[1].Start != tc.date+"T"+tc.want[1] ||
					rows[0].Compacted != (stage == "compacted") || rows[1].Compacted != (stage == "compacted") ||
					rows[0].TokenCount != 50 || rows[1].TokenCount != 20 {
					t.Fatalf("%s: %v", stage, rows)
				}
			}
		})
	}
}

func TestUsageSummaryHourRequiresSingleDay(t *testing.T) {
	s := server{now: func() time.Time { t.Fatal("unsupported grouping reached the clock"); return nowAt() }}
	for _, r := range []string{"7d", "30d", "week_to_date", "last_week", "month_to_date", "last_month", "custom"} {
		if _, err := s.run("usage_summary", json.RawMessage(`{"range":"`+r+`","group_by":"hour"}`)); err == nil {
			t.Errorf("accepted %s", r)
		}
	}
}

func TestUsageSummaryHourAfterZoneChange(t *testing.T) {
	// The stored noon hour now straddles two hours. The late minute has
	// moved to the next calendar date. Neither can give an exact breakdown.
	st := store.Open("")
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: time.Date(2026, 11, 1, 12, 10, 0, 0, time.UTC).Unix(), Model: "alpha", Input: 5},
		{Minute: time.Date(2026, 11, 12, 23, 30, 0, 0, time.UTC).Unix(), Model: "alpha", Input: 7},
		{Minute: time.Date(2026, 11, 10, 1, 30, 0, 0, time.UTC).Unix(), Model: "alpha", Input: 9},
	}, time.UTC); err != nil {
		t.Fatal(err)
	}
	s := server{st: st, loc: time.FixedZone("UTC+5:30", 19800), now: nowAt}
	for _, date := range []string{"2026-11-01", "2026-11-12", "2026-11-13"} {
		args := `{"range":"date","date":"` + date + `"`
		if _, err := s.run("usage_summary", json.RawMessage(args+`,"group_by":"hour"}`)); err == nil || err == errUsageUnavailable {
			t.Fatalf("expected unavailable hours on %s, got %v", date, err)
		}
		if _, err := s.run("usage_summary", json.RawMessage(args+`}`)); err != nil {
			t.Fatalf("daily summary changed: %v", err)
		}
		if _, err := s.run("usage_summary", json.RawMessage(args+`,"group_by":"hour","filter":{"model":"beta"}}`)); err != nil {
			t.Fatalf("filtered record affected %s: %v", date, err)
		}
	}
	s.loc = time.FixedZone("UTC-4", -4*3600)
	if _, err := s.run("usage_summary", json.RawMessage(`{"range":"date","date":"2026-11-09","group_by":"hour"}`)); err == nil {
		t.Fatal("an incoming record from the next saved date was ignored")
	}
}

func TestUsageSummaryHourCompactedAcrossZoneChange(t *testing.T) {
	darwin, err := time.LoadLocation("Australia/Darwin")
	if err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Open("")
	// The saved 01:00 bucket now starts at 02:30. Its original 01:45
	// observation would be 03:15, which the compacted data cannot show.
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: time.Date(2026, 10, 4, 1, 45, 0, 0, darwin).Unix(), Model: "alpha", Input: 9},
		{Minute: nowAt().Unix(), Model: "alpha", Input: 1},
	}, darwin); err != nil {
		t.Fatal(err)
	}
	s := server{st: st, loc: zone, now: nowAt}
	result, err := s.run("usage_summary", json.RawMessage(`{"range":"date","date":"2026-10-04","group_by":"hour"}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := result.(map[string]any)["by_hour"].([]usage.HourTotal)
	if len(rows) != 1 || !rows[0].Compacted || rows[0].Start != "2026-10-04T02:30:00+11:00" {
		t.Fatalf("missing stored-hour provenance: %v", rows)
	}
}
