package startplan

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReservationReleasedOnce(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		success, async, listed, starting, settle bool
	}{
		{"early return", false, false, false, false, false},
		{"synchronous", true, false, false, false, false},
		{"async not listed", true, true, false, false, true},
		{"async starting", true, true, true, true, true},
		{"async already settled", true, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slot := Reservation{owner: "manager", id: "reservation"}
			type result struct {
				owner, mid, sid string
				id              assistantwire.ExecutionPoolReservationID
				settled         bool
			}
			done := make(chan result, 3)
			release := func(owner string, id assistantwire.ExecutionPoolReservationID, mid, sid string) {
				done <- result{owner, mid, sid, id, false}
			}
			settle := func(owner, mid, sid string, id assistantwire.ExecutionPoolReservationID) {
				done <- result{owner, mid, sid, id, true}
			}
			func() {
				defer slot.Release(release)
				if tc.success {
					slot.Started("m", proto.Session{SessionID: "s", Starting: tc.async}, tc.async, tc.listed, tc.starting, release, settle)
				}
			}()
			slot.Release(release)
			want := result{owner: "manager", id: "reservation", settled: tc.settle}
			if tc.success {
				want.mid, want.sid = "m", "s"
			}
			select {
			case got := <-done:
				if got != want || len(done) > 0 || slot.id != "" {
					t.Fatalf("release %+v want %+v, pending %d", got, want, len(done))
				}
			case <-time.After(3 * time.Second):
				t.Fatal("reservation not released")
			}
		})
	}
}
