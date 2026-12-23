package codereview

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAcceptQualityRefusalMatrix(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Minute)
	view := func(state assistantwire.AutoReviewRunState, outcome assistantwire.AutoReviewOutcome, started time.Time, reworkStarted time.Time) assistantwire.AutoReviewViewInput {
		return assistantwire.AutoReviewViewInput{
			TodoID: wireids.TodoID("t1"), RunState: state, Outcome: outcome,
			Launcher: "codex", Model: "gpt-5", StartedAt: started, DeadlineAt: now.Add(25 * time.Minute), Now: now,
			ReworkStartedAt: reworkStarted,
		}
	}
	empty := NewAcceptDisposition("", "", "", "", "", "", false)
	refuse := func(t *testing.T, in assistantwire.AutoReviewViewInput, round, current int, d AcceptDisposition, want string) {
		t.Helper()
		err := AcceptQualityRefusal(in, round, current, d, 30*time.Minute)
		if want == "" {
			if err != nil {
				t.Fatalf("expected allowed, got %v", err)
			}
			return
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected refusal containing %q, got %v", want, err)
		}
	}

	// Disabled, synthetic zero StartedAt and normal terminal states stay allowed.
	refuse(t, assistantwire.AutoReviewViewInput{}, 0, 0, empty, "")
	refuse(t, view(assistantwire.AutoReviewRunStateRunning, "", time.Time{}, time.Time{}), 0, 0, empty, "")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, time.Time{}, time.Time{}), 0, 0, empty, "")
	for _, st := range []assistantwire.AutoReviewRunState{assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewRunStateCancelled} {
		refuse(t, view(st, "", start, time.Time{}), 0, 0, empty, "")
	}

	// Started running review (active or past deadline) refuses bare acceptance, but explicit paths pass.
	running := view(assistantwire.AutoReviewRunStateRunning, "", start, time.Time{})
	refuse(t, running, 0, 0, empty, "auto-review is still running")
	expired := view(assistantwire.AutoReviewRunStateRunning, "", now.Add(-2*time.Hour), time.Time{})
	expired.DeadlineAt = now.Add(-time.Hour)
	refuse(t, expired, 0, 0, empty, "auto-review is still running")
	refuse(t, running, 0, 0, NewAcceptDisposition("cannot", "", "", "", "", "", false), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "", "", true), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "dec_owner", "", false), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "", "reviewer timed out", false), "auto-review is still running")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "todo_follow", "remaining validation", "", "", "", false), "auto-review is still running")

	// Current-round blocking and failed reviews require an explicit structured disposition.
	blocking := view(assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, start, time.Time{})
	failed := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, start, time.Time{})
	refuse(t, blocking, 0, 0, empty, "blocking")
	refuse(t, view(assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeBlocking, start, time.Time{}), 0, 0, empty, "blocking")
	refuse(t, view(assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeReworkCapReached, start, time.Time{}), 0, 0, empty, "blocking")
	refuse(t, failed, 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, "", start, time.Time{}), 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, start, time.Time{}), 0, 0, empty, "")
	// A round bump alone does not make a blocking review old until new worker work is confirmed.
	refuse(t, blocking, 1, 0, empty, "blocking")
	refuse(t, failed, 1, 0, empty, "failed")
	confirmed := view(assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, start, start.Add(time.Minute))
	refuse(t, confirmed, 1, 0, empty, "")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, start, start.Add(time.Minute)), 1, 0, empty, "")
	for _, d := range []AcceptDisposition{
		NewAcceptDisposition("cannot", "", "", "", "", "", false),
		NewAcceptDisposition("", "", "", "", "", "", true),
		NewAcceptDisposition("", "", "", "", "", "manually verified the diff", false),
		NewAcceptDisposition("", "todo_follow", "remaining validation", "", "", "", false),
		NewAcceptDisposition("", "", "", "", "dec_owner", "", false),
	} {
		refuse(t, blocking, 0, 0, d, "")
		refuse(t, failed, 0, 0, d, "")
	}
	// A follow-up id or deferred_scope alone is not a linked deferral.
	refuse(t, failed, 0, 0, NewAcceptDisposition("", "todo_follow", "", "", "", "", false), "failed")
	refuse(t, failed, 0, 0, NewAcceptDisposition("", "", "remaining validation", "", "", "", false), "failed")
}

func TestAcceptQualityGateAppliesAndStructuredKinds(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	start := now.Add(-time.Minute)
	blocking := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateBlocking,
		Outcome: assistantwire.AutoReviewOutcomeBlocking, StartedAt: start, Now: now,
	}
	if !AcceptQualityGateApplies(blocking, 0, 0) {
		t.Fatal("current blocking review must apply the acceptance gate")
	}
	if !AcceptQualityGateApplies(blocking, 1, 0) {
		t.Fatal("unconfirmed round bump must not bypass the gate")
	}
	confirmed := blocking
	confirmed.ReworkStartedAt = start.Add(time.Second)
	if AcceptQualityGateApplies(confirmed, 1, 0) {
		t.Fatal("a blocking review superseded by confirmed new work is stale")
	}
	for _, tc := range []struct {
		d    AcceptDisposition
		kind string
	}{
		{NewAcceptDisposition("cannot", "", "", "", "", "", false), "cannot"},
		{NewAcceptDisposition("", "", "", "", "", "", true), "user_check"},
		{NewAcceptDisposition("", "todo_follow", "remaining", "", "", "", false), "linked_follow_up"},
		{NewAcceptDisposition("", "", "", "todo_cover", "", "", false), "covered_by"},
		{NewAcceptDisposition("", "", "", "", "dec_owner", "", false), "owner_decision"},
		{NewAcceptDisposition("", "", "", "", "", "manual verification complete", false), "auto_review_waiver"},
	} {
		if got := tc.d.Kind(); got != tc.kind {
			t.Fatalf("Kind() = %q, want %q", got, tc.kind)
		}
	}
	// A configured reviewer whose start fails as readonly_unsupported is a failed attempt, not unconfigured degradation.
	var re *rpc.Error
	err := &rpc.Error{Code: "readonly_unsupported", Message: "launcher cannot enforce read-only mode"}
	if !errors.As(err, &re) || ResolveStartOutcome(err) != assistantwire.AutoReviewOutcomeFailed {
		t.Fatalf("readonly_unsupported start failure outcome = %v, want failed", ResolveStartOutcome(err))
	}
}
