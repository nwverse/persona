//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"errors"
	"testing"
	"time"
)

func TestSessionReviewTerminalAnswerRequiresMatchingDurableOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, requested, winning, delivery string
		accepted                           bool
	}{
		{"same dismiss", "dismiss", "dismiss", "", true},
		{"same sent report", sessionReviewSendAnswer, sessionReviewSendAnswer, sessionReviewDelivered, true},
		{"opposite decision", "dismiss", sessionReviewSendAnswer, sessionReviewDelivered, false},
		{"send without delivery receipt", sessionReviewSendAnswer, sessionReviewSendAnswer, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st := t.Context(), todoTestDB(t)
			first, replay := newSessionReviewFixtureOn(t, st), newSessionReviewFixtureOn(t, st)
			e := sessionReview{ID: sessionReviewPrefix + "competing", MachineID: sessionReviewMachine, SessionID: sessionReviewSource,
				State: sessionReviewPending, StartedAt: time.Now().UTC(), Delivery: tc.delivery}
			if err := first.ft.s.sessionReviewAddForTest(ctx, e); err != nil {
				t.Fatal(err)
			}
			// The request and the other manager's replay saw the same pending revision.
			if seen, _, err := replay.ft.s.sessionReviewForAnswer(ctx, e.ID); err != nil || seen.State != sessionReviewPending {
				t.Fatalf("original inventory = %+v, %v", seen, err)
			}
			if err := first.ft.s.sessionReviewFinishAnswerForTest(ctx, e, tc.winning); err != nil {
				t.Fatal(err)
			}
			err := replay.ft.s.sessionReviewFinishAnswerForTest(ctx, e, tc.requested)
			if tc.accepted && err != nil || !tc.accepted && !errors.Is(err, errSessionReviewConflictForTest) {
				t.Fatalf("concurrent outcome = %v, want accepted=%t", err, tc.accepted)
			}
			var doc sessionReviewDocumentForTest
			if _, err := st.Setting(ctx, sessionReviewSettingKey, &doc); err != nil {
				t.Fatal(err)
			}
			winner, ok := sessionReviewByIDForTest(doc.Reviews, e.ID)
			want := sessionReviewStateDismissed
			if tc.winning == sessionReviewSendAnswer {
				want = sessionReviewStateSent
			}
			if !ok || doc.Revision != 2 || winner.State != want || winner.ResolvedAt == nil || winner.Delivery != tc.delivery {
				t.Fatalf("winning revision was overwritten: %+v", doc)
			}
			if calls := sessionReviewSendAttempts(replay.ft.f); len(calls) != 0 {
				t.Fatalf("acknowledging the winning revision sent to the node again: %+v", calls)
			}
		})
	}
}
