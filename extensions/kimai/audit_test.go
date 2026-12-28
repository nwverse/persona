package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func auditAt(t *testing.T, s string) time.Time {
	t.Helper()
	x, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return x.UTC()
}

func fixtureAudit(t *testing.T, zone, from, through, now string, entries []auditEntry) auditReport {
	t.Helper()
	span, err := newAuditSpan(zone, from, through, auditAt(t, now))
	if err != nil {
		t.Fatal(err)
	}
	report, err := measureTime(t.Context(), span, entries)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCoverageSeparatesUnionConcurrentTimeAndDoubleCounting(t *testing.T) {
	base := auditAt(t, "2028-02-29T00:00:00Z").Unix()
	entries := []auditEntry{
		{id: 11, start: base - 900, stop: base + 3600, saved: 4500, known: true},
		{id: 12, start: base + 1800, stop: base + 5400, saved: 2700, known: true},
		{id: 13, start: base + 2700, stop: base + 4500, saved: 1800, known: true},
		{id: 14, start: base + 5400, stop: base + 7200},
		{id: 15, start: base + 7200, running: true},
	}
	got := fixtureAudit(t, "UTC", "2028-02-29", "2028-02-29", "2028-02-29T02:30:00Z", entries)
	// 00:30–00:45 two, 00:45–01:00 three, 01:00–01:15 two.
	m := got.Totals
	if m.Entries != 5 || m.Running != 1 || m.Elapsed != 12600 || m.Covered != 9000 || m.Concurrent != 2700 || m.Excess != 3600 ||
		m.Peak != 3 || m.RunningSeconds != 1800 || got.CarryIn != 1 || got.Clipped != 1 || len(got.Days) != 1 || got.Days[0].Totals != m {
		t.Fatal(got)
	}
	if got.Saved.Compared != 2 || got.Saved.Different != 1 || got.Saved.Seconds != 4500 || got.Saved.Delta != -900 ||
		got.Saved.Missing != 1 || len(got.Overlaps) != 3 || !slices.Equal(got.Overlaps[1].IDs, []int64{11, 12, 13}) {
		t.Fatal(got)
	}
	if !got.Entries[0].Clipped || got.Entries[0].Saved != nil || got.Entries[1].Saved == nil || *got.Entries[1].Saved != 2700 ||
		got.Entries[4].Saved != nil || !got.Entries[4].Running {
		t.Fatal(got.Entries)
	}
}

func TestActualDayLengthAndTimersSpanningTransitions(t *testing.T) {
	for _, tc := range []struct {
		zone, day, begin, end string
		seconds               int64
	}{
		{"America/New_York", "2028-03-12", "2028-03-12T00:00:00-05:00", "2028-03-13T00:00:00-04:00", 23 * 3600},
		{"America/New_York", "2028-11-05", "2028-11-05T00:00:00-04:00", "2028-11-06T00:00:00-05:00", 25 * 3600},
		{"Australia/Lord_Howe", "2028-04-02", "2028-04-02T00:00:00+11:00", "2028-04-03T00:00:00+10:30", 24*3600 + 1800},
		{"Asia/Kathmandu", "2028-02-29", "2028-02-29T00:00:00+05:45", "2028-03-01T00:00:00+05:45", 86400},
	} {
		row := auditEntry{id: 9, start: auditAt(t, tc.begin).Unix(), stop: auditAt(t, tc.end).Unix()}
		got := fixtureAudit(t, tc.zone, tc.day, tc.day, "2028-12-01T00:00:00Z", []auditEntry{row})
		if got.Totals.Elapsed != tc.seconds || got.Totals.Covered != tc.seconds || got.Totals.Concurrent != 0 ||
			got.Days[0].Window != tc.seconds || got.Clipped != 0 || got.Days[0].Date != tc.day {
			t.Fatal(tc, got)
		}
	}
}

func TestDailySplitHasNoPhantomOverlapOrRepeatedDuration(t *testing.T) {
	base := auditAt(t, "2028-03-01T00:00:00Z").Unix()
	rows := []auditEntry{
		{id: 1, start: base - 3600, stop: base + 3600, known: true, saved: 7000},
		{id: 2, start: base - 60, stop: base + 60, known: true, saved: 120},
		{id: 3, start: base + 3600, stop: base + 7200, known: true, saved: 3600},
		{id: 4, start: base - 2*86400, stop: base - 86400},
		{id: 5, start: base + 86400, stop: base + 86500},
	}
	got := fixtureAudit(t, "UTC", "2028-02-29", "2028-03-01", "2028-03-05T00:00:00Z", rows)
	if got.Totals.Entries != 3 || got.Totals.Concurrent != 120 || got.Totals.Covered != 10800 || got.Saved.Compared != 3 ||
		got.Saved.Delta != -200 || len(got.Days) != 2 || got.Days[0].Totals.Entries != 2 || got.Days[1].Totals.Entries != 3 ||
		got.Days[0].Totals.Covered != 3600 || got.Days[1].Totals.Covered != 7200 || len(got.Overlaps) != 2 {
		t.Fatal(got)
	}
	if got.Overlaps[0].Seconds != 60 || got.Overlaps[1].Seconds != 60 || !got.Overlaps[0].End.Equal(got.Overlaps[1].Start) {
		t.Fatal(got.Overlaps)
	}
}

func TestSkippedAccountDateAndBadArgumentsCannotYieldMisleadingTotals(t *testing.T) {
	now := auditAt(t, "2028-03-01T00:00:00Z")
	if _, err := newAuditSpan("Pacific/Apia", "2011-12-30", "2011-12-30", now); !errors.Is(err, errAuditRange) {
		t.Fatal(err)
	}
	for _, zone := range []string{"Local", "", "../missing", "right/Europe/Paris", "Etc/MadeUp"} {
		if _, err := newAuditSpan(zone, "2028-02-29", "2028-03-01", now); !errors.Is(err, errAuditData) {
			t.Fatal(zone, err)
		}
	}
	for _, text := range []string{
		`{}`, `{"from":"2028-01-01","through":"2028-02-01"}`,
		`{"from":"2028-01-01","through":"2028-01-10","offset":20}`,
		`{"from":"2028-01-01","through":"2028-01-10","offset":-1}`,
		`{"from":"2028-01-01","through":"2028-01-10","user":"all"}`,
		`{"from":"2028-01-01","through":"2028-01-10","revision":null}`,
		`{"from":"2028-01-01","through":"2028-01-10","section":null}`,
		`{"from":"2028-01-01","through":"2028-01-10","section":"all"}`,
		`{"from":"2028-01-01","through":"2028-01-10","section":"days","section":"entries"}`,
		`{"from":"2028-01-01","through":"2028-01-10","as_of":"2028-02-01T00:00:00Z"}`,
		`{"from":"2028-01-01","Through":"2028-01-10"}`,
		`{"from":"2028-01-01","through":"2028-01-10"}{}`,
	} {
		if _, _, err := parseAudit([]byte(text), now); err == nil {
			t.Error(text)
		}
	}
	span, err := newAuditSpan("UTC", "2028-01-01", "2028-01-31", now)
	if err != nil || len(span.dates) != 31 {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := measureTime(ctx, span, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestConcurrentIDSampleAndStableDetailPages(t *testing.T) {
	now := "2028-02-29T10:00:00Z"
	start := auditAt(t, now).Add(-time.Hour).Unix()
	var entries []auditEntry
	for i := int64(41); i > 0; i-- {
		entries = append(entries, auditEntry{id: i, start: start, stop: start + 3600})
	}
	r := fixtureAudit(t, "UTC", "2028-02-29", "2028-02-29", now, entries)
	if r.Totals.Excess != 40*3600 || r.Totals.Concurrent != 3600 || r.Totals.Peak != 41 ||
		len(r.Overlaps) != 1 || !r.Overlaps[0].More || !slices.Equal(r.Overlaps[0].IDs, []int64{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatal(r)
	}
	token := strings.Repeat("1", 64)
	for _, offset := range []int{0, 20, 40} {
		text, err := reviewPage(auditArgs{Section: "entries", Revision: token, Offset: offset}, r, token)
		var p auditPage
		if err != nil || json.Unmarshal([]byte(text), &p) != nil || p.Matches != 41 || len(p.Days) != 0 || len(p.Overlaps) != 0 ||
			p.Totals != r.Totals || p.Entries[0].ID != int64(offset+1) || (offset < 40 && p.Next != offset+20) ||
			(offset == 40 && (p.Next != 0 || len(p.Entries) != 1)) {
			t.Fatal(err, text)
		}
	}
}

func TestTimeSweepMatchesASecondBySecondReference(t *testing.T) {
	start := auditAt(t, "2028-02-29T23:59:00Z").Unix()
	for n := 1; n <= 13; n++ {
		var rows []auditEntry
		var counted [120]int
		for i := 0; i < n; i++ {
			a := (7*i + 3*n) % 80
			b := a + 1 + (19*i+11*n)%40
			rows = append(rows, auditEntry{id: int64(i + 1), start: start + int64(a), stop: start + int64(b)})
			for j := a; j < b; j++ {
				counted[j]++
			}
		}
		got := fixtureAudit(t, "UTC", "2028-02-29", "2028-03-01", "2028-03-02T09:00:00Z", rows)
		var elapsed, covered, simultaneous int64
		peak := 0
		for _, k := range counted {
			elapsed += int64(k)
			peak = max(peak, k)
			if k > 0 {
				covered++
			}
			if k > 1 {
				simultaneous++
			}
		}
		if m := got.Totals; m.Covered != covered || m.Elapsed != elapsed || m.Excess != elapsed-covered ||
			m.Concurrent != simultaneous || m.Peak != peak {
			t.Fatal(n, got)
		}
	}
}
