package modeladapt

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

func TestUnavailableAfterRunningOpensAndLatchesAnIncident(t *testing.T) {
	now := time.Date(2030, 1, 2, 5, 2, 0, 0, time.UTC)
	lastProgress := now.Add(-47 * time.Minute)
	j := w.Job{UpdatedAt: now, ObservedState: w.StateRunning, AlertState: "healthy",
		CursorChangedAt: &lastProgress, LastProgressAt: &lastProgress,
		StepTimeoutSec: 900, MaxRestSec: 86400, PollIntervalSec: 60}
	s := w.JobSnapshot{State: w.StateUnavailable, ReasonCode: "extension_unavailable"}
	got := Observe(j, s)
	if got.AlertState != "stalled" || got.ReasonCode != "extension_unavailable" {
		t.Fatalf("alert=%q reason=%q", got.AlertState, got.ReasonCode)
	}
	if got.IncidentOpenedAt == nil || !got.IncidentOpenedAt.Equal(lastProgress) {
		t.Fatalf("incident start=%v want %v", got.IncidentOpenedAt, lastProgress)
	}

	got.UpdatedAt = now.Add(time.Minute)
	again := Observe(got, s)
	if again.AlertState != "stalled" || again.IncidentOpenedAt == nil || !again.IncidentOpenedAt.Equal(lastProgress) {
		t.Fatalf("unavailable incident did not latch: %+v", again)
	}
}

func TestExpectedStopStaysHealthy(t *testing.T) {
	now := time.Date(2030, 1, 2, 5, 2, 0, 0, time.UTC)
	changed := now.Add(-time.Minute)
	j := w.Job{UpdatedAt: now, ObservedState: w.StateRunning, AlertState: "healthy",
		CursorChangedAt: &changed, StepTimeoutSec: 900, MaxRestSec: 86400, PollIntervalSec: 60}
	got := Observe(j, w.JobSnapshot{State: w.StatePaused, Expected: true, ReasonCode: "intentional_stop"})
	if got.AlertState != "healthy" || got.ReasonCode != "intentional_stop" || got.IncidentOpenedAt != nil {
		t.Fatalf("expected stop raised an incident: %+v", got)
	}
}
