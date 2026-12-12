//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"testing"
	"time"
)

// A worker may attach a command watch while its delivery is in pending_review: that state is the
// supervisor's review turn, not an owner hold. needs_user and user_check keep refusing.
func TestParkAgentWatchAllowedInPendingReview(t *testing.T) {
	st := &parkWatchTestStore{memStore: &memStore{}}
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	s.setStore(func() Store { return st })
	request := agentParkWatchRequest{
		Condition: parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"},
		Until:     "2h", Target: "Build", Wake: "New result",
	}
	ctx := t.Context()

	// The fixture task is freshly planned and supervised; put it in pending_review explicitly.
	if _, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
		v.State = reviewPending
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now().Add(-time.Minute), Verdict: verdictDone, Note: "delivered"})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if cur := todoNow(s, task.ID); cur.Supervision.state(cur) != reviewPending {
		t.Fatalf("fixture state = %q, want pending_review", cur.Supervision.state(cur))
	}
	if _, err := s.parkAgentWatch(ctx, task, "box", "s1", request, "Waiting for build", time.Now()); err != nil {
		t.Fatalf("watch in pending_review should be admitted: %v", err)
	}
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewParked || got.Supervision.parking() == nil || got.Supervision.parking().Evidence.Watch == nil {
		t.Fatalf("pending-review watch not parked: %+v", got.Supervision)
	}
}

func TestParkAgentWatchRefusedForOwnerStates(t *testing.T) {
	for _, state := range []string{reviewNeedsUser, reviewUserCheck} {
		t.Run(state, func(t *testing.T) {
			st := &parkWatchTestStore{memStore: &memStore{}}
			s, _, task := newSupervisedService(t)
			holdDigest(s)
			s.setStore(func() Store { return st })
			request := agentParkWatchRequest{
				Condition: parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"},
				Until:     "2h", Target: "Build", Wake: "New result",
			}
			ctx := t.Context()
			if _, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
				v.State = state
				return true
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.parkAgentWatch(ctx, task, "box", "s1", request, "Waiting", time.Now()); err == nil {
				t.Fatalf("watch admitted in %s", state)
			}
		})
	}
}
