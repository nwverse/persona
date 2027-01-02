//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/proto"
)

// Urgent pushes always ring and ordinary ones do not flood (P6), with the settings a hub starts with: push grading as
// it is by default and a phone that never changed its notification settings. Every burst goes the way a manager sends
// it, notify.request on the bus (the hand-over record, deliverPushFrom, the default decision gate), and what rings is
// what reached APNs.
//
// Distinct ordinary pushes (P1/P2 alerts, subscribed/decision alerts at P1, level-less subscribed notify_user,
// long finished turns, water reminders) are bounded per subject and per manager in a sliding window, and repeated
// pushes for the same pending card are bounded per card; urgent P0, reply, decision, and distinct pending card pushes
// are never counted against the ordinary cap (#22315).

const burstSize = 20

// burstSample is one notification of each kind deliverPushFrom accepts, by the name of its kind's constant: the
// deliverable sample a burst repeats. urgent says it must ring every time (P0).
type burstSample struct {
	urgent bool
	make   func(h *Hub, i int) assistantwire.Notification
}

var burstSamples = map[string]burstSample{
	"NotifyPush": {make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_push_%d", i), Kind: assistantwire.NotifyPush, Subtitle: "Persona",
			Title: "Report ready", Body: "The weekly report is ready.", RelatedKey: "report-1"}
	}},
	"NotifyDone": {make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_done_%d", i), Kind: assistantwire.NotifyDone, DeviceID: "m1",
			SessionID: "s1", Title: "Refactor", Body: "Finished.", TookMS: 120_000, LongMS: 60_000}
	}},
	"NotifyReply": {urgent: true, make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_reply_%d", i), Kind: assistantwire.NotifyReply, DeviceID: "m1",
			SessionID: "s1", Title: "Refactor", Body: fmt.Sprintf("Which branch, %d?", i)}
	}},
	"NotifyDecide": {urgent: true, make: func(_ *Hub, i int) assistantwire.Notification {
		return todoDecision(fmt.Sprintf("todo_%d", i), time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC), assistantwire.TodoPushDecide)
	}},
	"NotifyInput": {urgent: true, make: func(h *Hub, i int) assistantwire.Notification {
		ix := burstPendingCard(h, fmt.Sprintf("ix_%d", i))
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_input_%d", i), Kind: assistantwire.NotifyInput, Interaction: &ix}
	}},
	"NotifyHealthWater": {make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_water_%d", i), Kind: assistantwire.NotifyHealthWater,
			Level: assistantwire.LevelP1, Title: "Water", Body: "Time for a glass.", Health: &assistantwire.NotifyHealth{Reminder: fmt.Sprintf("r%d", i)}}
	}},
}

// burstPendingCard reports a pending card of the assistant's, as its snapshot does before the card's push.
func burstPendingCard(h *Hub, id string) proto.Interaction {
	ix := proto.Interaction{ID: id, MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, Summary: "git push",
		Manager: assistantwire.AssistantID}
	_, _, _ = h.reported.cards.Announce(ix)
	return ix
}

// defaultBurstHub is a hub with grading as it starts and one phone with the preferences a device has before it
// changes any.
func defaultBurstHub(t *testing.T) (*Hub, *fakeAPNs) {
	t.Helper()
	h, f := gradingHub(t)
	if err := setPrefs(h.push, "phone", push.DecodePrefs(nil)); err != nil {
		t.Fatal(err)
	}
	return h, f
}

// notifyOverBus sends n as a manager does.
func notifyOverBus(t *testing.T, h *Hub, n assistantwire.Notification) {
	t.Helper()
	raw, err := json.Marshal(assistantwire.NotifyRequest{Notification: n})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := busMethods[assistantwire.MethodNotify](h, context.Background(), nil, raw); err != nil {
		t.Fatalf("notify.request %s %s: %v", n.Kind, n.ID, err)
	}
}

// rang is how many alerts reached APNs, once every send on its way has finished.
func rang(t *testing.T, h *Hub, f *fakeAPNs) int {
	t.Helper()
	waitPushes(t, h)
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.got)
}

// pushKinds are the names of the assistantwire.Notify* constants a delivery names: the kinds of push a manager can ask
// the hub for. The hub delivers the health water reminder itself and hands the rest to hub/push.
func pushKinds(t *testing.T) []string {
	t.Helper()
	var kinds []string
	for path, name := range map[string]string{"push_wiring.go": "deliverPushFrom", "push/notices.go": "Deliver"} {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		before := len(kinds)
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Notify") && !slices.Contains(kinds, sel.Sel.Name) {
					kinds = append(kinds, sel.Sel.Name)
				}
				return true
			})
		}
		if len(kinds) == before {
			t.Fatalf("found no kind in %s (%s): the walk lost it", name, path)
		}
	}
	if len(kinds) != len(burstSamples) {
		t.Fatalf("deliveries name %v, and burstSamples has %d kinds", kinds, len(burstSamples))
	}
	return kinds
}

// The same notification sent again, as a manager retries it or replays its outbox, rings once whatever its kind.
func TestDefaultBurstOfOneNotificationRingsOnce(t *testing.T) {
	for _, kind := range pushKinds(t) {
		sample, ok := burstSamples[kind]
		if !ok {
			t.Errorf("deliverPushFrom accepts assistantwire.%s: give it a sample in burstSamples (push_default_burst_test.go) "+
				"so its bursts are held to the rules", kind)
			continue
		}
		t.Run(kind, func(t *testing.T) {
			h, f := defaultBurstHub(t)
			n := sample.make(h, 0)
			for range burstSize {
				notifyOverBus(t, h, n)
			}
			got := rang(t, h, f)
			if got > 1 || sample.urgent && got != 1 {
				t.Fatalf("one %s notification sent %d times rang %d times, want once", kind, burstSize, got)
			}
		})
	}
}

// Distinct water reminders, which the hub delivers itself, are capped as one subject with grading off
// (the other kinds: hub/push).
func TestDefaultDistinctWaterRemindersAreCapped(t *testing.T) {
	h, f := defaultBurstHub(t)
	disablePushGradingForTest(t, h.push)
	for i := range burstSize {
		notifyOverBus(t, h, burstSamples["NotifyHealthWater"].make(h, i))
	}
	if got := rang(t, h, f); got != pushburst.DefaultPerSubject {
		t.Fatalf("burst of %d rang %d times, want %d", burstSize, got, pushburst.DefaultPerSubject)
	}
}
