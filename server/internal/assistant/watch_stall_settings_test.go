package assistant

import (
	"testing"
	"time"
)

func TestWatchStallBoundsResolution(t *testing.T) {
	for _, tc := range []struct {
		name           string
		settings       Settings
		w              parkWatch
		wantMaxWait    time.Duration
		wantStallAfter time.Duration
	}{
		{name: "defaults", settings: Settings{}, w: parkWatch{}, wantMaxWait: 4 * time.Hour, wantStallAfter: 90 * time.Minute},
		{name: "explicit per-watch", settings: Settings{}, w: parkWatch{MaxWaitS: 1800, StallAfterS: 600},
			wantMaxWait: 30 * time.Minute, wantStallAfter: 10 * time.Minute},
		{name: "per-watch off wins", settings: Settings{}, w: parkWatch{MaxWaitS: -1, StallAfterS: -1}, wantMaxWait: 0, wantStallAfter: 0},
		{name: "setting zero disables default detector",
			settings: Settings{WatchMaxWaitMinutes: intPtr(0), WatchStallAfterMinutes: intPtr(0)},
			w:        parkWatch{}, wantMaxWait: 0, wantStallAfter: 0},
		{name: "setting custom minutes",
			settings: Settings{WatchMaxWaitMinutes: intPtr(120), WatchStallAfterMinutes: intPtr(30)},
			w:        parkWatch{}, wantMaxWait: 2 * time.Hour, wantStallAfter: 30 * time.Minute},
		{name: "invalid setting falls back to default",
			settings: Settings{WatchMaxWaitMinutes: intPtr(99999), WatchStallAfterMinutes: intPtr(-3)},
			w:        parkWatch{}, wantMaxWait: 4 * time.Hour, wantStallAfter: 90 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotMax, gotStall := watchStallBounds(tc.settings, tc.w)
			if gotMax != tc.wantMaxWait || gotStall != tc.wantStallAfter {
				t.Fatalf("bounds = (%s, %s), want (%s, %s)", gotMax, gotStall, tc.wantMaxWait, tc.wantStallAfter)
			}
		})
	}
}

func TestWatchStallGuardSwitch(t *testing.T) {
	if !watchStallGuardOn(Settings{}) {
		t.Fatal("nil switch must default to on")
	}
	off := false
	if watchStallGuardOn(Settings{WatchStallGuard: &off}) {
		t.Fatal("explicit false must turn the guard off")
	}
	on := true
	if !watchStallGuardOn(Settings{WatchStallGuard: &on}) {
		t.Fatal("explicit true must stay on")
	}
}
