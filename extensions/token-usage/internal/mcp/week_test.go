package mcp

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestWeekToDateAndLastWeekRankings(t *testing.T) {
	// Test clock is Friday, 2026-11-13 12:00 UTC+8.
	// week_to_date is Monday 2026-11-09 through Friday 2026-11-13 (5 days).
	// last_week is Monday 2026-11-02 through Sunday 2026-11-08 (7 days).
	// Rolling 7d is Saturday 2026-11-07 through Friday 2026-11-13 (crosses Monday boundary).
	st := store.Open("")
	at := func(date string, hour int) int64 {
		tm, err := time.ParseInLocation("2006-01-02 15", date+" "+twoDigits(hour), loc)
		if err != nil {
			t.Fatal(err)
		}
		return tm.Unix()
	}
	for machine, buckets := range map[string][]store.Bucket{
		"desk": {
			// Before last_week (excluded from both).
			{Minute: at("2026-11-01", 23), Model: "older", Input: 9000, Requests: 1},
			// Inside last_week (Mon Nov 2 and Sun Nov 8): heavy on alpha, which also falls inside rolling 7d.
			{Minute: at("2026-11-02", 0), Model: "alpha", CacheRead: 400, Requests: 2},
			{Minute: at("2026-11-08", 23), Model: "alpha", Input: 2000, Requests: 5},
			// Inside week_to_date (Mon Nov 9 and Fri Nov 13): beta leads this week, including cache writes.
			{Minute: at("2026-11-09", 0), Model: "beta", Input: 100, CacheWrite: 500, Requests: 1},
			{Minute: at("2026-11-13", 10), Model: "alpha", Input: 300, Launcher: "cli", Requests: 4},
		},
		"gpu-node": {
			{Minute: at("2026-11-08", 12), Model: "gamma", Output: 500, Launcher: "cli", Requests: 1},
			{Minute: at("2026-11-13", 9), Model: "beta", CacheRead: 200, Requests: 2},
		},
	} {
		if _, err := st.Merge(machine, buckets, loc); err != nil {
			t.Fatal(err)
		}
	}

	// Rolling 7d puts alpha first (2000 + 300 = 2300 vs beta 800), proving 7d cannot answer this week.
	rolling := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"7d","dim":"model","n":1}}`)
	rollingTop := rolling["top"].([]any)
	if len(rollingTop) != 1 || rollingTop[0].(map[string]any)["name"] != "alpha" {
		t.Fatalf("rolling 7d leader = %v, want alpha", rolling)
	}
	// Legacy rolling shape stays untouched.
	if rolling["start_date"] != nil || rolling["end_date"] != nil || rolling["recorded_days"] != nil || rollingTop[0].(map[string]any)["token_count"] != nil {
		t.Fatalf("rolling 7d wire shape changed: %v", rolling)
	}

	// week_to_date puts beta first (600 + 200 = 800 vs alpha 300), total 1100 across 2 distinct dates (Nov 9 & Nov 13).
	wtdSummary := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"week_to_date","group_by":"model"}}`)
	wtdTop := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"week_to_date","dim":"model","n":1}}`)
	for _, r := range []map[string]any{wtdSummary, wtdTop} {
		if r["range"] != "week_to_date" || r["start_date"] != "2026-11-09" || r["end_date"] != "2026-11-13" ||
			r["time_zone"] != loc.String() || r["recorded_days"] != 2.0 || r["before"] != nil {
			t.Fatalf("week_to_date envelope mismatch: %v", r)
		}
	}
	if wtdSummary["token_count"] != 1100.0 || wtdSummary["by_day"] != nil {
		t.Fatalf("week_to_date summary mismatch: %v", wtdSummary)
	}
	wtdModels := wtdSummary["by_model"].([]any)
	if len(wtdModels) != 2 || !reflect.DeepEqual(wtdTop["top"], wtdModels[:1]) {
		t.Fatalf("week_to_date rankings disagree: %v vs %v", wtdModels, wtdTop)
	}
	if leader := wtdModels[0].(map[string]any); leader["name"] != "beta" || leader["token_count"] != 800.0 {
		t.Fatalf("week_to_date leader = %v, want beta 800", leader)
	}

	// Filter + metric + dim=day on week_to_date: terminal-only sessions on desk.
	wtdDayReq := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"week_to_date","dim":"day","metric":"req","filter":{"machine":"desk","launcher":""}}}`)
	dayTop := wtdDayReq["top"].([]any)
	if wtdDayReq["recorded_days"] != 1.0 || wtdDayReq["metric"] != "req" || len(dayTop) != 1 ||
		dayTop[0].(map[string]any)["name"] != "2026-11-09" || dayTop[0].(map[string]any)["token_count"] != 600.0 {
		t.Fatalf("week_to_date filtered day ranking = %v", wtdDayReq)
	}

	// last_week covers Mon 2026-11-02 through Sun 2026-11-08 (7 days, 2 distinct recorded dates).
	lwSummary := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"last_week"}}`)
	lwTop := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"last_week","dim":"model","n":1}}`)
	for _, r := range []map[string]any{lwSummary, lwTop} {
		if r["range"] != "last_week" || r["start_date"] != "2026-11-02" || r["end_date"] != "2026-11-08" ||
			r["time_zone"] != loc.String() || r["recorded_days"] != 2.0 || r["before"] != nil {
			t.Fatalf("last_week envelope mismatch: %v", r)
		}
	}
	if lwSummary["token_count"] != 2900.0 || len(lwSummary["by_day"].([]any)) != 7 {
		t.Fatalf("last_week totals or trend length wrong: %v", lwSummary)
	}
	lwModels := lwSummary["by_model"].([]any)
	if len(lwModels) != 2 || !reflect.DeepEqual(lwTop["top"], lwModels[:1]) ||
		lwModels[0].(map[string]any)["name"] != "alpha" || lwModels[0].(map[string]any)["token_count"] != 2400.0 {
		t.Fatalf("last_week ranking wrong: %v vs %v", lwModels, lwTop)
	}
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string([]byte{byte('0' + n/10), byte('0' + n%10)})
}

func TestWeekToDateMatchesWeeklyBudgetAttribution(t *testing.T) {
	// Verify exact parity between weekly budget_status totals and week_to_date breakdowns across machines.
	st := store.Open("")
	bf := budget.Open("")
	for _, b := range []budget.Budget{
		{Span: budget.Weekly, Limit: 2000},
		{Span: budget.Weekly, Model: "alpha", Limit: 1200},
	} {
		if err := bf.Set(b); err != nil {
			t.Fatal(err)
		}
	}
	// Sunday 2026-11-08 belongs to last week and must be excluded from both weekly budget and week_to_date.
	sun := time.Date(2026, 11, 8, 22, 0, 0, 0, loc).Unix()
	mon := time.Date(2026, 11, 9, 8, 0, 0, 0, loc).Unix()
	fri := time.Date(2026, 11, 13, 10, 0, 0, 0, loc).Unix()
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: sun, Model: "alpha", Input: 5000, Requests: 1},
		{Minute: mon, Model: "alpha", Input: 700, CacheRead: 200, Requests: 2},
		{Minute: fri, Model: "beta", Output: 400, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("gpu-node", []store.Bucket{
		{Minute: fri, Model: "alpha", CacheWrite: 500, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}

	budgetRes := callAt(t, st, bf, nowAt(), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows := budgetRows(t, budgetRes)
	if len(rows) != 2 {
		t.Fatalf("budget_status rows = %v", rows)
	}
	globalUsed := rows[0]["used"].(float64)
	alphaUsed := rows[1]["used"].(float64)
	if globalUsed != 1800 || alphaUsed != 1400 || rows[1]["pace_status"] != budget.PaceExceeded {
		t.Fatalf("unexpected weekly budget status: %v", rows)
	}

	// Global week_to_date summary matches global weekly budget used and attributes across computers.
	globalWTD := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"week_to_date","group_by":"machine"}}`)
	if globalWTD["token_count"] != globalUsed {
		t.Fatalf("global week_to_date token_count=%v != weekly budget used=%v", globalWTD["token_count"], globalUsed)
	}
	// Model-filtered week_to_date top-by-machine matches model weekly budget used and ranks the burning computers.
	alphaWTD := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"week_to_date","group_by":"machine","filter":{"model":"alpha"}}}`)
	if alphaWTD["token_count"] != alphaUsed {
		t.Fatalf("alpha week_to_date token_count=%v != weekly budget used=%v", alphaWTD["token_count"], alphaUsed)
	}
	machines := alphaWTD["by_machine"].([]any)
	if len(machines) != 2 ||
		machines[0].(map[string]any)["name"] != "desk" || machines[0].(map[string]any)["token_count"] != 900.0 ||
		machines[1].(map[string]any)["name"] != "gpu-node" || machines[1].(map[string]any)["token_count"] != 500.0 {
		t.Fatalf("alpha weekly machine attribution = %v", machines)
	}
}

func TestWeeklyCalendarBoundariesAndDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		zone     *time.Location
		utc      string
		wtdStart string
		wtdEnd   string
		wtdDays  int
		lwStart  string
		lwEnd    string
	}{
		{
			name:     "Monday just after midnight in UTC+8",
			zone:     shanghai,
			utc:      "2026-11-08T16:00:00Z", // Mon 2026-11-09 00:00+08
			wtdStart: "2026-11-09", wtdEnd: "2026-11-09", wtdDays: 1,
			lwStart: "2026-11-02", lwEnd: "2026-11-08",
		},
		{
			name:     "Sunday one second before Monday reset in UTC+8",
			zone:     shanghai,
			utc:      "2026-11-08T15:59:59Z", // Sun 2026-11-08 23:59:59+08
			wtdStart: "2026-11-02", wtdEnd: "2026-11-08", wtdDays: 7,
			lwStart: "2026-10-26", lwEnd: "2026-11-01",
		},
		{
			name:     "Year rollover week crossing Dec 31 and Jan 1",
			zone:     time.UTC,
			utc:      "2026-01-01T10:00:00Z", // Thu 2026-01-01
			wtdStart: "2025-12-29", wtdEnd: "2026-01-01", wtdDays: 4,
			lwStart: "2025-12-22", lwEnd: "2025-12-28",
		},
		{
			name:     "Leap year week including Feb 29",
			zone:     time.UTC,
			utc:      "2024-03-03T12:00:00Z", // Sun 2024-03-03
			wtdStart: "2024-02-26", wtdEnd: "2024-03-03", wtdDays: 7,
			lwStart: "2024-02-19", lwEnd: "2024-02-25",
		},
		{
			name:     "New York Monday after 23-hour spring-forward Sunday",
			zone:     ny,
			utc:      "2024-03-11T04:05:00Z", // Mon 2024-03-11 00:05 EDT
			wtdStart: "2024-03-11", wtdEnd: "2024-03-11", wtdDays: 1,
			lwStart: "2024-03-04", lwEnd: "2024-03-10",
		},
		{
			name:     "New York Monday after 25-hour fall-back Sunday",
			zone:     ny,
			utc:      "2024-11-04T05:05:00Z", // Mon 2024-11-04 00:05 EST
			wtdStart: "2024-11-04", wtdEnd: "2024-11-04", wtdDays: 1,
			lwStart: "2024-10-28", lwEnd: "2024-11-03",
		},
		{
			name:     "Havana Monday after midnight-DST-skip Sunday",
			zone:     havana,
			utc:      "2024-03-11T04:30:00Z", // Mon 2024-03-11 00:30 CDT (2024-03-10 skipped 00:00..00:59)
			wtdStart: "2024-03-11", wtdEnd: "2024-03-11", wtdDays: 1,
			lwStart: "2024-03-04", lwEnd: "2024-03-10",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.utc)
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range []struct {
				rng, start, end string
				days            int
			}{
				{weekToDate, tc.wtdStart, tc.wtdEnd, tc.wtdDays},
				{lastWeek, tc.lwStart, tc.lwEnd, 7},
			} {
				reads := 0
				s := server{st: store.Open(""), loc: tc.zone, now: func() time.Time {
					reads++
					return now
				}}
				r, err := s.readUsage(check.rng, nil)
				if err != nil {
					t.Fatalf("%s failed: %v", check.rng, err)
				}
				if reads != 1 {
					t.Errorf("%s clock reads = %d, want 1", check.rng, reads)
				}
				if len(r.Trend) != check.days || r.Trend[0].Date != check.start || r.Trend[len(r.Trend)-1].Date != check.end {
					t.Errorf("%s window = %s..%s (%d days), want %s..%s (%d days)",
						check.rng, r.Trend[0].Date, r.Trend[len(r.Trend)-1].Date, len(r.Trend), check.start, check.end, check.days)
				}
			}
		})
	}
}

func TestWeeklyRangesEmptyTiesDiscoveryAndReadOnly(t *testing.T) {
	// Empty history returns recorded_days=0 and empty slices.
	for _, rng := range []string{weekToDate, lastWeek} {
		empty := usageReply(t, store.Open(""), `{"name":"usage_summary","arguments":{"range":"`+rng+`","group_by":"model"}}`)
		if empty["recorded_days"] != 0.0 || empty["token_count"] != 0.0 || !reflect.DeepEqual(empty["by_model"], []any{}) {
			t.Fatalf("%s empty reply = %v", rng, empty)
		}
		emptyTop := usageReply(t, store.Open(""), `{"name":"usage_top","arguments":{"range":"`+rng+`","dim":"machine"}}`)
		if emptyTop["recorded_days"] != 0.0 || !reflect.DeepEqual(emptyTop["top"], []any{}) {
			t.Fatalf("%s empty top = %v", rng, emptyTop)
		}
	}

	// Tied leaders preserve both entries sorted by name.
	st := store.Open("")
	tue := time.Date(2026, 11, 10, 12, 0, 0, 0, loc).Unix()
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: tue, Model: "zeta", Input: 500, Requests: 1},
		{Minute: tue, Model: "alpha", Output: 500, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	tied := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"week_to_date","group_by":"model"}}`)
	rows := tied["by_model"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["name"] != "alpha" || rows[1].(map[string]any)["name"] != "zeta" ||
		rows[0].(map[string]any)["token_count"] != 500.0 || rows[1].(map[string]any)["token_count"] != 500.0 {
		t.Fatalf("tied week_to_date leaders = %v", rows)
	}

	// tools/list advertises week_to_date and last_week on usage_summary and usage_top only.
	res := call(t, st, budget.Open(""), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	var advertised []string
	for _, entry := range res["result"].(map[string]any)["tools"].([]any) {
		tool := entry.(map[string]any)
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		field, ok := props["range"].(map[string]any)
		if !ok {
			continue
		}
		enums := field["enum"].([]any)
		if slices.Contains(enums, weekToDate) && slices.Contains(enums, lastWeek) {
			advertised = append(advertised, tool["name"].(string))
		}
	}
	if !slices.Equal(advertised, []string{"usage_summary", "usage_top"}) {
		t.Fatalf("tools advertising weekly ranges = %v, want [usage_summary usage_top]", advertised)
	}

	// Read-only invariant: calling week_to_date and last_week leaves disk state untouched.
	dir := t.TempDir()
	diskStore := store.Open(dir)
	diskBudget := budget.Open(dir)
	if _, err := diskStore.Merge("m-a", []store.Bucket{{Minute: tue, Model: "alpha", Input: 250}}, loc); err != nil {
		t.Fatal(err)
	}
	if err := diskBudget.Set(budget.Budget{Span: budget.Weekly, Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		out := make(map[string]string, len(entries))
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			out[e.Name()] = string(b)
		}
		return out
	}
	before := snapshot()
	_ = call(t, diskStore, diskBudget, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_summary","arguments":{"range":"week_to_date"}}}`+"\n")
	_ = call(t, diskStore, diskBudget, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_top","arguments":{"range":"last_week","dim":"machine"}}}`+"\n")
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("weekly read queries mutated files on disk")
	}
}

func TestWeeklyQueriesConcurrentWithStoreMerge(t *testing.T) {
	st := store.Open("")
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Weekly, Limit: 10000}); err != nil {
		t.Fatal(err)
	}
	mon := time.Date(2026, 11, 9, 9, 0, 0, 0, loc).Unix()
	prevWed := time.Date(2026, 11, 4, 9, 0, 0, 0, loc).Unix()
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: prevWed, Model: "alpha", Input: 100, Requests: 1},
		{Minute: mon, Model: "alpha", Input: 200, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	const iters = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)

	// Writer goroutine continuously merges new buckets into this week.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			if _, err := st.Merge("m-b", []store.Bucket{
				{Minute: mon + int64(i)*60, Model: "beta", Input: 50, Requests: 1},
			}, loc); err != nil {
				errs <- err
				return
			}
		}
	}()

	// Concurrent reader goroutines query week_to_date, last_week, and budget_status.
	queries := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_summary","arguments":{"range":"week_to_date","group_by":"machine"}}}` + "\n",
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_top","arguments":{"range":"last_week","dim":"model","n":3}}}` + "\n",
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}` + "\n",
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		q := queries[w%len(queries)]
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				res := call(t, st, bf, q)
				if result, ok := res["result"].(map[string]any); !ok || result["isError"] == true {
					errs <- os.ErrInvalid
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent query/merge failed: %v", err)
	}
}
