package supervisequeue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func deadlineObservation() Observation {
	return Observation{Task: "sample", Supervisor: "lead", Cause: StuckOverdue, Key: "overdue@first",
		Now: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
}

func restartIncidents(t *testing.T, m Incidents) Incidents {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var restored Incidents
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	return restored
}

func TestDeadlineFollowupSurvivesRestartsAndPastEdits(t *testing.T) {
	o := deadlineObservation()
	start := o.Now
	var m Incidents
	var escalation, last string
	for _, step := range []struct {
		elapsed time.Duration
		want    Action
	}{
		{0, Wake},
		{29 * time.Minute, Quiet},
		{30 * time.Minute, Escalate},
		{31 * time.Minute, Quiet},
		{2*time.Hour - time.Second, Quiet},
		{2 * time.Hour, Wake},
		{2 * time.Hour, Quiet},
		{3 * time.Hour, Quiet},
		{8*time.Hour - time.Second, Quiet},
		{8 * time.Hour, Wake},
		{26 * time.Hour, Wake},
		{26*time.Hour + time.Minute, Quiet},
	} {
		o.Now = start.Add(step.elapsed)
		o.Minutes = int(step.elapsed.Minutes())
		o.Detail = StuckTaskDetail(o.Cause, o.Minutes, "", "")
		got, changed := m.Sweep([]Observation{o}, nil, "main", 30*time.Minute, 1)
		if step.want == Quiet {
			if len(got) != 0 || changed {
				t.Fatalf("unexpected change at %s: %+v", step.elapsed, got)
			}
			continue
		}
		if !changed || len(got) != 1 || got[0].Action != step.want || got[0].Detail != o.Detail {
			t.Fatalf("at %s: %+v", step.elapsed, got)
		}
		n := got[0]
		if n.Action == Wake {
			if !OverdueSignal(n.Key) || last == n.Key || !n.ReceivedAt.IsZero() {
				t.Fatalf("reused receipt: %+v", n)
			}
			last = n.Key
			m[o.Task].ReceivedAt = o.Now.Add(time.Minute)
		} else {
			escalation = "escalated@" + last
			if !OverdueSignal(escalation) || !n.ReceivedAt.Equal(start.Add(time.Minute)) || !strings.Contains(n.Detail, "30 minutes") {
				t.Fatalf("missing context: %+v", n)
			}
		}
		m = restartIncidents(t, m)
		if escalation != "" && !m[o.Task].MatchesEscalation(escalation) {
			t.Fatal("a repeat invalidated the deferred escalation")
		}
		o.Key = "overdue@earlier"
	}
}

func TestDeadlineResetAndSuppression(t *testing.T) {
	o := deadlineObservation()
	var m Incidents
	sweep := func(want Action) {
		t.Helper()
		got, _ := m.Sweep([]Observation{o}, nil, "main", time.Hour, 1)
		if want == Quiet && len(got) != 0 || want != Quiet && (len(got) != 1 || got[0].Action != want) {
			t.Fatalf("want %v, got %+v", want, got)
		}
	}
	sweep(Wake)
	old := m[o.Task].Key
	o.Now = o.Now.Add(time.Hour)
	o.Progress = o.Now
	sweep(Quiet)
	if got, changed := m.Sweep(nil, map[string]bool{o.Task: true}, "main", time.Hour, 1); changed || len(got) != 0 || m[o.Task] == nil {
		t.Fatal("temporary hold lost the cycle")
	}
	o.Now = o.Now.Add(time.Hour)
	sweep(Wake)
	o.Now = o.Now.Add(time.Hour)
	sweep(Escalate)
	if !m.ForgetDeadline(o.Task) || m.ForgetDeadline(o.Task) {
		t.Fatal("future edit did not end exactly one cycle")
	}
	m = restartIncidents(t, m)
	o.Now = o.Now.Add(time.Minute)
	sweep(Wake)
	if i := m[o.Task]; i.Repeated || i.Key == old || !i.EscalatedAt.IsZero() || i.MatchesEscalation("escalated@"+old) {
		t.Fatalf("old cycle survived: %+v", i)
	}
	if got, changed := m.Sweep(nil, nil, "main", time.Hour, 1); !changed || len(got) != 0 || len(m) != 0 {
		t.Fatal("closed task retained")
	}
}

func TestDeadlineRequiresDistinctRecipientAndBudget(t *testing.T) {
	for _, main := range []string{"", "lead", "main"} {
		o := deadlineObservation()
		peer := o
		peer.Task = "peer"
		var m Incidents
		for pass := 0; pass < 2; pass++ {
			got, _ := m.Sweep([]Observation{o, peer}, nil, main, time.Hour, 1)
			if len(got) != 1 || got[0].Action != Wake {
				t.Fatalf("wake budget: %+v", got)
			}
		}
		o.Now = o.Now.Add(time.Hour)
		peer.Now = o.Now
		got, _ := m.Sweep([]Observation{o, peer}, nil, main, time.Hour, 1)
		if main == "main" {
			if len(got) != 1 || got[0].Action != Escalate || !m[peer.Task].EscalatedAt.IsZero() {
				t.Fatalf("escalation budget: %+v", got)
			}
		} else if len(got) != 0 {
			t.Fatalf("escalated without a distinct recipient: %+v", got)
		}
	}
}

func TestLegacyDeadlineAndOtherStretches(t *testing.T) {
	o := deadlineObservation()
	var m Incidents
	if err := json.Unmarshal([]byte(`{"sample":{"key":"overdue@legacy","cause":"overdue","supervisor":"lead","woke_at":"2026-01-01T10:00:00Z","escalated_at":"2026-01-01T10:30:00Z"}}`), &m); err != nil {
		t.Fatal(err)
	}
	o.Now = o.Now.Add(2 * time.Hour)
	got, _ := m.Sweep([]Observation{o}, nil, "main", time.Hour, 1)
	if len(got) != 1 || got[0].Action != Wake || !got[0].MatchesEscalation("escalated@overdue@legacy") {
		t.Fatalf("lost legacy evidence: %+v", got)
	}
	o.Key, o.Cause = "stopped@sample", StuckStopped
	m.Sweep([]Observation{o}, nil, "main", time.Hour, 1)
	if m.ForgetDeadline(o.Task) || OverdueSignal(o.Key) {
		t.Fatal("deadline reset touched another cause")
	}
	o.Now = o.Now.Add(10 * time.Hour)
	got, _ = m.Sweep([]Observation{o}, nil, "main", time.Hour, 1)
	if len(got) != 1 || got[0].Action != Escalate {
		t.Fatalf("other causes must not repeat: %+v", got)
	}
}

func TestDeadlineRetryFloorSurvivesHoldLoss(t *testing.T) {
	now := deadlineObservation().Now
	for _, busy := range []string{"", "main"} {
		var hold Hold
		var floor time.Time
		for _, gap := range []time.Duration{HoldMin, 2 * HoldMin, 4 * HoldMin, HoldMax, HoldMax} {
			hold, floor = hold.DeferDeadline(now, floor, busy)
			if !floor.Equal(now.Add(gap)) || !(Hold{}).Due(floor).Equal(floor) {
				t.Fatalf("lost retry floor for %q at %v", busy, now)
			}
			now = floor
		}
	}
}
