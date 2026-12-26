package devices

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestFleetSessionsVersionBumpsOnLifecycleMutations(t *testing.T) {
	d := newCancelledOnCleanup(t)
	base := d.config()

	// 1. startMachines adding a machine bumps FleetSessionsVersion.
	v0 := d.FleetSessionsVersion()
	cfg := base
	cfg.Machines = []json.RawMessage{json.RawMessage(`{"id":"box-a","name":"Box A","kind":"link","ssh_host":"box-a-1.example.test"}`)}
	d.Configure(cfg)
	v1 := d.FleetSessionsVersion()
	if v1 <= v0 {
		t.Fatalf("adding machine did not bump FleetSessionsVersion: %d -> %d", v0, v1)
	}

	// 2. startMachines replacing a machine (config changed, same ID) bumps FleetSessionsVersion.
	cfg.Machines = []json.RawMessage{json.RawMessage(`{"id":"box-a","name":"Box A","kind":"link","ssh_host":"box-a-2.example.test"}`)}
	d.Configure(cfg)
	v2 := d.FleetSessionsVersion()
	if v2 <= v1 {
		t.Fatalf("replacing machine did not bump FleetSessionsVersion: %d -> %d", v1, v2)
	}

	// 3. startMachines removing a machine bumps FleetSessionsVersion.
	cfg.Machines = nil
	d.Configure(cfg)
	v3 := d.FleetSessionsVersion()
	if v3 <= v2 {
		t.Fatalf("removing machine did not bump FleetSessionsVersion: %d -> %d", v2, v3)
	}

	// 4. fleetRegroup adding/changing mesh-derived machines bumps FleetSessionsVersion.
	cfg.Mesh = memberMesh("hub-a", "pc")
	d.Configure(cfg)
	v4 := d.FleetSessionsVersion()
	if v4 <= v3 {
		t.Fatalf("fleetRegroup adding derived machine did not bump FleetSessionsVersion: %d -> %d", v3, v4)
	}
	cfg.Mesh = memberMesh("hub-b", "pc")
	d.Configure(cfg)
	v5 := d.FleetSessionsVersion()
	if v5 <= v4 {
		t.Fatalf("fleetRegroup replacing derived machine did not bump FleetSessionsVersion: %d -> %d", v4, v5)
	}

	// 5. forceRevokeDisconnect ends warm grace and bumps FleetSessionsVersion.
	m := newMachine(d, MachineConfig{ID: "box-rev", Name: "Box Rev"})
	d.addEntry(m)
	m.mu.Lock()
	m.warmUntil = time.Now().Add(time.Minute)
	m.mu.Unlock()
	vBeforeRevoke := d.FleetSessionsVersion()
	m.forceRevokeDisconnect()
	vAfterRevoke := d.FleetSessionsVersion()
	if vAfterRevoke <= vBeforeRevoke {
		t.Fatalf("forceRevokeDisconnect did not bump FleetSessionsVersion: %d -> %d", vBeforeRevoke, vAfterRevoke)
	}
}

func TestCurrentConnectionStateSingleLock(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box", Name: "box"})
	m.reconnectGrace = time.Hour
	d.addEntry(m)

	if found, listed, complete := d.CurrentConnectionState("nobody"); found || listed || complete {
		t.Fatalf("unknown machine = (%v, %v, %v), want (false, false, false)", found, listed, complete)
	}
	if found, listed, complete := d.CurrentConnectionState("box"); !found || listed || complete {
		t.Fatalf("disconnected machine = (%v, %v, %v), want (true, false, false)", found, listed, complete)
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	peer := rpc.New("h", c1)
	defer peer.Close(rpc.ErrClosed)

	// Retained pre-reconnect snapshot: found=true, listed=false, complete=false.
	m.mu.Lock()
	m.peer = peer
	m.online = true
	m.sessions = []proto.Session{{SessionID: "stale"}}
	m.sessionsListed = false
	m.initialListDone = false
	m.sessionsComplete = false
	m.mu.Unlock()
	if found, listed, complete := d.CurrentConnectionState("box"); !found || listed || complete {
		t.Fatalf("stale pre-reconnect = (%v, %v, %v), want (true, false, false)", found, listed, complete)
	}

	// Live listed but incomplete snapshot: found=true, listed=true, complete=false.
	m.mu.Lock()
	m.sessionsListed = true
	m.initialListDone = true
	m.sessionsComplete = false
	m.mu.Unlock()
	if found, listed, complete := d.CurrentConnectionState("box"); !found || !listed || complete {
		t.Fatalf("partial snapshot = (%v, %v, %v), want (true, true, false)", found, listed, complete)
	}

	// Live listed and complete snapshot: found=true, listed=true, complete=true.
	m.mu.Lock()
	m.sessionsComplete = true
	m.mu.Unlock()
	if found, listed, complete := d.CurrentConnectionState("box"); !found || !listed || !complete {
		t.Fatalf("complete snapshot = (%v, %v, %v), want (true, true, true)", found, listed, complete)
	}

	// Reload grace fails closed on both listed and complete.
	m.mu.Lock()
	m.reloadUntil = time.Now().Add(time.Minute)
	m.mu.Unlock()
	if found, listed, complete := d.CurrentConnectionState("box"); !found || listed || complete {
		t.Fatalf("reload grace = (%v, %v, %v), want (true, false, false)", found, listed, complete)
	}
	m.mu.Lock()
	m.reloadUntil = time.Time{}
	m.warmUntil = time.Now().Add(time.Minute)
	m.mu.Unlock()
	if found, listed, complete := d.CurrentConnectionState("box"); !found || listed || complete {
		t.Fatalf("warm grace = (%v, %v, %v), want (true, false, false)", found, listed, complete)
	}
}
