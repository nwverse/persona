package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestReadTimeoutRestHonorsSourceCeiling(t *testing.T) {
	for _, seconds := range []int64{0, 120, 1} {
		ht := newHistoryTest(t, &fakeHistory{})
		pc := newHistoryPacer(PaceFor(history.KBHistorySource{Profile: "steady", VerySlowRestSeconds: seconds}), ht.d.rng, time.UTC, ht.d.now(), time.Time{})
		pc.observe("history", "deferred", 31*time.Second, ht.d.now())
		if v := pc.observe("history", "deferred", 31*time.Second, ht.d.now().Add(time.Minute)); v.stop.Code != "very_slow_twice" {
			t.Fatal("second slow call did not enter timeout path")
		}
		v := pc.restInsteadOfStop("history", 31*time.Second, ht.d.now())
		want := historyVerySlowRest
		if seconds > 0 {
			want = time.Duration(seconds) * time.Second
		}
		if v.rest != want || v.stop.Code != "" || pc.watchUntil != ht.d.now().Add(want+pc.pace.VerySlowWatch) {
			t.Fatalf("seconds=%d verdict=%+v", seconds, v)
		}
	}
	src := twoChatSource("a", "b")
	timeouts := 0
	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Chat == "a" && timeouts < 2 {
			timeouts++
			src.clock.Advance(31 * time.Second)
			return history.HistoryPage{Deferred: true, Retry: true, DeferredReason: "read_timeout"}, nil, true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = "steady"
	ht.cfg.Sources[0].VerySlowRestSeconds = 120
	ht.plan(true, nil)
	ht.run()
	st := readStatus(ht.data)[testSource]
	if _, stopped := ht.e.ReadStop(); stopped || st.State != "done" || timeouts != 2 || st.LastSlow == nil || st.LastSlow.Code != "very_slow_timeout" || st.LastSlow.Args["minutes"] != "2" {
		t.Fatalf("coded timeout bypassed ceiling: %+v", st.LastSlow)
	}
}

func TestCorruptQuietIntervalDoesNotFreezeRestoredPacer(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()
	raw := `{"pace":{"mult":1,"quiet_day":"` + now.Format(time.DateOnly) + `","quiet":[["","` + now.Add(time.Hour).Format(time.RFC3339Nano) + `"]]}}`
	var st sourceStatus
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	pc := newHistoryPacer(historyProfile("careful"), ht.d.rng, time.UTC, now, time.Time{})
	pc.restore(*st.Pace, now)
	if len(pc.quiet) != 0 || !pc.quietUntil(now).IsZero() {
		t.Fatal("corrupt quiet interval created a silent wait")
	}
}
