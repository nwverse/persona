package mcp

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

func TestUsageSummaryCoverage(t *testing.T) {
	st := store.Open("")
	at := func(days int) int64 { return nowAt().AddDate(0, 0, -days).Unix() }
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: at(14), Model: "alpha", Input: 900},
		{Minute: at(13), Model: "alpha", Requests: 1},
		{Minute: at(8), Model: "beta", Input: 800},
		{Minute: at(7), Model: "alpha", Input: 60},
		{Minute: at(6), Model: "alpha", Requests: 1},
		{Minute: at(4), Model: "alpha", Requests: 1},
		{Minute: at(1), Model: "beta", Input: 700},
		{Minute: at(0), Model: "alpha", Input: 140},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("laptop", []store.Bucket{
		{Minute: at(7), Model: "alpha", Input: 10},
		{Minute: at(0), Model: "alpha", Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	const prefix = `{"name":"usage_summary","arguments":{"range":"7d","group_by":"model","filter":{"model":"alpha"}`
	got := usageReply(t, st, prefix+`,"include_coverage":true}}`)
	want := map[string]any{
		"time_zone": loc.String(),
		"current": map[string]any{
			"start_date": "2026-11-07", "end_date": "2026-11-13", "recorded_days": 3.0,
			"dates_without_records": []any{"2026-11-08", "2026-11-10", "2026-11-11", "2026-11-12"},
		},
		"previous": map[string]any{
			"start_date": "2026-10-31", "end_date": "2026-11-06", "recorded_days": 2.0,
			"dates_without_records": []any{"2026-11-01", "2026-11-02", "2026-11-03", "2026-11-04", "2026-11-05"},
		},
	}
	if !reflect.DeepEqual(got["coverage"], want) || got["recorded_days"] != 3.0 ||
		got["total"].(map[string]any)["in"] != 140.0 || got["before"].(map[string]any)["in"] != 70.0 {
		t.Fatalf("coverage and totals must use the same filtered dates: %v", got)
	}
	delete(got, "coverage")
	for _, suffix := range []string{`}}`, `,"include_coverage":false}}`} {
		if legacy := usageReply(t, st, prefix+suffix); !reflect.DeepEqual(legacy, got) {
			t.Fatalf("changed default summary: %v", legacy)
		}
	}
	custom := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"custom","start_date":"2026-11-12","end_date":"2026-11-13","include_coverage":true}}`)
	coverage := custom["coverage"].(map[string]any)
	current := coverage["current"].(map[string]any)
	if _, ok := coverage["previous"]; ok || current["recorded_days"] != 2.0 || !reflect.DeepEqual(current["dates_without_records"], []any{}) {
		t.Fatalf("fully recorded calendar range: %v", custom)
	}
}

func TestUsageSummaryCoverageEmptyAcrossClockChange(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// The preceding local date lasted 23 hours.
	s := server{st: store.Open(""), loc: zone, now: func() time.Time {
		return time.Date(2026, 3, 9, 0, 30, 0, 0, zone)
	}}
	result, err := s.run("usage_summary", json.RawMessage(`{"range":"today","include_coverage":true}`))
	if err != nil {
		t.Fatal(err)
	}
	c := result.(map[string]any)["coverage"].(usage.ReportCoverage)
	if c.Previous == nil || c.Current.RecordedDays != 0 || c.Previous.RecordedDays != 0 ||
		!reflect.DeepEqual(c.Current.DatesWithoutRecords, []string{"2026-03-09"}) ||
		!reflect.DeepEqual(c.Previous.DatesWithoutRecords, []string{"2026-03-08"}) {
		t.Fatalf("expected two adjacent local dates: %+v", c)
	}
}

func TestUsageSummaryCoverageArgument(t *testing.T) {
	s := server{now: func() time.Time { t.Fatal("invalid option reached the clock"); return nowAt() }}
	for _, value := range []string{`null`, `"true"`, `1`} {
		if _, err := s.run("usage_summary", json.RawMessage(`{"range":"today","include_coverage":`+value+`}`)); err == nil {
			t.Errorf("accepted include_coverage=%s", value)
		}
	}
	if _, err := s.run("usage_top", json.RawMessage(`{"range":"today","dim":"model","include_coverage":true}`)); err == nil {
		t.Error("usage_top accepted a summary option")
	}
}
