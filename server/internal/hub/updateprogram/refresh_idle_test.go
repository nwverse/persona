package updateprogram

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// The front process's replacement asks only the computers where it cuts something, and names the one that holds it.
func TestVerifyRefreshIdleAsksOnlyWhatTheReplacementCuts(t *testing.T) {
	working := []proto.Session{{SessionID: "s", Status: proto.StatusWorking, Assistant: true}}
	resident := []string{nodeproto.NodeResume}
	computer := func(id string, online bool, caps []string, sessions []proto.Session) MachineActivity {
		return MachineActivity{ID: id, Info: proto.NodeInfo{MachineUID: id, Capabilities: append([]string{nodeproto.NativeIdle}, caps...)},
			Offline: !online, Sessions: sessions}
	}
	installing := computer("box", false, nil, nil)
	installing.Deploying = true
	updating := computer("box", true, resident, working)
	updating.Deploying = true
	local := computer("box", true, resident, working)
	local.Local = true
	awaited := computer("box", false, nil, working)
	awaited.Offline = false // a restart disconnected it, and it is expected back
	silent := computer("box", true, nil, nil)
	silent.Info.Capabilities = nil // such as a node too old to say anything
	for name, c := range map[string]struct {
		computers  []MachineActivity
		busyNode   bool // the node itself finds work that the session list does not show
		builtinOff bool
		carrierOff bool   // the manager that devices_owner names, when that is another one
		want       string // the refusal's reason, "" for none
	}{
		"resident node with a running turn":             {computers: []MachineActivity{computer("box", true, resident, working)}},
		"the hub's own computer with a resident node":   {computers: []MachineActivity{local}},
		"resident node being updated":                   {computers: []MachineActivity{updating}},
		"idle computer without a resident node":         {computers: []MachineActivity{computer("box", true, nil, nil)}},
		"running turn without a resident node":          {computers: []MachineActivity{computer("box", true, nil, working)}, want: BusyConversationTurn},
		"hidden work without a resident node":           {computers: []MachineActivity{computer("box", true, nil, nil)}, busyNode: true, want: "native_idle_proof_missing"},
		"a computer that does not say":                  {computers: []MachineActivity{silent}, want: "native_idle_unsupported"},
		"offline, its last sessions shown as working":   {computers: []MachineActivity{computer("box", false, nil, working)}},
		"offline while a node is being installed there": {computers: []MachineActivity{installing}, want: BusyMachineRedeploying},
		"expected back after a restart":                 {computers: []MachineActivity{awaited}, want: BusyConversationTurn},
		"the hub's own manager is not back":             {computers: []MachineActivity{computer("box", false, nil, working)}, builtinOff: true, want: "device_roster_unavailable"},
		"another manager is away":                       {computers: []MachineActivity{computer("box", false, nil, working)}, carrierOff: true},
		"one of several computers": {computers: []MachineActivity{computer("studio", true, resident, working), computer("gone", false, nil, working),
			computer("box", true, nil, working)}, want: BusyConversationTurn},
	} {
		t.Run(name, func(t *testing.T) {
			connected := time.Now()
			asked, reserved := map[string]int{}, 0
			find := func(id string) MachineActivity {
				for _, m := range c.computers {
					if m.ID == id {
						return m
					}
				}
				t.Fatalf("unknown computer %q", id)
				return MachineActivity{}
			}
			peer := &switchProbePeer{check: func(p map[string]string) map[string]any {
				asked[p["machine_uid"]]++
				switch {
				case p["confirm"] != "":
					reserved++
					return map[string]any{"held": true}
				case c.busyNode:
					return map[string]any{"proof": ""}
				}
				return map[string]any{"proof": "quiet"}
			}}
			fleet := IdleFleet[string]{
				Machines: func() (ids []string) {
					for _, m := range c.computers {
						ids = append(ids, m.ID)
					}
					return ids
				},
				MissingEntry: func() (string, bool) { return "", false },
				DevicesOwner: func() string { return "assistant" },
				DevicesUp:    func() bool { return !c.carrierOff },
				BuiltinUp:    func() bool { return !c.builtinOff },
				Owner:        func(string) string { return "assistant" },
				Source: func(id string) IdleSource {
					m := find(id)
					return NewIdleSource(peer, connected, m.Info, "assistant", id, m.Sessions, nil, !m.Offline, true)
				},
				Activity: find,
				Fleet: func() BusyFleet {
					return BusyFleet{Machines: append([]MachineActivity(nil), c.computers...), LocalSlot: true}
				},
			}
			for _, reserve := range []bool{false, true} {
				err := VerifyRefreshIdle(fleet, reserve)
				device, reason, _ := IdleRefusalParts(err)
				if reason != c.want || err != nil && reason == "" {
					t.Fatalf("reserve %v: %v, want %q", reserve, err, c.want)
				}
				if c.want != "" && !c.builtinOff && device != "box" {
					t.Errorf("reserve %v: the refusal names %q", reserve, device)
				}
			}
			if asked["studio"]+asked["gone"] > 0 {
				t.Errorf("asked %v", asked)
			}
			if name == "idle computer without a resident node" && reserved != 1 {
				t.Errorf("the last question kept new work away %d times, want once", reserved)
			}
		})
	}
}
