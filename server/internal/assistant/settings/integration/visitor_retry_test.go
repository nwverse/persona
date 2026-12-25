package integration_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// visitorsOffDevices are computers that take visitors' sessions unless off.
type visitorsOffDevices struct {
	busDevices
	off *atomic.Bool
}

func (d visitorsOffDevices) NodeAnnounced(_, capability string) bool {
	return !d.off.Load() || capability != nodeproto.VisitorIsolation
}

// A visitor's start that did not reach its computer goes on when it is made again under the same id: whether it was refused
// before it was kept as theirs, on its way out of the manager, or by the connection. One whose answer was lost does not.
func TestAVisitorsStartThatReachedNoComputerIsMadeAgain(t *testing.T) {
	w, off := newVisitorWorld(t), &atomic.Bool{}
	overBusWithDevices(w, visitorsOffDevices{busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}, off})
	w.picking(true)
	const id = "01a20000-0000-7000-8000-0000000000c1"
	start := func() error {
		return w.s.Call(requestrole.WithVisitor(t.Context(), w.full), "server", assistant.DeviceSessionStart,
			map[string]any{"launcher": "codex", "cwd": "/home/u/work/again", "prompt": "look", "session_id": id}, nil)
	}
	reached := func() int { return len(w.hub.agentStarts()) }
	before := reached()
	for name, refuse := range map[string]func(on bool){
		"its sessions cannot be read": func(on bool) { w.whole(!on) },
		"it does not take visitors":   off.Store,
	} {
		refuse(true)
		if err := start(); err == nil || reached() != before {
			t.Fatalf("%s: sent %d, %v", name, reached()-before, err)
		}
		refuse(false)
	}
	w.hub.on(nil, func(string, string) error { return rpc.NotSent(errors.New("the computer is away")) })
	if err := start(); err == nil || reached() != before+1 {
		t.Fatalf("after two that did not leave the manager: asked %d times, %v", reached()-before, err)
	}
	w.hub.on(nil, func(string, string) error { return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "lost"} })
	if err := start(); err == nil || reached() != before+2 {
		t.Fatalf("after one that was not sent: asked %d times, %v", reached()-before, err)
	}
	w.hub.on(nil, nil)
	if err := start(); err == nil || reached() != before+2 {
		t.Errorf("after one whose answer was lost: asked %d times, %v", reached()-before, err)
	}
}
