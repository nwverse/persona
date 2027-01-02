package startplan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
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

func TestPoolReservationCarriesExplicitMachineIntent(t *testing.T) {
	for _, tc := range []struct {
		name, machine, sticky string
		selection             proto.ExecutionPoolMachineSelection
	}{
		{"automatic with one allowed preference", "", "m1", proto.ExecutionPoolMachineSelectionAuto},
		{"explicit with previous preference", "m1", "m2", proto.ExecutionPoolMachineSelectionPinned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Admission[struct{}]{
				HTTP:    httptest.NewRequest(http.MethodPost, "/api/v1/sessions", nil),
				Request: Request{Pool: "both", MachineID: tc.machine, AllowedMachines: []string{"m1"}, StickyMachine: tc.sticky},
			}
			var got proto.ExecutionPoolResolveRequest
			h := Pool{
				Owner:  func(http.ResponseWriter, *http.Request) (string, bool) { return "manager", true },
				Wait:   func(context.Context, string) bool { return true },
				Offers: func(string, string) bool { return true },
				Reserve: func(_ context.Context, _ string, req proto.ExecutionPoolResolveRequest) (proto.ExecutionPoolResolveResult, assistantwire.ExecutionPoolReservationID, error) {
					got = req
					return proto.ExecutionPoolResolveResult{Machine: "m1"}, "slot", nil
				},
			}
			if !a.resolvePool(httptest.NewRecorder(), h) || got.MachineSelection != tc.selection || got.StickyMachine != tc.sticky || !slices.Equal(got.AllowedMachines, []string{"m1"}) {
				t.Fatalf("reserve request = %+v", got)
			}
		})
	}
}
