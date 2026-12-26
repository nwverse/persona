package assistantwire

import (
	"testing"
	"time"
)

func TestDecisionFreshness(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		state   OverviewLifecycleState
		expires time.Time
		since   time.Time
		waiting bool
		group   TodoFreshnessGroup
		reason  string
	}{
		{"active young", OverviewLifecycleActive, now.Add(time.Hour), now.Add(-47 * time.Hour), true, TodoFreshnessCurrent, ""},
		{"needs recheck 48h boundary", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-DecisionNeedsRecheckAfter), true, TodoFreshnessRecheck, "needs_recheck_age"},
		{"needs recheck just under", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-DecisionNeedsRecheckAfter + time.Second), true, TodoFreshnessCurrent, ""},
		{"needs recheck not waiting", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-72 * time.Hour), false, TodoFreshnessCurrent, ""},
		{"expired state", OverviewLifecycleExpired, time.Time{}, now.Add(-time.Hour), true, TodoFreshnessRecheck, "lifecycle_state"},
		{"recipient invalid", OverviewLifecycleRecipientInvalid, time.Time{}, time.Time{}, false, TodoFreshnessRecheck, "lifecycle_state"},
		{"expires at passed", OverviewLifecycleActive, now.Add(-time.Minute), now.Add(-time.Hour), true, TodoFreshnessRecheck, "source_expired"},
		{"aged seven days boundary", OverviewLifecycleActive, time.Time{}, now.Add(-OverviewRecheckAfter), true, TodoFreshnessRecheck, "aged"},
		{"just under seven days", OverviewLifecycleActive, time.Time{}, now.Add(-OverviewRecheckAfter + time.Second), true, TodoFreshnessCurrent, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			group, reason := DecisionFreshness(tc.state, tc.expires, tc.since, tc.waiting, now)
			if group != tc.group || reason != tc.reason {
				t.Fatalf("DecisionFreshness = (%q, %q), want (%q, %q)", group, reason, tc.group, tc.reason)
			}
		})
	}
}

func TestDecisionFreshnessNextChange(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		state   OverviewLifecycleState
		expires time.Time
		since   time.Time
		waiting bool
		want    time.Time
	}{
		{"needs recheck 48h boundary", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-47 * time.Hour), true, now.Add(time.Hour)},
		{"needs recheck already past 48h", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-49 * time.Hour), true, now.Add(-49*time.Hour + 7*24*time.Hour)},
		{"active seven day boundary", OverviewLifecycleActive, time.Time{}, now.Add(-6 * 24 * time.Hour), true, now.Add(24 * time.Hour)},
		{"expires sooner", OverviewLifecycleActive, now.Add(30 * time.Minute), now.Add(-6 * 24 * time.Hour), true, now.Add(30 * time.Minute)},
		{"terminal state never changes", OverviewLifecycleExpired, time.Time{}, now.Add(-time.Hour), true, time.Time{}},
		{"not waiting", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-47 * time.Hour), false, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DecisionFreshnessNextChange(tc.state, tc.expires, tc.since, now, tc.waiting)
			if !got.Equal(tc.want) {
				t.Fatalf("DecisionFreshnessNextChange = %v, want %v", got, tc.want)
			}
		})
	}
}
