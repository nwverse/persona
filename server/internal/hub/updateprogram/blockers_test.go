package updateprogram

import (
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// blockedBy is the sessions of one computer that hold back an update of the hub.
func blockedBy(info proto.NodeInfo, local, slot, hubOnly bool, rows ...proto.Session) []BusyItem {
	return AppendBlockers(nil, "box", "Box", info, local, slot, hubOnly, rows, nil, nil, func(s proto.Session) string { return s.Title })
}

func TestBlockersByHostingCapability(t *testing.T) {
	// The hosted-session signal is either the legacy node_runner_v1 capability (older nodes with the opt-in
	// switch) or session_host_v1 (current nodes, which announce only that name).
	for _, capName := range []string{"", nodeproto.NodeRunner, nodeproto.SessionHost} {
		for _, resident := range []bool{false, true} {
			for _, local := range []bool{false, true} {
				for _, slots := range []bool{false, true} {
					for _, auto := range []bool{false, true} {
						info := proto.NodeInfo{NodeUpdate: resident, Protocol: nodeproto.Version}
						if capName != "" {
							info.Capabilities = []string{capName}
						}
						// session_host_v1 exempts on any non-local machine; the legacy runner and the pre-existing
						// conditions still need a resident node with an edge slot (and, without a hosting signal, Hub-only).
						exempt := !local && (capName == nodeproto.SessionHost || slots && resident && (capName == nodeproto.NodeRunner || !auto))
						got := blockedBy(info, local, slots, slots && !auto,
							proto.Session{SessionID: "conversation", Status: proto.StatusWorking}, proto.Session{SessionID: "approval", State: proto.StateNeedsYou})
						if (len(got) == 0) != exempt {
							t.Fatalf("cap=%q resident=%v local=%v slot=%v auto=%v busy=%+v", capName, resident, local, slots, auto, got)
						}
					}
				}
			}
		}
	}
}

// A current node announces only session_host_v1 (current nodes no longer append node_runner_v1). Its runner-hosted
// working sessions must still be excluded from the Hub self-update busy list on a remote resident machine, exactly
// like the legacy node_runner_v1 signal; without either capability the session blocks the update.
func TestBlockersSkipHostedSessions(t *testing.T) {
	working := proto.Session{SessionID: "conversation", Status: proto.StatusWorking}
	info := proto.NodeInfo{NodeUpdate: true, Protocol: nodeproto.Version, Capabilities: []string{nodeproto.SessionHost}}
	if busy := blockedBy(info, false, true, false, working); len(busy) != 0 {
		t.Fatalf("session_host_v1 remote resident sessions must outlive the Hub switch: %+v", busy)
	}
	info.Capabilities = nil
	if busy := blockedBy(info, false, true, false, working); len(busy) != 1 || busy[0].SessionID != "conversation" {
		t.Fatalf("a remote working session without a hosted capability must block the Hub update: %+v", busy)
	}
}

// A session the node's session host runs is exempt from the Hub update whatever else the node advertises: session_host_v1
// alone is enough, with or without node_update (resident), an edge slot, or node updates switched on. Regression for the
// case where a current node that could not self-update held its long-lived conversations as busy for hours.
func TestBlockersExemptSessionHostWithoutResidency(t *testing.T) {
	for _, resident := range []bool{false, true} {
		for _, slots := range []bool{false, true} {
			for _, auto := range []bool{false, true} {
				info := proto.NodeInfo{NodeUpdate: resident, Protocol: nodeproto.Version, Capabilities: []string{nodeproto.SessionHost}}
				if busy := blockedBy(info, false, slots, slots && !auto,
					proto.Session{SessionID: "long-running-task", Status: proto.StatusWorking},
					proto.Session{SessionID: "scheduled-check", Status: proto.StatusIdle, State: proto.StateNeedsYou}); len(busy) != 0 {
					t.Fatalf("resident=%v slot=%v auto=%v: session_host_v1 sessions held the update: %+v", resident, slots, auto, busy)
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
		if busy := blockedBy(info, false, false, false, working); len(busy) != 1 {
			t.Errorf("%s: %+v, want the conversation", name, busy)
		}
	}
}
