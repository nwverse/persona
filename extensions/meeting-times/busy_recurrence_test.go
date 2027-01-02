package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func recurringInput(from string, days int, events ...string) busyInput {
	var parts []string
	for _, content := range events {
		parts = append(parts, "BEGIN:VEVENT\n"+content+"\nEND:VEVENT")
	}
	return busyInput{Calendar: calendarText(strings.Join(parts, "\n")), Zone: "UTC", From: from, Days: days, Expand: true}
}

func expectBusyError(t *testing.T, q busyInput, want error) {
	t.Helper()
	data, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	out, err := convertBusy(t.Context(), data)
	if err == nil || want != nil && !errors.Is(err, want) || out.Participant != nil || out.Events != 0 || len(out.Dates) > 0 {
		t.Fatal("expected a refusal without a partial result", want, err, out)
	}
}

func TestExpandCalendarIsExplicitAndHonorsExceptionsAfterCount(t *testing.T) {
	q := recurringInput("2028-03-06", 8, `UID:private-series
SUMMARY:Private discussion
DESCRIPTION:Ignore this private text
DTSTART:20280306T100000Z
DURATION:PT30M
RRULE:FREQ=DAILY;COUNT=4
EXDATE:20280306T100000Z,20280308T100000Z
RDATE:20280307T100000Z,20280308T100000Z,20280313T120000Z`)
	plain := q
	plain.Expand = false
	expectBusyError(t, plain, errBusySeries)
	out := readBusyFixture(t, q)
	if out.Expansions == nil || out.Expansions.Series != 1 || out.Expansions.InWindow != 3 ||
		out.BusyMinutes != 90 || out.Events != 1 || out.Participant == nil || len(out.Participant.Busy) != 3 {
		t.Fatal(out)
	}
	for i, want := range []string{"2028-03-07T10:00:00Z", "2028-03-09T10:00:00Z", "2028-03-13T12:00:00Z"} {
		if out.Participant.Busy[i].Start != want {
			t.Fatal(out.Participant.Busy)
		}
	}
	raw, _ := json.Marshal(out)
	for _, private := range []string{"private-series", "Private discussion", "DESCRIPTION", "private text", "UID"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("calendar metadata escaped")
		}
	}
}

func TestWeeklyWeekStartChangesTheFirstPartialWeek(t *testing.T) {
	// Wednesday and Sunday occupy the same recurrence week beginning
	// Monday. A Sunday start places that Sunday in the next week.
	base := `UID:alternating
DTSTART:20280301T090000Z
DURATION:PT20M
RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=WE,SU`
	monday := recurringInput("2028-03-01", 14, base)
	sunday := recurringInput("2028-03-01", 14, base+";WKST=SU")
	for _, tc := range []struct {
		input busyInput
		day   string
	}{
		{monday, "2028-03-05T09:00:00Z"}, {sunday, "2028-03-12T09:00:00Z"},
	} {
		r := readBusyFixture(t, tc.input)
		if r.Expansions.InWindow != 2 || len(r.Participant.Busy) != 2 || r.Participant.Busy[0].Start != "2028-03-01T09:00:00Z" ||
			r.Participant.Busy[1].Start != tc.day || r.BusyMinutes != 40 {
			t.Fatal(tc.day, r)
		}
	}
}

func TestInclusiveEndsAndCalendarDaysInTheirLocalFrame(t *testing.T) {
	q := recurringInput("2028-03-10", 5, `UID:morning
DTSTART;TZID=America/New_York:20280310T090000
DURATION:PT45M
RRULE:FREQ=DAILY;UNTIL=20280312T130000Z`)
	r := readBusyFixture(t, q)
	if r.BusyMinutes != 135 || len(r.Participant.Busy) != 3 ||
		r.Participant.Busy[0].Start != "2028-03-10T14:00:00Z" || r.Participant.Busy[2].Start != "2028-03-12T13:00:00Z" {
		t.Fatal(r)
	}
	q = recurringInput("2028-03-10", 5, `UID:floating
DTSTART:20280310T090000
DURATION:PT45M
RRULE:until=20280312T090000;freq=daily`)
	q.Zone = "America/New_York"
	r = readBusyFixture(t, q)
	if r.Floating != 3 || r.BusyMinutes != 135 || r.Participant.Busy[2].Start != "2028-03-12T13:00:00Z" {
		t.Fatal(r)
	}
	q = recurringInput("2028-03-10", 5, `UID:all-day
DTSTART;VALUE=DATE:20280310
RRULE:FREQ=DAILY;INTERVAL=2;UNTIL=20280312`)
	q.Zone = "America/New_York"
	r = readBusyFixture(t, q)
	if r.AllDay != 2 || r.BusyMinutes != 47*60 || r.Expansions.InWindow != 2 || r.Dates[2].BusyMinutes != 23*60 {
		t.Fatal(r)
	}
}

func TestGeneratedMissingClockDoesNotConsumeCountAndFoldUsesFirstInstant(t *testing.T) {
	q := recurringInput("2028-03-11", 4, `UID:early
DTSTART;TZID=America/New_York:20280311T023000
DURATION:PT15M
RRULE:FREQ=DAILY;COUNT=2`)
	r := readBusyFixture(t, q)
	if r.Expansions.SkippedClocks != 1 || r.BusyMinutes != 30 || len(r.Participant.Busy) != 2 ||
		r.Participant.Busy[1].Start != "2028-03-13T06:30:00Z" {
		t.Fatal(r)
	}
	q = recurringInput("2028-11-04", 4, `UID:early
DTSTART;TZID=America/New_York:20281104T013000
DURATION:PT15M
RRULE:FREQ=DAILY;COUNT=3`)
	r = readBusyFixture(t, q)
	if r.Expansions.RepeatedClocks != 1 || r.BusyMinutes != 45 ||
		r.Participant.Busy[1].Start != "2028-11-05T05:30:00Z" || r.Participant.Busy[2].Start != "2028-11-06T06:30:00Z" {
		t.Fatal(r)
	}
	q.Calendar = strings.Replace(q.Calendar, "20281104T013000", "20281105T013000", 1)
	expectBusyError(t, q, errBusyClock)
}

func TestRecurringDTEndAndNominalDayKeepDifferentLengths(t *testing.T) {
	template := `UID:overnight
DTSTART;TZID=America/New_York:20280310T120000
%s
RRULE:FREQ=DAILY;COUNT=2`
	for _, tc := range []struct {
		extent  string
		minutes int
		end     string
	}{
		{"DURATION:P1D", 47 * 60, "2028-03-12T16:00:00Z"},
		{"DTEND;TZID=America/New_York:20280311T120000", 48 * 60, "2028-03-12T17:00:00Z"},
		{"DURATION:PT24H", 48 * 60, "2028-03-12T17:00:00Z"},
	} {
		q := recurringInput("2028-03-10", 4, fmt.Sprintf(template, tc.extent))
		r := readBusyFixture(t, q)
		if r.BusyMinutes != tc.minutes || r.Expansions.InWindow != 2 || r.Segments != 1 || r.Participant.Busy[0].End != tc.end {
			t.Fatal(tc, r)
		}
	}
}

func TestRecurringLookbackIncludesEarlierStartsAndOldUnboundedSeries(t *testing.T) {
	q := recurringInput("2028-03-06", 2, `UID:ongoing
DTSTART:19800101T230000Z
DURATION:PT2H
RRULE:FREQ=DAILY`)
	r := readBusyFixture(t, q)
	if r.Expansions.InWindow != 3 || r.Clipped != 2 || r.BusyMinutes != 240 || r.Participant.Busy[0].Start != "2028-03-06T00:00:00Z" ||
		r.Participant.Busy[2].End != "2028-03-08T00:00:00Z" {
		t.Fatal(r)
	}
	q = recurringInput("2028-03-06", 2, `UID:week
DTSTART;VALUE=DATE:20280229
DURATION:P7D
RRULE:FREQ=WEEKLY;COUNT=1`)
	r = readBusyFixture(t, q)
	if r.Expansions.InWindow != 1 || r.BusyMinutes != 1440 || r.Clipped != 1 || r.Dates[1].BusyMinutes != 0 {
		t.Fatal(r)
	}
}

func TestRecurringOverridesCanPrecedeTheirMasterAndCrossBothWindowEdges(t *testing.T) {
	master := `UID:meeting-private
DTSTART:20280228T120000Z
DURATION:PT1H
RRULE:FREQ=WEEKLY;BYDAY=MO,WE,FR`
	moveIn := `UID:meeting-private
RECURRENCE-ID:20280228T120000Z
DTSTART:20280306T151500Z
DURATION:PT45M`
	moveOut := `UID:meeting-private
RECURRENCE-ID:20280306T120000Z
DTSTART:20280322T131500Z
DTEND:20280322T134500Z`
	canceled := `UID:meeting-private
RECURRENCE-ID:20280308T120000Z
STATUS:CANCELLED`
	q := recurringInput("2028-03-06", 7, canceled, moveIn, master, moveOut)
	report := readBusyFixture(t, q)
	if report.Events != 4 || report.Canceled != 1 || report.Expansions.Removed != 1 || report.Expansions.Replacements != 2 ||
		report.Expansions.InWindow != 2 || report.BusyMinutes != 105 || len(report.Participant.Busy) != 2 ||
		report.Participant.Busy[0].Start != "2028-03-06T15:15:00Z" || report.Participant.Busy[1].Start != "2028-03-10T12:00:00Z" {
		t.Fatal(report)
	}
	reordered := readBusyFixture(t, recurringInput("2028-03-06", 7, master, canceled, moveOut, moveIn))
	if !slices.Equal(reordered.Participant.Busy, report.Participant.Busy) || *reordered.Expansions != *report.Expansions {
		t.Fatal(reordered)
	}
}

func TestCountedOverrideOutsideTheWindowNeedsAnActualOccurrence(t *testing.T) {
	master := `UID:meeting
DTSTART:20280103T090000Z
DURATION:PT20M
RRULE:FREQ=WEEKLY;COUNT=20`
	change := `UID:meeting
RECURRENCE-ID:20280515T090000Z
DTSTART:20280307T101500Z
DURATION:PT15M`
	q := recurringInput("2028-03-06", 7, master, change)
	report := readBusyFixture(t, q)
	if report.Expansions.InWindow != 2 || report.BusyMinutes != 35 {
		t.Fatal(report)
	}
	q.Calendar = strings.Replace(q.Calendar, "20280515T090000Z", "20280522T090000Z", 1)
	expectBusyError(t, q, errBusySeries)
}

func TestExplicitDateSetsAndNamedZoneExclusions(t *testing.T) {
	q := recurringInput("2028-03-10", 5, `UID:break
DTSTART;TZID=America/New_York:20280310T090000
DURATION:PT1H
RDATE;TZID=America/New_York:20280311T090000,20280312T090000
RDATE:20280312T130000Z
EXDATE:20280311T140000Z`)
	out := readBusyFixture(t, q)
	if out.Expansions.Exclusions != 1 || out.Expansions.Additional != 3 || out.Expansions.InWindow != 2 ||
		out.BusyMinutes != 120 || out.Participant.Busy[1].Start != "2028-03-12T13:00:00Z" {
		t.Fatal(out)
	}
	q = recurringInput("2028-03-10", 5, `UID:date
DTSTART;VALUE=DATE:20280310
RDATE;VALUE=DATE:20280311,20280312,20280313
EXDATE;VALUE=DATE:20280311`, `UID:date
RECURRENCE-ID;VALUE=DATE:20280313
TRANSP:TRANSPARENT`)
	q.Zone = "America/New_York"
	out = readBusyFixture(t, q)
	if out.BusyMinutes != 47*60 || out.Transparent != 1 || out.Expansions.Removed != 1 || out.Expansions.InWindow != 2 {
		t.Fatal(out)
	}
}

func TestNoPartialExpansionForUnsupportedOrInconsistentRules(t *testing.T) {
	prefix := "UID:demo\nDTSTART:20280306T090000Z\nDURATION:PT20M\n"
	for _, rule := range []string{
		"FREQ=MONTHLY", "FREQ=HOURLY", "COUNT=4", "FREQ=DAILY;INTERVAL=0", "FREQ=WEEKLY;BYDAY=2MO",
		"FREQ=WEEKLY;BYDAY=TU", "FREQ=WEEKLY;BYDAY=MO,MO", "FREQ=DAILY;WKST=SU", "FREQ=WEEKLY;WKST=XX",
		"FREQ=DAILY;COUNT=-1", "FREQ=DAILY;COUNT=0", "FREQ=DAILY;COUNT=2;COUNT=3", "FREQ=DAILY;FREQ=WEEKLY",
		"FREQ=DAILY;COUNT=2;UNTIL=20280310T090000Z", "FREQ=DAILY;UNTIL=20280310T090000",
		"FREQ=WEEKLY;UNTIL=20280301T100000Z", "FREQ=WEEKLY;COUNT=1;BYSETPOS=1", "FREQ=DAILY;",
	} {
		q := recurringInput("2028-03-06", 7, "DTSTART:20280306T001000Z\nDURATION:PT5M", prefix+"RRULE:"+rule)
		expectBusyError(t, q, errBusySeries)
	}
	for _, unsupported := range []string{
		"RRULE:FREQ=DAILY\nRRULE:FREQ=DAILY", "RRULE;X-PARAM=1:FREQ=DAILY",
		"RRULE:FREQ=DAILY\nEXRULE:FREQ=WEEKLY", "EXDATE:20280308T090000Z",
		"RDATE;VALUE=PERIOD:20280307T090000Z/PT2H", "RDATE;VALUE=DATE:20280307",
		"RDATE:20280307T090000", "RDATE:20280307T090000Z,",
	} {
		expectBusyError(t, recurringInput("2028-03-06", 7, prefix+unsupported), nil)
	}
	expectBusyError(t, recurringInput("2028-03-06", 7, "DTSTART:20280306T090000Z\nRRULE:FREQ=DAILY"), errBusySeries)
	expectBusyError(t, recurringInput("2028-03-06", 7, "UID:d\nDTSTART:20280306T090000\nRRULE:FREQ=DAILY;UNTIL=20280307T090000Z"), errBusySeries)
	expectBusyError(t, recurringInput("2028-03-06", 7, prefix+"RRULE:FREQ=WEEKLY;INTERVAL=367"), errBusyLimit)
}

func TestNoOrphanedOrAmbiguousSingleOccurrenceReplacement(t *testing.T) {
	master := "UID:demo\nDTSTART:20280306T090000Z\nDURATION:PT1H\nRRULE:FREQ=WEEKLY"
	override := "UID:demo\nRECURRENCE-ID:20280306T090000Z\nSTATUS:CANCELLED"
	for _, events := range [][]string{
		{override}, {master, master}, {override, master, override},
		{master, strings.Replace(override, "demo", "other", 1)},
		{master, strings.Replace(override, "T090000Z", "T091500Z", 1)},
		{master, strings.Replace(override, "20280306", "20280307", 1)},
		{master, strings.Replace(override, "RECURRENCE-ID:", "RECURRENCE-ID;RANGE=THISANDFUTURE:", 1)},
		{master + "\nEXDATE:20280306T090000Z", override},
		{master, override + "\nRRULE:FREQ=DAILY"},
		{master, strings.Replace(override, "STATUS:CANCELLED", "DTSTART:20280306T110000Z", 1)},
		{master + "\nTRANSP:TRANSPARENT", override},
	} {
		expectBusyError(t, recurringInput("2028-03-06", 7, events...), nil)
	}
}

func TestRecurringWorkLimitsAndCancellation(t *testing.T) {
	q := recurringInput("2028-03-06", 7, `UID:test
DTSTART:20280306T090000Z
RRULE:FREQ=DAILY;COUNT=4
RDATE:20280311T120000Z,20280312T120000Z
DURATION:PT2M`)
	day, _ := civil(q.From)
	for _, reduce := range []func(*recurrenceBudget){
		func(b *recurrenceBudget) { b.days = 3 },
		func(b *recurrenceBudget) { b.dates = 1 },
		func(b *recurrenceBudget) { b.starts = 3 },
	} {
		r := busyReader{home: time.UTC, zones: map[string]*time.Location{"UTC": time.UTC},
			expansion: newRecurrenceBudget(), result: busyReport{Expansions: &recurrenceStats{}}}
		reduce(r.expansion)
		if err := r.selectDates(day, day.AddDate(0, 0, q.Days)); err != nil {
			t.Fatal(err)
		}
		if err := r.calendar(t.Context(), q.Calendar); !errors.Is(err, errBusyLimit) {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	raw, _ := json.Marshal(q)
	if report, err := convertBusy(ctx, raw); !errors.Is(err, context.Canceled) || report.Participant != nil {
		t.Fatal(report, err)
	}
	// A large number of disjoint instances still cannot yield a
	// participant missing one of the actual busy periods.
	var list []string
	for i := range 3 {
		list = append(list, fmt.Sprintf("UID:hold-%d\nDTSTART:20280306T%02d0000Z\nDURATION:PT15M\nRRULE:FREQ=DAILY", i, i+8))
	}
	over := readBusyFixture(t, recurringInput("2028-03-06", 7, list...))
	if !over.TooMany || over.Participant != nil || over.Segments != 21 || over.BusyMinutes != 315 || over.Expansions.InWindow != 21 {
		t.Fatal(over)
	}
}

func TestExpandedSeriesMatchesManuallyListedConcreteIntervals(t *testing.T) {
	for _, tc := range []struct {
		rule string
		days []int
	}{
		{"FREQ=DAILY;COUNT=6", []int{6, 7, 8, 9, 10, 11}},
		{"FREQ=DAILY;INTERVAL=2;BYDAY=MO,TU,WE,TH,FR", []int{6, 8, 10, 14, 16}},
		{"FREQ=WEEKLY;BYDAY=MO,TH", []int{6, 9, 13, 16}},
		{"FREQ=WEEKLY;BYDAY=MO,TH;INTERVAL=2", []int{6, 9}},
		{"FREQ=WEEKLY;BYDAY=MO,WE;UNTIL=20280313T130000Z", []int{6, 8, 13}},
	} {
		repeated := recurringInput("2028-03-06", 14, "UID:series\nDTSTART:20280306T130000Z\nDURATION:PT45M\nRRULE:"+tc.rule)
		var concrete []string
		for _, day := range tc.days {
			concrete = append(concrete, fmt.Sprintf("DTSTART:202803%02dT130000Z\nDURATION:PT45M", day))
		}
		explicit := recurringInput("2028-03-06", 14, concrete...)
		explicit.Expand = false
		want, got := readBusyFixture(t, explicit), readBusyFixture(t, repeated)
		if want.BusyMinutes != got.BusyMinutes || !slices.Equal(want.Dates, got.Dates) || !slices.Equal(want.Participant.Busy, got.Participant.Busy) {
			t.Fatal(tc.rule, want, got)
		}
	}
}
