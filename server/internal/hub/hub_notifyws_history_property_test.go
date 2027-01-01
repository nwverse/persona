package hub

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
)

// HUB-NOTIFYWS-OFFLINE-RING (#10873). Admission by any sibling prevents
// retention. The failure receipt (#21545) is TestDeliveryReceiptHistory's in hub/push.
func TestHubNotifyWSHistoryAdmission(t *testing.T) {
	rng := rand.New(rand.NewPCG(10873, 21545))
	h := ringHub(t)
	for step := range 16 {
		sockets := make([]*client, 1+rng.IntN(4))
		live := false
		for i := range sockets {
			c := ringConnect(t, h, "phone", "ws_notify")
			sockets[i] = c
			if rng.IntN(3) == 0 || step == 0 {
				live = true
			} else {
				for range cap(c.out) {
					c.out <- []byte(`{}`)
				}
			}
		}
		payload := pushburst.NotifyPayload(extwire.NotifyRequest{Title: strconv.Itoa(step), Level: extwire.LevelActive}, "", "")
		reach := h.notifyWSFrom("", push.KindAlert, func(i18n.Lang) map[string]any { return payload }, nil, push.QuietNone)
		kept := 0
		if !live {
			kept = 1
		}
		if reach.Reachable != len(sockets) || reach.Selected != len(sockets) || reach.Kept != kept || reach.Delivered != live {
			t.Fatalf("step %d: %+v", step, reach)
		}
		for _, c := range sockets {
			ringDisconnect(h, c)
		}
		c := ringConnect(t, h, "phone", "ws_notify")
		if got := len(ringSent(c)); got != kept {
			t.Fatal(got, kept)
		}
		ringDisconnect(h, c)
	}
}

// HUB-NOTIFYWS-SLOW-SUBSCRIBER (#3133, #2177). The cursor stops at the last
// in-flight write, regardless of the live queue capacity.
func TestHubNotifyWSHistoryCursorGap(t *testing.T) {
	for _, depth := range []int{1, 3, 8} {
		t.Run(strconv.Itoa(depth), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				h := &Hub{clients: map[*client]struct{}{}}
				c := &client{out: make(chan []byte, depth)}
				h.mu.Lock()
				h.clients[c] = struct{}{}
				h.mu.Unlock()
				w := &gatedSocket{gate: make(chan struct{})}
				go c.writeWS(ctx, w, func(heartbeatConfig) {})
				for range depth + 2 {
					h.broadcastRaw("notice", []byte(`{"type":"notice"}`))
					synctest.Wait()
				}
				close(w.gate)
				synctest.Wait()
				h.broadcastRaw("notice", []byte(`{"type":"notice"}`))
				synctest.Wait()
				if got := w.seqs(); !c.dropped.Load() || len(got) != 1 || got[0] != 1 {
					t.Fatal(got)
				}
			})
		})
	}
}

// HUB-NOTIFYWS-GRADING (#12578). Each independently keyed background alert
// stays in the held list and bypasses both the socket and provider.
func TestHubNotifyWSHistoryGrading(t *testing.T) {
	h, _ := gradingHub(t)
	h.clients = make(map[*client]struct{})
	if err := h.push.SetGrading(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	c := &client{role: roleFull, out: make(chan []byte, 20), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	addTestClient(h, c)
	for n := range 8 {
		id := fmt.Sprintf("subject-%d", n)
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP2, id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if *attempts != 0 || len(c.out) != 0 || len(heldPushes(t, h)) != 8 {
		t.Fatal(*attempts, len(c.out))
	}
}

// HUB-NOTIFYWS-PUSH-START (#7655). Restart after the provider accepted a
// start but before the device answered. Every new instance sees the same hold.
func TestHubNotifyWSHistoryStartAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, sink, stop := localFleetLoop(t)
		stop()
		h.live.update("phone", func(v *db.LiveActivity) { v.PushToken = "" })
		for i := range 4 {
			la := newLiveActivities(h)
			la.load(t.Context())
			la.flush(FleetState{Phase: "working", Working: i + 1}, true, true)
			synctest.Wait()
			if got := sink.count("phone", "liveactivity", "start"); got != 1 {
				t.Fatalf("restart %d got %d starts", i, got)
			}
			synctest.Sleep(3 * time.Minute)
		}
	})
}
