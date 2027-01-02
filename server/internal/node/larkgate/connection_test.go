package larkgate

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantLarkTransportChangesDiscardOldAllow(t *testing.T) {
	var g Connection
	store := g.Policy()
	publish := func(at time.Time) {
		gate := proxiedGate("http://api.example.test")
		gate.Rules = []proto.LarkRule{{Method: "POST", Path: "/old", Action: "allow"}, {Method: "*", Path: "**", Action: "confirm"}}
		cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
		store.Publish(store.Snapshot(), cfg, at)
	}
	publish(time.Time{})
	g.ObserveTransport(0, true)
	g.ObserveTransport(0, true)
	if store.Snapshot().Invalid() {
		t.Fatal("the first stable transport observation invalidated a cache")
	}
	g.ObserveTransport(0, false)
	if !store.Snapshot().Invalid() || store.Snapshot().Config().Gates[0].Rules[0].Action != "deny" {
		t.Fatalf("transport loss retained an allow: %+v", store.Snapshot().Config())
	}
	for _, state := range []struct {
		epoch uint64
		live  bool
	}{{epoch: 1, live: true}, {epoch: 2, live: true}} {
		publish(store.Snapshot().FetchedAt())

		g.ObserveTransport(state.epoch, state.live)
		if !store.Snapshot().Invalid() || store.Snapshot().Config().Gates[0].Rules[0].Action != "deny" {
			t.Fatalf("transport change to %+v retained an allow: %+v", state, store.Snapshot().Config())
		}
	}
}
