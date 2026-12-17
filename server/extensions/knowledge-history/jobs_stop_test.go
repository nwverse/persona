package kbhistory

import (
	"testing"
	"time"
)

func TestJobSnapshotDistinguishesEngineSelfStopFromIntentionalStop(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	stoppedAt := now.Add(-30 * time.Minute)
	st := sourceStatus{State: "stopped"}

	driver := stopRecord{At: stoppedAt, By: "driver", historyReason: historyReason{Code: "engine_halt"}}
	j := jobSnapshot("", st, true, time.Time{}, now, driver)
	if j.Expected || string(j.State) != "paused" || j.ReasonCode != "driver_self_stop:engine_halt" {
		t.Fatalf("driver self-stop: %+v", j)
	}
	if j.Since == nil || !j.Since.Equal(stoppedAt) {
		t.Fatalf("stop time: %+v", j.Since)
	}

	for _, by := range []string{"tool", ""} {
		expected := stopRecord{At: stoppedAt, By: by}
		j := jobSnapshot("", st, true, time.Time{}, now, expected)
		if !j.Expected || j.ReasonCode != "intentional_stop" {
			t.Fatalf("intentional stop by %q: %+v", by, j)
		}
	}
}
