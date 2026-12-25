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
