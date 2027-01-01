package devices

import (
	"context"
	"testing"
	"time"
	_ "time/tzdata"

	"pgregory.net/rapid"
)

// TestUsageDayDSTProperties verifies calendar day-start, range validation, day/hour/pace
// boundary monotonicity, and annual review day-bound invariants across IANA time zones
// with midnight spring-forward DST, East-of-UTC repeated midnights, multi-hour fall-back,
// half-hour offsets, 30-minute DST transitions, and skipped date-line calendar days.
func TestUsageDayDSTProperties(t *testing.T) {
	zoneNames := []string{
		"UTC",
		"America/Santiago",
		"America/Havana",
		"America/Asuncion",
		"America/Sao_Paulo",
		"Asia/Amman",
		"Asia/Gaza",
		"Antarctica/Casey",
		"America/New_York",
		"Australia/Lord_Howe",
		"Asia/Kolkata",
		"Pacific/Apia",
		"Pacific/Kiritimati",
	}
	locs := make([]*time.Location, 0, len(zoneNames))
	for _, name := range zoneNames {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatalf("load location %s: %v", name, err)
		}
		locs = append(locs, loc)
	}

	// Curated anchor dates near known midnight/date-line transitions plus arbitrary dates.
	anchors := [][3]int{
		{2024, 9, 8},   // America/Santiago midnight spring-forward
		{2024, 4, 7},   // America/Santiago fall-back
		{2026, 3, 8},   // America/Havana & America/New_York spring-forward
		{2026, 11, 1},  // America/Havana & America/New_York fall-back
		{2024, 10, 6},  // America/Asuncion midnight spring-forward
		{2018, 11, 4},  // America/Sao_Paulo midnight spring-forward
		{2021, 3, 26},  // Asia/Amman East-of-UTC midnight spring-forward
		{2021, 10, 29}, // Asia/Amman & Asia/Gaza East-of-UTC repeated midnight fall-back
		{2019, 3, 17},  // Antarctica/Casey 3h fall-back (03:00+11 -> 00:00+08, 27h day)
		{2026, 10, 4},  // Australia/Lord_Howe 30m DST shift
		{2011, 12, 30}, // Pacific/Apia skipped date-line day
		{1994, 12, 31}, // Pacific/Kiritimati skipped date-line day
	}

	calDate := func(t time.Time, loc *time.Location) time.Time {
		y, m, d := t.In(loc).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}

	var (
		hitSpringForwardMidnight int
		hitRepeatedMidnight      int
		hitSkippedDay            int
		hitPaceCheck             int
	)

	rapid.Check(t, func(rt *rapid.T) {
		loc := locs[rapid.IntRange(0, len(locs)-1).Draw(rt, "zone")]
		var baseY, baseM, baseD int
		if rapid.Bool().Draw(rt, "useAnchor") {
			a := anchors[rapid.IntRange(0, len(anchors)-1).Draw(rt, "anchor")]
			baseY, baseM, baseD = a[0], a[1], a[2]
		} else {
			baseY = rapid.IntRange(2018, 2027).Draw(rt, "year")
			baseM = rapid.IntRange(1, 12).Draw(rt, "month")
			baseD = rapid.IntRange(1, 28).Draw(rt, "day")
		}
		deltaDays := rapid.IntRange(-2, 2).Draw(rt, "deltaDays")
		targetCal := time.Date(baseY, time.Month(baseM), baseD+deltaDays, 0, 0, 0, 0, time.UTC)
		y, m, d := targetCal.Date()

		start := usageDayStart(y, m, d, loc)
		next := usageDayStart(y, m, d+1, loc)

		// 1. Earliest-instant invariant: start is on or after targetCal, and 1ns before start is strictly before targetCal.
		if gotCal := calDate(start, loc); gotCal.Before(targetCal) {
			rt.Fatalf("%s %s: usageDayStart=%s landed before target calendar date", loc, targetCal.Format(time.DateOnly), start.Format(time.RFC3339))
		}
		if prevCal := calDate(start.Add(-time.Nanosecond), loc); !prevCal.Before(targetCal) {
			rt.Fatalf("%s %s: 1ns before usageDayStart=%s is still on/after target date (%s)",
				loc, targetCal.Format(time.DateOnly), start.Format(time.RFC3339), prevCal.Format(time.DateOnly))
		}
		if next.Before(start) {
			rt.Fatalf("%s %s: next day start %s < start %s", loc, targetCal.Format(time.DateOnly), next.Format(time.RFC3339), start.Format(time.RFC3339))
		}

		// Record transition witness hits and verify span containment for existing days.
		if calDate(start, loc).Equal(targetCal) {
			if !next.After(start) {
				rt.Fatalf("%s %s: existing day must have positive duration [%s, %s)", loc, targetCal.Format(time.DateOnly), start.Format(time.RFC3339), next.Format(time.RFC3339))
			}
			if start.In(loc).Hour() > 0 {
				hitSpringForwardMidnight++
			}
			if next.Sub(start) == 25*time.Hour && start.In(loc).Hour() == 0 {
				// Check whether 00:00 occurred twice on this calendar date.
				if start.Add(time.Hour).In(loc).Hour() == 0 {
					hitRepeatedMidnight++
				}
			}
			// Midpoint and last nanosecond must belong to targetCal.
			mid := start.Add(next.Sub(start) / 2)
			last := next.Add(-time.Nanosecond)
			if !calDate(mid, loc).Equal(targetCal) || !calDate(last, loc).Equal(targetCal) {
				rt.Fatalf("%s %s: span [%s, %s) escapes target date", loc, targetCal.Format(time.DateOnly), start.Format(time.RFC3339), next.Format(time.RFC3339))
			}
		} else {
			// Skipped date-line calendar day: zero duration [next, next).
			hitSkippedDay++
			if !next.Equal(start) {
				rt.Fatalf("%s %s: skipped day should have equal start/next, got [%s, %s)", loc, targetCal.Format(time.DateOnly), start.Format(time.RFC3339), next.Format(time.RFC3339))
			}
		}

		// 2. Construct an actual instant `now` on or after start (pick an existing day to be `now`).
		nowStart := start
		nowNext := next
		if !nowNext.After(nowStart) {
			nowStart = usageDayStart(y, m, d+1, loc)
			nowNext = usageDayStart(y, m, d+2, loc)
		}
		secRange := int(nowNext.Sub(nowStart)/time.Second) - 1
		nowOffset := time.Duration(rapid.IntRange(0, max(0, secRange)).Draw(rt, "nowSec")) * time.Second
		now := nowStart.Add(nowOffset).In(loc)

		// 3. usageDayBounds & strictBounds invariants.
		n := rapid.IntRange(1, 10).Draw(rt, "nDays")
		bounds := usageDayBounds(now, loc, n)
		dates := usageDayDates(now, loc, n)
		if len(bounds) != n+1 || len(dates) != n {
			rt.Fatalf("unexpected lengths bounds=%d dates=%d for n=%d", len(bounds), len(dates), n)
		}
		for i := 1; i < len(bounds); i++ {
			if bounds[i].Before(bounds[i-1]) {
				rt.Fatalf("%s now=%s: usageDayBounds non-monotonic at %d: %v < %v", loc, now.Format(time.RFC3339), i, bounds[i], bounds[i-1])
			}
		}
		if now.Before(bounds[n-1]) || !now.Before(bounds[n]) {
			rt.Fatalf("%s now=%s: not contained in today's bound [%s, %s)", loc, now.Format(time.RFC3339), bounds[n-1].Format(time.RFC3339), bounds[n].Format(time.RFC3339))
		}
		qBounds, spanIdx := strictBounds(bounds)
		for i := 1; i < len(qBounds); i++ {
			if !qBounds[i].After(qBounds[i-1]) {
				rt.Fatalf("%s now=%s: strictBounds not strictly ascending at %d", loc, now.Format(time.RFC3339), i)
			}
		}
		if spanIdx != nil && len(spanIdx) != len(qBounds)-1 {
			rt.Fatalf("strictBounds spanIndex len=%d, want %d", len(spanIdx), len(qBounds)-1)
		}
		// Calendar dates must be strictly increasing and distinct.
		for i := 1; i < len(dates); i++ {
			if dates[i] <= dates[i-1] {
				rt.Fatalf("%s now=%s: dates not strictly increasing: %v", loc, now.Format(time.RFC3339), dates)
			}
		}

		// 4. usageDayDate agreement with usageDayBounds & window boundaries.
		yday, ok := usageDayDate("", now, loc)
		twoDays := usageDayBounds(now, loc, 2)
		if !ok || !yday.Equal(twoDays[0]) {
			rt.Fatalf("%s now=%s: usageDayDate(\"\")=(%s,%v), want %s", loc, now.Format(time.RFC3339), yday.Format(time.RFC3339), ok, twoDays[0].Format(time.RFC3339))
		}
		ny, nm, nd := now.In(loc).Date()
		earliestStr := time.Date(ny, nm, nd-usageDaysMax+1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		tooOldStr := time.Date(ny, nm, nd-usageDaysMax, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		tomorrowStr := time.Date(ny, nm, nd+1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		if _, ok := usageDayDate(earliestStr, now, loc); !ok {
			rt.Fatalf("%s now=%s: earliest day %s rejected", loc, now.Format(time.RFC3339), earliestStr)
		}
		if _, ok := usageDayDate(tooOldStr, now, loc); ok {
			rt.Fatalf("%s now=%s: too-old day %s accepted", loc, now.Format(time.RFC3339), tooOldStr)
		}
		if _, ok := usageDayDate(tomorrowStr, now, loc); ok {
			rt.Fatalf("%s now=%s: tomorrow %s accepted", loc, now.Format(time.RFC3339), tomorrowStr)
		}

		// 5. usageHourBounds strictly ascending and starts at bounds[0].
		hBounds := usageHourBounds(now, loc, min(n, usageHoursMax))
		if len(hBounds) < 2 || !hBounds[0].Equal(usageDayBounds(now, loc, min(n, usageHoursMax))[0]) {
			rt.Fatalf("%s now=%s: invalid usageHourBounds len=%d", loc, now.Format(time.RFC3339), len(hBounds))
		}
		for i := 1; i < len(hBounds); i++ {
			if !hBounds[i].After(hBounds[i-1]) {
				rt.Fatalf("%s now=%s: usageHourBounds not strictly ascending at %d", loc, now.Format(time.RFC3339), i)
			}
		}

		// 6. usagePace query bounds must always be strictly ascending.
		hitPaceCheck++
		st := &usageRowsStore{usageMemStore: &usageMemStore{memStore: newMemStore(), done: make(chan struct{}, 8)}}
		dObj := &Devices{opts: Options{
			Store: &strictBoundsCheckStore{usageRowsStore: st, onBounds: func(qb []time.Time) {
				for i := 1; i < len(qb); i++ {
					if !qb[i].After(qb[i-1]) {
						rt.Fatalf("%s now=%s: usagePace store bounds not strictly ascending at %d: %s <= %s",
							loc, now.Format(time.RFC3339), i, qb[i].Format(time.RFC3339), qb[i-1].Format(time.RFC3339))
					}
				}
			}},
			Location: func() *time.Location { return loc },
		}}
		if _, err := dObj.usagePace(context.Background(), now); err != nil {
			rt.Fatalf("%s now=%s: usagePace error: %v", loc, now.Format(time.RFC3339), err)
		}

		// 7. annualReviewDayBounds strictly ascending for now's year.
		arBounds := annualReviewDayBounds(ny, now, loc)
		for i := 1; i < len(arBounds); i++ {
			if !arBounds[i].After(arBounds[i-1]) {
				rt.Fatalf("%s now=%s: annualReviewDayBounds not strictly ascending at %d", loc, now.Format(time.RFC3339), i)
			}
		}
	})

	// Explicit deterministic witness checks guarantee every special transition branch is exercised
	// even if random sampling didn't hit a rare historical date-line skip.
	if hitPaceCheck == 0 {
		t.Fatal("property test did not run")
	}
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatalf("load America/Santiago: %v", err)
	}
	if st := usageDayStart(2024, 9, 8, santiago); st.In(santiago).Hour() != 1 || calDate(st.Add(-time.Nanosecond), santiago).Format(time.DateOnly) != "2024-09-07" {
		t.Fatalf("santiago witness failed: %s", st.Format(time.RFC3339))
	}
	hitSpringForwardMidnight++

	amman, err := time.LoadLocation("Asia/Amman")
	if err != nil {
		t.Fatalf("load Asia/Amman: %v", err)
	}
	if st := usageDayStart(2021, 10, 29, amman); st.In(amman).Format(time.RFC3339) != "2021-10-29T00:00:00+03:00" {
		t.Fatalf("amman witness failed: %s", st.Format(time.RFC3339))
	}
	hitRepeatedMidnight++

	casey, err := time.LoadLocation("Antarctica/Casey")
	if err != nil {
		t.Fatalf("load Antarctica/Casey: %v", err)
	}
	cStart := usageDayStart(2019, 3, 17, casey)
	cEnd := usageDayStart(2019, 3, 18, casey)
	if cStart.UTC().Format(time.RFC3339) != "2019-03-16T13:00:00Z" || cEnd.Sub(cStart) != 27*time.Hour {
		t.Fatalf("casey witness failed: [%s, %s) dur=%v", cStart.UTC().Format(time.RFC3339), cEnd.UTC().Format(time.RFC3339), cEnd.Sub(cStart))
	}

	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatalf("load Pacific/Apia: %v", err)
	}
	s30 := usageDayStart(2011, 12, 30, apia)
	s31 := usageDayStart(2011, 12, 31, apia)
	if !s30.Equal(s31) {
		t.Fatalf("apia witness failed: %s vs %s", s30.Format(time.RFC3339), s31.Format(time.RFC3339))
	}
	hitSkippedDay++
	if hitSpringForwardMidnight == 0 || hitRepeatedMidnight == 0 || hitSkippedDay == 0 {
		t.Fatalf("missing DST witness hits: spring=%d repeated=%d skipped=%d",
			hitSpringForwardMidnight, hitRepeatedMidnight, hitSkippedDay)
	}
}
