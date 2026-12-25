package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCountedUnconfirmedAndInProgressBoundaries(t *testing.T) {
	cases := []struct {
		name string
		run  ScheduleRun
		want bool
	}{
		{
			name: "delivered unconfirmed ok breaks streak",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed},
			want: true,
		},
		{
			name: "manual delivered unconfirmed ok breaks streak",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed, Manual: true},
			want: true,
		},
		{
			name: "retried delivered unconfirmed ok breaks streak",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed, Retried: true},
			want: true,
		},
		{
			name: "delivery unknown unconfirmed ok does not break streak",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed, DeliveryUnknown: true},
			want: false,
		},
		{
			name: "unconfirmed failed without delivery unknown is not counted",
			run:  ScheduleRun{Status: RunFailed, Phase: assistantwire.ScheduleUnconfirmed},
			want: false,
		},
		{
			name: "unconfirmed failed with delivery unknown is not counted",
			run:  ScheduleRun{Status: RunFailed, Phase: assistantwire.ScheduleUnconfirmed, DeliveryUnknown: true},
			want: false,
		},
		{
			name: "accepted in-progress ok is not counted",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleAccepted},
			want: false,
		},
		{
			name: "running in-progress ok is not counted",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleRunning},
			want: false,
		},
		{
			name: "future unresolved ok is not counted",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleRunPhase("future")},
			want: false,
		},
		{
			name: "confirmed succeeded ok is counted",
			run:  ScheduleRun{Status: RunOK, Phase: assistantwire.ScheduleSucceeded},
			want: true,
		},
		{
			name: "legacy empty phase ok is counted",
			run:  ScheduleRun{Status: RunOK},
			want: true,
		},
		{
			name: "confirmed failed is counted",
			run:  ScheduleRun{Status: RunFailed, Phase: assistantwire.ScheduleFailed},
			want: true,
		},
		{
			name: "ordinary skipped is counted",
			run:  ScheduleRun{Status: RunSkipped, Phase: assistantwire.ScheduleSkipped},
			want: true,
		},
		{
			name: "confirmed failed with delivery unknown is not counted",
			run:  ScheduleRun{Status: RunFailed, Phase: assistantwire.ScheduleFailed, DeliveryUnknown: true},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Counted(tc.run); got != tc.want {
				t.Fatalf("Counted(%+v) = %v, want %v", tc.run, got, tc.want)
			}
		})
	}
}

func TestRunStreakBrokenByDeliveredUnconfirmedOK(t *testing.T) {
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	task := Task{ID: "job-1", Title: "Daily digest", Repeat: RepeatDaily, Enabled: true}
	fail := func(id string, dayOffset int) ScheduleRun {
		return ScheduleRun{
			ID:     id,
			RefID:  task.ID,
			At:     base.AddDate(0, 0, dayOffset),
			Status: RunFailed,
			Phase:  assistantwire.ScheduleFailed,
			Error:  "upstream timeout",
		}
	}

	runs := []ScheduleRun{
		fail("r1", 0),
		fail("r2", 1),
		{
			ID:     "r3",
			RefID:  task.ID,
			At:     base.AddDate(0, 0, 2),
			Status: RunOK,
			Phase:  assistantwire.ScheduleUnconfirmed,
		},
		{
			ID:     "r4",
			RefID:  task.ID,
			At:     base.AddDate(0, 0, 3),
			Status: RunOK,
			Phase:  assistantwire.ScheduleUnconfirmed,
		},
		fail("r5", 4),
	}

	n, newer, told, in := RunStreak(runs, task.ID, "r5")
	if n != 1 || newer != 0 || told || !in {
		t.Fatalf("RunStreak = (n=%d, newer=%d, told=%v, in=%v), want (1, 0, false, true)", n, newer, told, in)
	}

	sc := &Schedule{Tasks: []Task{task}, Runs: runs}
	if _, gotN, tell := StreakToldLocked(sc, len(sc.Runs)-1, false); tell || gotN != 0 {
		t.Fatalf("StreakToldLocked = (n=%d, tell=%v), want (0, false)", gotN, tell)
	}
}

func TestRunStreakAccumulatesConsecutiveRealFailures(t *testing.T) {
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	task := Task{ID: "job-2", Title: "Health check", Repeat: RepeatDaily, Enabled: true}
	sc := &Schedule{
		Tasks: []Task{task},
		Runs: []ScheduleRun{
			{ID: "f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 1"},
			{ID: "f2", RefID: task.ID, At: base.Add(24 * time.Hour), Status: RunSkipped, Phase: assistantwire.ScheduleSkipped, Error: "busy"},
			{ID: "f3", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 3"},
		},
	}

	n, newer, told, in := RunStreak(sc.Runs, task.ID, "f3")
	if n != 3 || newer != 0 || told || !in {
		t.Fatalf("RunStreak = (n=%d, newer=%d, told=%v, in=%v), want (3, 0, false, true)", n, newer, told, in)
	}
	gotTask, gotN, tell := StreakToldLocked(sc, 2, false)
	if !tell || gotN != 3 || gotTask.ID != task.ID || !sc.Runs[2].StreakTold {
		t.Fatalf("StreakToldLocked = (task=%q, n=%d, tell=%v, marked=%v), want (job-2, 3, true, true)", gotTask.ID, gotN, tell, sc.Runs[2].StreakTold)
	}

	sc.Runs = append(sc.Runs, ScheduleRun{
		ID: "f4", RefID: task.ID, At: base.Add(72 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 4",
	})
	if _, _, tellAgain := StreakToldLocked(sc, 3, false); tellAgain {
		t.Fatal("fourth consecutive failure triggered a duplicate streak notice")
	}
}

func TestRunStreakNotBrokenByInFlightOrUnknownRuns(t *testing.T) {
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	task := Task{ID: "job-3", Title: "Sync check", Repeat: RepeatDaily, Enabled: true}

	middleCases := []struct {
		name string
		run  ScheduleRun
	}{
		{
			name: "accepted in-flight ok",
			run:  ScheduleRun{ID: "mid", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunOK, Phase: assistantwire.ScheduleAccepted},
		},
		{
			name: "running in-flight ok",
			run:  ScheduleRun{ID: "mid", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunOK, Phase: assistantwire.ScheduleRunning},
		},
		{
			name: "future unresolved ok",
			run:  ScheduleRun{ID: "mid", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunOK, Phase: assistantwire.ScheduleRunPhase("future")},
		},
		{
			name: "unconfirmed ok with delivery unknown",
			run:  ScheduleRun{ID: "mid", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed, DeliveryUnknown: true},
		},
		{
			name: "unconfirmed failed without delivery unknown",
			run:  ScheduleRun{ID: "mid", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleUnconfirmed, Error: "watch expired"},
		},
		{
			name: "unconfirmed failed with delivery unknown",
			run:  ScheduleRun{ID: "mid", RefID: task.ID, At: base.Add(48 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleUnconfirmed, DeliveryUnknown: true, Error: "transport drop"},
		},
	}

	for _, tc := range middleCases {
		t.Run(tc.name, func(t *testing.T) {
			sc := &Schedule{
				Tasks: []Task{task},
				Runs: []ScheduleRun{
					{ID: "f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 1"},
					{ID: "f2", RefID: task.ID, At: base.Add(24 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 2"},
					tc.run,
					{ID: "f3", RefID: task.ID, At: base.Add(72 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 3"},
				},
			}
			n, newer, told, in := RunStreak(sc.Runs, task.ID, "f3")
			if n != 3 || newer != 0 || told || !in {
				t.Fatalf("RunStreak = (n=%d, newer=%d, told=%v, in=%v), want (3, 0, false, true)", n, newer, told, in)
			}
			_, gotN, tell := StreakToldLocked(sc, len(sc.Runs)-1, false)
			if !tell || gotN != 3 {
				t.Fatalf("StreakToldLocked = (n=%d, tell=%v), want (3, true)", gotN, tell)
			}
		})
	}
}

func TestUnconfirmedOKSettlingToFailedReconnectsStreak(t *testing.T) {
	ctx := t.Context()
	c, _, _ := newTransientHarness(t, "job-4", ctx)
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	c.sched.Tasks = []Task{{ID: "job-4", Title: "Reconciled check", Repeat: RepeatDaily, Enabled: true}}
	unconfirmedOK := ScheduleRun{
		ID:        "r3",
		RefID:     "job-4",
		At:        base.Add(48 * time.Hour),
		Of:        base.Add(48 * time.Hour),
		MachineID: "node-1",
		SessionID: "sess-1",
		Status:    RunOK,
		Phase:     assistantwire.ScheduleUnconfirmed,
	}
	c.sched.Runs = []ScheduleRun{
		{ID: "r1", RefID: "job-4", At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 1"},
		{ID: "r2", RefID: "job-4", At: base.Add(24 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 2"},
		unconfirmedOK,
		{ID: "r4", RefID: "job-4", At: base.Add(72 * time.Hour), Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 4"},
	}

	// Before r3 settles to failed, it breaks the streak so r4 has n=1.
	if n, _, _, _ := RunStreak(c.sched.Runs, "job-4", "r4"); n != 1 {
		t.Fatalf("before settlement RunStreak n=%d, want 1", n)
	}

	// Late settlement turns r3 from unconfirmed ok into confirmed failed with suppressed push.
	settled := unconfirmedOK
	settled.Phase = assistantwire.ScheduleFailed
	if _, err := c.UpdateRunResult(settled, RunFailed, "late error", true); err != nil {
		t.Fatalf("UpdateRunResult: %v", err)
	}
	if !c.sched.Runs[2].StreakDeferred {
		t.Fatalf("settling unconfirmed ok to failed lost the reconnected streak alert: %+v", c.sched.Runs[2])
	}
}

func TestUnresolvedSemanticsUnchangedForOtherCallers(t *testing.T) {
	for _, tc := range []struct {
		phase assistantwire.ScheduleRunPhase
		want  bool
	}{
		{"", false},
		{assistantwire.ScheduleSucceeded, false},
		{assistantwire.ScheduleFailed, false},
		{assistantwire.ScheduleSkipped, false},
		{assistantwire.ScheduleAccepted, true},
		{assistantwire.ScheduleRunning, true},
		{assistantwire.ScheduleUnconfirmed, true},
		{assistantwire.ScheduleRunPhase("future"), true},
	} {
		if got := tc.phase.Unresolved(); got != tc.want {
			t.Fatalf("ScheduleRunPhase(%q).Unresolved() = %v, want %v", tc.phase, got, tc.want)
		}
	}

	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	runs := []ScheduleRun{
		{ID: "f1", RefID: "job-5", At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed, Error: "err 1"},
		{ID: "u1", RefID: "job-5", At: base.Add(time.Hour), Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed},
	}

	// Legacy history still hides unconfirmed rows while exposing them in run_states.
	reply := historyResponse(append([]ScheduleRun(nil), runs...))
	legacy := reply["runs"].([]ScheduleRun)
	full := reply["run_states"].([]ScheduleRun)
	if len(legacy) != 1 || legacy[0].ID != "f1" || len(full) != 2 {
		t.Fatalf("historyResponse compatibility regressed: legacy=%+v full=%+v", legacy, full)
	}

	// missedRuns still requires a confirmed ok run (!Unresolved) to mark an earlier failure recovered.
	missed := missedRuns(runs, base.Add(-time.Hour))
	if len(missed) != 1 || missed[0].ID != "f1" {
		t.Fatalf("missedRuns = %+v, want [f1]", missed)
	}
}
