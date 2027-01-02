package push

import (
	"math/rand/v2"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// HUB-NOTIFYWS-RECEIPT (#21545). Provider and socket outcomes can finish in
// either order and produce at most one failure receipt.
func TestDeliveryReceiptHistory(t *testing.T) {
	rng := rand.New(rand.NewPCG(10873, 21545))
	p := newPusher(nil, t.Logf)
	for step := range 64 {
		live := rng.IntN(2) == 0
		failures := 0
		tr := p.newDeliveryTracker(pushTrackMeta{pushID: "sample", notificationID: "notice", manager: "manager", waitLive: true, onZeroAccepted: func(string, assistantwire.PushDeliveryFailed) { failures++ }}, 2)
		if step%2 == 0 {
			tr.setLiveDelivered(live)
		}
		tr.record(ResultRefused, nil)
		accepted := rng.IntN(2) == 0
		if accepted {
			tr.record(ResultAccepted, nil)
		} else {
			tr.record(ResultRefused, nil)
		}
		if step%2 != 0 {
			tr.setLiveDelivered(live)
		}
		p.sends.Wait()
		if (failures == 1) != (!accepted && !live) || failures > 1 {
			t.Fatal(step, failures, live, accepted)
		}
	}
}
