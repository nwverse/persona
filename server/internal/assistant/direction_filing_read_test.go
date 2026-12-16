package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// direction.filing (#33333) reads back what direction.file wrote, under the canonical computer id whichever alias the
// caller used, with the direction's project; it writes nothing and wakes nobody.
func TestDirectionFilingNodeReadsTheBook(t *testing.T) {
	ft := directionFilingFleetEnv(t, newFleetMem())
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: treeMain, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Android parity"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Push relay"},
		proto.Session{MachineID: "mac", SessionID: "ext-term-1", Cwd: "/work/app", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, Title: "Terminal work"},
	)
	b := &ft.s.directions
	b.mu.Lock()
	if !ft.s.directionsLocked(context.Background()) || b.m["conv_lead_a"] == nil {
		b.mu.Unlock()
		t.Fatal("direction conv_lead_a is not loaded")
	}
	b.m["conv_lead_a"].Project = "release"
	b.mu.Unlock()

	read := func(machine, params string) map[string]any {
		t.Helper()
		reply, handled, err := ft.s.NodeRequest(context.Background(), machine, assistantwire.MethodDirectionFiling, json.RawMessage(params))
		if !handled || err != nil {
			t.Fatalf("read %s: handled=%v err=%v", params, handled, err)
		}
		return reply.(map[string]any)
	}
	file := func(direction string) {
		t.Helper()
		if _, handled, err := ft.s.NodeRequest(context.Background(), "mac", "direction.file",
			json.RawMessage(`{"session_id":"ext-term-1","direction":`+direction+`}`)); !handled || err != nil {
			t.Fatalf("file %s: handled=%v err=%v", direction, handled, err)
		}
	}
	direction := func(m map[string]any) any {
		t.Helper()
		v, ok := m["direction"]
		if !ok {
			t.Fatalf("ok reply without a direction field: %+v", m)
		}
		if p := v.(*string); p != nil {
			return *p
		}
		return nil
	}

	if m := read("mac", `{"session_id":"ext-term-1"}`); m["status"] != assistantwire.DirectionFileOK || direction(m) != nil || m["project"] != nil {
		t.Fatalf("never filed: %+v", m)
	}

	file(`"conv_lead_a"`)
	for _, tc := range []struct{ machine, params string }{
		{"old-mac", `{"session_id":"ext-term-1"}`},
		{"mac", `{"machine_id":"a-mac","session_id":"ext-term-1"}`},
		{"other", `{"machine_id":"mac","session_id":" ext-term-1 "}`},
	} {
		if m := read(tc.machine, tc.params); m["status"] != assistantwire.DirectionFileOK || direction(m) != "conv_lead_a" || m["project"] != "release" {
			t.Fatalf("filed, read from %s %s: %+v", tc.machine, tc.params, m)
		}
	}

	file(`"conv_lead_b"`)
	if m := read("mac", `{"session_id":"ext-term-1"}`); direction(m) != "conv_lead_b" || m["project"] != nil {
		t.Fatalf("moved to a direction with no project: %+v", m)
	}

	file(`""`)
	if m := read("mac", `{"session_id":"ext-term-1"}`); direction(m) != "" || m["project"] != nil {
		t.Fatalf("on its own: %+v", m)
	}

	file(`null`)
	if m := read("mac", `{"session_id":"ext-term-1"}`); m["status"] != assistantwire.DirectionFileOK || direction(m) != nil {
		t.Fatalf("taken out: %+v", m)
	}

	for _, params := range []string{`{"session_id":""}`, `{}`, `not json`} {
		if m := read("mac", params); m["status"] != assistantwire.DirectionFileInvalid || m["error"] == "" {
			t.Fatalf("read %s: %+v, want invalid", params, m)
		}
	}

	before, _ := json.Marshal(ft.s.directionSessionRecordsForTest(t))
	read("mac", `{"session_id":"ext-term-1"}`)
	read("mac", `{"session_id":"never-seen"}`)
	after, _ := json.Marshal(ft.s.directionSessionRecordsForTest(t))
	if string(before) != string(after) {
		t.Fatalf("a read changed the book:\n%s\n%s", before, after)
	}
	if len(ft.f.modelCalls()) != 0 || len(ft.f.sends) != 0 || len(ft.f.agentSent) != 0 {
		t.Fatal("direction.filing triggered model or send side effects")
	}
}

func (s *Service) directionSessionRecordsForTest(t *testing.T) any {
	t.Helper()
	records, err := s.directionSessionRecords(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return records
}
