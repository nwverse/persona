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
					return NewIdleSource(peer, connected, "assistant", m, nil, !m.Offline, true, false)
				},
				Activity: find,
				Fleet: func() BusyFleet {
					return BusyFleet{Machines: append([]MachineActivity(nil), c.computers...)}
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

// The Hub update switch, a controlled migration and the front-process
// refresh treat resident sessions differently. The update switch carries a
// deadline and exempts hosted nodes; migration passes zero and still requires
// proof; refresh filters by restartCuts and names the computer it cuts.
func TestSwitchMigrationAndRefreshModes(t *testing.T) {
	working := []proto.Session{{SessionID: "s", Status: proto.StatusWorking, Assistant: true}}
	computer := func(id string, caps []string) MachineActivity {
		return MachineActivity{ID: id, Info: proto.NodeInfo{MachineUID: id, Protocol: nodeproto.Version, Capabilities: append([]string{nodeproto.NativeIdle}, caps...)}, Sessions: working}
	}
	resident := computer("box", []string{nodeproto.NodeResume})
	cut := computer("studio", nil)
	connected := time.Now()
	peer := &switchProbePeer{check: func(map[string]string) map[string]any {
		return map[string]any{"proof": "quiet"}
	}}
	source := func(m MachineActivity, hubSwitch bool) IdleSource {
		return NewIdleSource(peer, connected, "assistant", m, nil, !m.Offline, true, hubSwitch)
	}

	// Ordinary update: the resident node's hosted session needs no proof.
	if src := source(resident, true); src.refusal != "" {
		t.Fatalf("update hosted source refused: %q", src.refusal)
	}
	// Migration (zero deadline / no hosted exemption) must still ask.
	if src := source(resident, false); src.refusal != "session_busy_or_unknown" {
		t.Fatalf("migration source refusal=%q, want session_busy_or_unknown", src.refusal)
	}
	// The front-process refresh keeps only the computer it cuts and names it.
	fleet := IdleFleet[string]{
		Machines:     func() []string { return []string{"box", "studio"} },
		MissingEntry: func() (string, bool) { return "", false },
		DevicesOwner: func() string { return "assistant" },
		DevicesUp:    func() bool { return true },
		BuiltinUp:    func() bool { return true },
		Owner:        func(string) string { return "assistant" },
		Activity: func(id string) MachineActivity {
			if id == "box" {
				return resident
			}
			return cut
		},
		Source: func(id string) IdleSource {
			if id == "box" {
				return source(resident, false)
			}
			return source(cut, false)
		},
		Fleet: func() BusyFleet {
			return BusyFleet{Machines: []MachineActivity{resident, cut}}
		},
	}
	err := VerifyRefreshIdle(fleet, true)
	device, reason, ok := IdleRefusalParts(err)
	if !ok || device != "studio" || reason != BusyConversationTurn {
		t.Fatalf("refresh err=%v (%q,%q), want studio/%s", err, device, reason, BusyConversationTurn)
	}
}

// An empty first entry in the missing-machine scan keeps the empty device id
// in the refusal, even when later entries are missing too.
func TestVerifyIdleMissingEntryKeepsEmptyID(t *testing.T) {
	fleet := IdleFleet[string]{
		Machines:     func() []string { return []string{"present"} },
		MissingEntry: func() (string, bool) { return "", true },
		DevicesOwner: func() string { return "assistant" },
		BuiltinUp:    func() bool { return true },
		Owner:        func(string) string { return "assistant" },
		Source: func(string) IdleSource {
			return IdleSource{device: "present", peer: &switchProbePeer{}, uid: "present"}
		},
		Fleet: func() BusyFleet { return BusyFleet{} },
	}
	device, reason, ok := IdleRefusalParts(VerifyIdleOf(time.Time{}, fleet, func(string) bool { return true }, true))
	if !ok || device != "" || reason != "missing_from_device_roster" {
		t.Fatalf("refusal=%v ok=%v device=%q reason=%q, want empty device and %q",
			device, ok, device, reason, "missing_from_device_roster")
	}
}
