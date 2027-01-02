package main

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestSourceVerySlowRestLimit(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	for _, tc := range []struct {
		name, profile string
		seconds       int64
		want          time.Duration
	}{
		{"steady default", "steady", 0, 15 * time.Minute},
		{"source cursor budget", "steady", 120, 2 * time.Minute},
		{"local default", "local", 0, 30 * time.Second},
		{"local shorter budget", "local", 5, 5 * time.Second},
		{"minimum positive", "steady", 1, time.Second},
		{"negative fallback", "steady", -1, 15 * time.Minute},
		{"bounded conversion", "careful", math.MaxInt64, 30 * time.Minute},
		{"cannot lengthen local rest", "local", math.MaxInt64, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := history.KBHistorySource{Profile: tc.profile, VerySlowRestSeconds: tc.seconds}
			pc := newHistoryPacer(PaceFor(src), ht.d.rng, time.UTC, ht.d.now(), time.Time{})
			v := pc.observe("history", "ok", 16*time.Second, ht.d.now())
			if !v.verySlow || v.rest != tc.want {
				t.Fatalf("observation=%+v want rest=%v", v, tc.want)
			}
			if tc.profile == "local" && localPaceFor(src).VerySlowRest != tc.want {
				t.Fatal("explicit local profile ignored ceiling")
			}
		})
	}
	src := history.KBHistorySource{Profile: "steady", VerySlowRestSeconds: 5}
	if localPaceFor(src).VerySlowRest != 5*time.Second {
		t.Fatal("implicit local track ignored ceiling")
	}
	if PaceFor(history.KBHistorySource{}).VerySlowRest != historyVerySlowRest {
		t.Fatal("remote default changed")
	}
}

func TestVerySlowRestConfigurationBounds(t *testing.T) {
	var cfg history.KBHistory
	for _, raw := range []string{`{"sources":{"example":{"very_slow_rest_seconds":-1}}}`, `{"sources":{"example":{"very_slow_rest_seconds":1.5}}}`} {
		if err := json.Unmarshal([]byte(raw), &cfg); err == nil {
			t.Fatal("accepted invalid rest setting")
		}
	}
	if err := json.Unmarshal([]byte(`{"sources":{"example":{"very_slow_rest_seconds":9223372036854775807}}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].VerySlowRestSeconds != 1800 {
		t.Fatal("rest setting was not clamped")
	}
}

func TestVerySlowRestReloadAtGate(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	ht.plan(true, nil)
	d := ht.d
	d.source = testSource
	src := &ht.cfg.Sources[0]
	src.Profile = "steady"
	d.remotePacer = newHistoryPacer(PaceFor(*src), d.rng, time.UTC, d.now(), time.Time{})
	d.localPacer = newHistoryPacer(localPaceFor(*src), d.rng, time.UTC, d.now(), time.Time{})
	for _, seconds := range []int64{5, 0} {
		src.VerySlowRestSeconds = seconds
		if err := d.gate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if d.remotePacer.pace.VerySlowRest != PaceFor(*src).VerySlowRest || d.localPacer.pace.VerySlowRest != localPaceFor(*src).VerySlowRest {
			t.Fatal("live rest ceiling ignored")
		}
	}
}
