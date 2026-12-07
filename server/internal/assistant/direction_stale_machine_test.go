//go:build !assistant_shard || assistant_todo

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A direction recorded under a former hub's machine id (the hub moved to a new computer without machine_aliases) is
// still the hub's own conversation: the stale record must not mark the only real copy as a shadowed duplicate and
// take it out of the published list. That left the apps with no row for the direction (the exact lookup came back
// empty) and the composer said the conversation was unavailable.
func TestDirectionRecordedUnderFormerHubStaysPublished(t *testing.T) {
	st := &memStore{}
	e := directionEnv(t, st)
	ctx := t.Context()

	e.f.mu.Lock()
	e.f.hello.Assistant.Machines = []string{"server"}
	e.f.devices = []Device{{ID: "server", Name: "Hub", Online: true, Reachable: true}}
	e.f.known["dir-moved"] = true
	e.f.mu.Unlock()
	e.f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "dir-moved", MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Rec"},
	)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })

	b := &e.s.directions
	b.mu.Lock()
	if !e.s.directionsLocked(ctx) {
		b.mu.Unlock()
		t.Fatal("directions not readable")
	}
	b.m["dir-moved"] = &direction{MachineID: "old-hub", By: "user", At: time.Now().UTC(), Name: "Rec"}
	b.mu.Unlock()

	cfg := e.s.settings(ctx)
	if owner := e.s.explicitAssistantOwner(cfg, "dir-moved"); owner != "old-hub" {
		t.Fatalf("explicit owner = %q, want the stale old-hub record", owner)
	}
	if e.s.isShadowedAssistant(cfg, "server", "dir-moved") {
		t.Fatal("server/dir-moved is shadowed by a recorded machine that carries no copy")
	}
	// what publishListAtArchiveMark hides from the hub's list
	rows := []proto.Session{{SessionID: "conv1", Assistant: true}, {SessionID: "dir-moved", Assistant: true}}
	if hidden := e.s.shadowedAssistantKeys(cfg, "server", rows); len(hidden) != 0 {
		t.Fatalf("published list hides %+v, want nothing hidden", hidden)
	}
}
