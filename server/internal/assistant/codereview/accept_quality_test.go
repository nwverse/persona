package codereview

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAcceptQualityRefusalMatrix(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Minute)
	view := func(state assistantwire.AutoReviewRunState, outcome assistantwire.AutoReviewOutcome, started time.Time, round int) assistantwire.AutoReviewViewInput {
		return assistantwire.AutoReviewViewInput{
			TodoID: wireids.TodoID("t1"), RunState: state, Outcome: outcome,
			Launcher: "codex", Model: "gpt-5", StartedAt: started, DeadlineAt: now.Add(25 * time.Minute), Now: now,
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
	refuse(t, view(assistantwire.AutoReviewRunStateRunning, "", time.Time{}, 0), 0, 0, empty, "")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, time.Time{}, 0), 0, 0, empty, "")
	for _, st := range []assistantwire.AutoReviewRunState{assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewRunStateCancelled} {
		refuse(t, view(st, "", start, 0), 0, 0, empty, "")
	}

	// Started running review (active or past deadline) refuses bare acceptance, but explicit paths pass.
	running := view(assistantwire.AutoReviewRunStateRunning, "", start, 0)
	refuse(t, running, 0, 0, empty, "auto-review is still running")
	expired := view(assistantwire.AutoReviewRunStateRunning, "", now.Add(-2*time.Hour), 0)
	expired.DeadlineAt = now.Add(-time.Hour)
	refuse(t, expired, 0, 0, empty, "auto-review is still running")
	refuse(t, running, 0, 0, NewAcceptDisposition("cannot", "", "", "", "", "", false), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "", "", true), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "", "dec_owner", false), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "reason", "", "", "", "", false), "auto-review is still running")

	// Current-round blocking and failed reviews require an explicit structured disposition.
	blocking := view(assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, start, 0)
	failed := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, start, 0)
	refuse(t, blocking, 0, 0, empty, "blocking")
	refuse(t, view(assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeBlocking, start, 0), 0, 0, empty, "blocking")
	refuse(t, view(assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeReworkCapReached, start, 0), 0, 0, empty, "blocking")
	refuse(t, failed, 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, "", start, 0), 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, start, 0), 0, 0, empty, "")
	refuse(t, blocking, 1, 0, empty, "")
	refuse(t, failed, 1, 0, empty, "")
	for _, d := range []AcceptDisposition{
		NewAcceptDisposition("cannot", "", "", "", "", "", false),
		NewAcceptDisposition("", "", "", "", "", "", true),
		NewAcceptDisposition("", "manual verification complete", "", "", "", "", false),
		NewAcceptDisposition("", "", "todo_follow", "remaining validation", "", "", false),
		NewAcceptDisposition("", "", "", "", "todo_carrier", "", false),
		NewAcceptDisposition("", "", "", "", "", "dec_owner", false),
	} {
		refuse(t, blocking, 0, 0, d, "")
		refuse(t, failed, 0, 0, d, "")
	}
	// A follow-up id or deferred_scope alone is not a linked deferral.
	refuse(t, failed, 0, 0, NewAcceptDisposition("", "", "todo_follow", "", "", "", false), "failed")
	refuse(t, failed, 0, 0, NewAcceptDisposition("", "", "", "remaining validation", "", "", false), "failed")
}
