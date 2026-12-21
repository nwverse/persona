package schedule

import (
	"testing"
	"time"
)

func TestGuardrailSkipIsConditionSkippedNotFailure(t *testing.T) {
	run := guardrailSkippedRun(ScheduleRun{Status: RunOK, Manual: false}, "weekly quota guardrail")
	if run.Status != RunSkipped || !run.ConditionSkipped {
		t.Fatalf("run = %+v, want a condition skip", run)
	}
	if run.Error != "weekly quota guardrail" {
		t.Fatalf("error = %q", run.Error)
	}
}

func TestRearmGuardrailOneOffForBoundedHold(t *testing.T) {
	until := time.Date(2026, 12, 21, 1, 10, 0, 0, time.UTC)
	oneOff := Task{ID: "follow-up", Repeat: RepeatOnce, Enabled: false, At: time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)}
	if !rearmGuardrailOneOff(&oneOff, until) {
		t.Fatal("one-off was not re-armed")
	}
	if !oneOff.Enabled || !oneOff.At.Equal(until) {
		t.Fatalf("one-off = %+v, want enabled at %s", oneOff, until)
	}

	periodic := Task{ID: "routine", Repeat: RepeatDaily, Enabled: true}
	if rearmGuardrailOneOff(&periodic, until) {
		t.Fatal("a periodic task must keep its normal cursor, not be re-armed as a one-off")
	}
}
