package codexgoal

import "testing"

func TestAttributePauseSource(t *testing.T) {
	cases := []struct {
		name                  string
		digest, guard, manual string
		want                  int
	}{
		{"empty digest unknown", "", "g", "", SourceUnknown},
		{"guard digest", "d1", "d1", "", SourceGuard},
		{"manual digest wins over stale guard", "d2", "d1", "d2", SourceManual},
		{"manual match", "m", "g", "m", SourceManual},
		{"unattributed unknown", "x", "g", "m", SourceUnknown},
		{"guard empty but manual empty unknown", "x", "", "", SourceUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Attribute(tc.digest, tc.guard, tc.manual); got != tc.want {
				t.Fatalf("Attribute = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestForceActiveForWakeDecision(t *testing.T) {
	cases := []struct {
		name        string
		status      string
		source      int
		wantRestore bool
		wantManual  bool
	}{
		{"active untouched", "active", SourceUnknown, false, false},
		{"guard paused restored", "paused", SourceGuard, true, false},
		{"unknown paused restored after marker loss", "paused", SourceUnknown, true, false},
		{"manual paused not restored", "paused", SourceManual, false, true},
		{"blocked left alone", "blocked", SourceUnknown, false, false},
		{"usage limited left alone", "usage_limited", SourceGuard, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restore, manual := ForceActiveForWake(tc.status, tc.source)
			if restore != tc.wantRestore || manual != tc.wantManual {
				t.Fatalf("ForceActiveForWake = (%v,%v), want (%v,%v)", restore, manual, tc.wantRestore, tc.wantManual)
			}
		})
	}
}

func TestLastPauseTransitionAnchorsActionNotUsageRefresh(t *testing.T) {
	events := []GoalEvent{
		newGoalEvent("active", "a1"),
		newGoalEvent("paused", "pause-1"),
		newGoalEvent("paused", "usage-2"),
		newGoalEvent("paused", "usage-3"),
	}
	if got := LastPauseTransition(events); got != "pause-1" {
		t.Fatalf("pause transition = %q, want the first paused event digest", got)
	}
	if got := CurrentStatus(events); got != "paused" {
		t.Fatalf("current status = %q", got)
	}
	if got := LastPauseTransition(nil); got != "" {
		t.Fatalf("no events should yield empty digest, got %q", got)
	}
}

func newGoalEvent(status, digest string) GoalEvent {
	return GoalEvent{status: status, digest: digest}
}

func TestClassifyForWake(t *testing.T) {
	cases := []struct {
		name                  string
		digest, guard, manual string
		wantManual            bool
		wantRecord            string
	}{
		{"no digest restores", "", "g", "", false, ""},
		{"explicit manual digest exempt", "m", "g", "m", true, ""},
		{"guard digest restores", "g", "g", "", false, ""},
		{"marker lost (no guard) restores", "x", "", "", false, ""},
		{"guard ledger but new pause transition is external manual", "d2", "d1", "", true, "d2"},
		{"manual digest wins over stale guard", "m", "g", "m", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manual, record := ClassifyForWake(tc.digest, tc.guard, tc.manual)
			if manual != tc.wantManual || record != tc.wantRecord {
				t.Fatalf("ClassifyForWake=(%v,%q), want (%v,%q)", manual, record, tc.wantManual, tc.wantRecord)
			}
		})
	}
}
