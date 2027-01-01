package taskapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/db"
)

func TestAdmissionSettlementStopsAtShutdownOrOwnershipChange(t *testing.T) {
	for _, stop := range []error{context.Canceled, db.ErrStartAttemptSuperseded, db.ErrTodoCompleted, db.ErrTodoRunChanged} {
		t.Run(stop.Error(), func(t *testing.T) {
			running, cancel := context.WithCancel(t.Context())
			defer cancel()
			if stop == context.Canceled {
				cancel()
			}
			calls := 0
			err := SettleAdmission(running, running, true, time.Second, db.ErrTaskPlanNotFound, t.Logf, func(write context.Context) error {
				calls++
				if write.Err() != nil {
					t.Fatal(write.Err())
				}
				if stop == context.Canceled {
					return errors.New("store unavailable")
				}
				return stop
			})
			if calls != 1 || !errors.Is(err, stop) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestAdmissionRecoveryInterleavings(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var recovery AdmissionRecovery
		var generation [3]int
		var settled [3]bool
		// Each manager owns only the unfinished snapshots it observed on startup.
		outstanding := map[int]int{}
		for step := range rapid.IntRange(2, 16).Draw(rt, "steps") {
			first := step == 0 || rapid.IntRange(0, 5).Draw(rt, "restart") == 0
			if first {
				recovery = AdmissionRecovery{}
				outstanding = map[int]int{}
				for i, g := range generation {
					if !settled[i] {
						outstanding[i] = g
					}
				}
			}
			replaced := rapid.IntRange(-1, 2).Draw(rt, "replace")
			if !first && replaced >= 0 {
				generation[replaced]++
				settled[replaced] = false
				delete(outstanding, replaced)
			}
			seen := map[int]bool{}
			failed := false
			busy := rapid.Bool().Draw(rt, "busy")
			err := recovery.Recover(func(string) bool { return busy }, func(visit VisitAdmission) {
				for i, g := range generation {
					if settled[i] {
						continue
					}
					visit("plan", i, "todo", string(rune('a'+g)), func() error {
						if want, ok := outstanding[i]; busy || !ok || want != g || seen[i] {
							rt.Fatalf("unexpected settlement %d/%d", i, g)
						}
						seen[i] = true
						switch rapid.IntRange(0, 2).Draw(rt, "outcome") {
						case 0:
							failed = true
							return AdmissionWrite(false)
						case 1:
							return startfailure.ErrStillPending
						}
						settled[i] = true
						delete(outstanding, i)
						return AdmissionWrite(true)
					})
				}
			})
			for i := range outstanding {
				if !busy && !seen[i] {
					rt.Fatal("lost outstanding claim")
				}
			}
			if recovery.Load() != (len(outstanding) == 0) || (err != nil) != failed {
				rt.Fatal("wrong recovery status")
			}
		}
	})
}
