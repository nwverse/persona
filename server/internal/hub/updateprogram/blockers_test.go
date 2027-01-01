package updateprogram

import (
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// blockedBy is the sessions of one computer that hold back an update of the hub.
func blockedBy(info proto.NodeInfo, local, slot bool, rows ...proto.Session) []BusyItem {
	return ActivityBusy(BusyFleet{Machines: []MachineActivity{{ID: "box", Name: "Box", Info: info, Local: local, LocalSlot: slot, Sessions: rows}}})
}

func TestBlockersByHostingCapability(t *testing.T) {
	for _, capName := range []string{"", nodeproto.NodeResume, nodeproto.NodeRunner, nodeproto.SessionHost} {
		for _, resident := range []bool{false, true} {
			for _, local := range []bool{false, true} {
				for _, slot := range []bool{false, true} {
					info := proto.NodeInfo{Protocol: nodeproto.Version, NodeUpdate: resident, Capabilities: []string{capName}}
					exempt := capName == nodeproto.SessionHost || capName == nodeproto.NodeResume || !local && slot && resident
					got := blockedBy(info, local, slot, proto.Session{SessionID: "conversation", Status: proto.StatusWorking}, proto.Session{SessionID: "approval", State: proto.StateNeedsYou})
					if (len(got) == 0) != exempt {
						t.Fatalf("cap=%q resident=%v local=%v slot=%v busy=%+v", capName, resident, local, slot, got)
					}
				}
			}
		}
	}
}

// Without a hosting capability, or on a pre-handshake peer, the same sessions still block the update.
func TestBlockersNeedTheHandshake(t *testing.T) {
	working := proto.Session{SessionID: "long-running-task", Status: proto.StatusWorking}
	for name, info := range map[string]proto.NodeInfo{
		"no capability": {Protocol: nodeproto.Version},
		"no handshake":  {Capabilities: []string{nodeproto.SessionHost}},
	} {
		if busy := blockedBy(info, false, false, working); len(busy) != 1 {
			t.Errorf("%s: %+v, want the conversation", name, busy)
		}
	}
}
