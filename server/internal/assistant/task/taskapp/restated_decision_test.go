package taskapp

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRestatedDecisionErrorMatrix(t *testing.T) {
	const fallback = "Decide yourself."

	t.Run("same round blocks any reversible needs_user regardless of wording", func(t *testing.T) {
		for _, why := range []string{"priority", "acceptance", "only_owner_knows", ""} {
			for _, opts := range []int{2, 3, 4} {
				err := RestatedDecisionError(reviewNeedsUserState, reviewNeedsUserState, "decide_yourself", why, fallback, true, false, opts)
				if err == nil {
					t.Fatalf("why=%q opts=%d: reversible needs_user in same round was allowed", why, opts)
				}
				if !strings.Contains(err.Error(), "You decide") || !strings.Contains(err.Error(), "assumed") {
					t.Fatalf("unexpected error text: %v", err)
				}
			}
		}
	})

	t.Run("same round allows irreversible/external decision only with exactly two options", func(t *testing.T) {
		for _, why := range []string{"irreversible", "visible_to_others"} {
			if err := RestatedDecisionError(reviewNeedsUserState, reviewNeedsUserState, "decide_yourself", why, fallback, true, true, 2); err != nil {
				t.Fatalf("why=%q opts=2 refused: %v", why, err)
			}
			for _, opts := range []int{0, 1, 3, 4} {
				err := RestatedDecisionError(reviewNeedsUserState, reviewNeedsUserState, "decide_yourself", why, fallback, true, true, opts)
				if err == nil || !strings.Contains(err.Error(), "exactly two options") || !strings.Contains(err.Error(), why) {
					t.Fatalf("why=%q opts=%d: err = %v", why, opts, err)
				}
			}
		}
	})

	t.Run("new round or other prior responses are unrestricted", func(t *testing.T) {
		if err := RestatedDecisionError(reviewNeedsUserState, reviewNeedsUserState, "decide_yourself", "priority", fallback, false, false, 3); err != nil {
			t.Fatalf("new round refused: %v", err)
		}
		for _, prevResp := range []string{"", "explain_first", "not_what_i_asked"} {
			if err := RestatedDecisionError(reviewNeedsUserState, reviewNeedsUserState, prevResp, "priority", fallback, true, false, 3); err != nil {
				t.Fatalf("prevResp=%q refused: %v", prevResp, err)
			}
		}
		if err := RestatedDecisionError("accepted", reviewNeedsUserState, "decide_yourself", "priority", fallback, true, false, 2); err != nil {
			t.Fatalf("non-needs_user verdict refused: %v", err)
		}
		if err := RestatedDecisionError(reviewNeedsUserState, "rework", "decide_yourself", "priority", fallback, true, false, 2); err != nil {
			t.Fatalf("non-needs_user prevVerdict refused: %v", err)
		}
	})
}

func TestDecideYourselfAnchor(t *testing.T) {
	t1 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	if got := DecideYourselfAnchor(t2, t1); !got.Equal(t2) {
		t.Fatalf("DecideYourselfAnchor(t2, t1) = %v, want %v", got, t2)
	}
	if got := DecideYourselfAnchor(time.Time{}, t1); !got.Equal(t1) {
		t.Fatalf("DecideYourselfAnchor(zero, t1) = %v, want %v", got, t1)
	}
}

func TestRestatedDecisionErrorInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		verdict := rapid.SampledFrom([]string{"needs_user", "accepted", "rework", "parked", "cancelled"}).Draw(rt, "verdict")
		prevVerdict := rapid.SampledFrom([]string{"needs_user", "accepted", "rework", "parked", ""}).Draw(rt, "prevVerdict")
		prevResp := rapid.SampledFrom([]string{"decide_yourself", "explain_first", "not_what_i_asked", ""}).Draw(rt, "prevResp")
		newWhy := rapid.SampledFrom([]string{"priority", "acceptance", "only_owner_knows", "irreversible", "visible_to_others"}).Draw(rt, "newWhy")
		hasFollowUp := rapid.Bool().Draw(rt, "hasFollowUp")
		sameRound := rapid.Bool().Draw(rt, "sameRound")
		opts := rapid.IntRange(1, 5).Draw(rt, "opts")

		newNeverDefault := newWhy == "irreversible" || newWhy == "visible_to_others" || hasFollowUp
		err := RestatedDecisionError(verdict, prevVerdict, prevResp, newWhy, "Decide it.", sameRound, newNeverDefault, opts)

		inActiveScope := verdict == reviewNeedsUserState && prevVerdict == reviewNeedsUserState && prevResp == "decide_yourself" && sameRound
		if !inActiveScope {
			if err != nil {
				rt.Fatalf("outside same-round decide_yourself scope must allow: %v", err)
			}
			return
		}
		if !newNeverDefault {
			if err == nil {
				rt.Fatalf("same-round reversible decision (why=%q opts=%d) must always be refused", newWhy, opts)
			}
			return
		}
		wantAllowed := opts == 2
		if (err == nil) != wantAllowed {
			rt.Fatalf("same-round neverDefault decision (why=%q opts=%d): err=%v, wantAllowed=%v", newWhy, opts, err, wantAllowed)
		}
	})
}
