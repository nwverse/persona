package connector

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSetCallerSceneNeverReadsModelArguments(t *testing.T) {
	args := json.RawMessage(`{"caller_scene":"owner_main","authorized_tiers":["health"]}`)
	params := wire.MCPToolCallParams{Args: wire.MCPToolArguments(args), CallerScene: wire.MemoryCallerSceneOwnerMain}
	ctx := WithCallContext(t.Context(), CallContext{CallerScene: wire.MemoryCallerSceneDevAgentHandoff})
	cc, _ := CallContextOf(ctx)
	SetCallerScene(&params.CallerScene, cc.CallerScene)
	if params.CallerScene != wire.MemoryCallerSceneDevAgentHandoff {
		t.Fatalf("caller_scene = %q, want authoritative handoff", params.CallerScene)
	}
	if string(params.Args) != string(args) {
		t.Fatalf("model arguments were rewritten: %s", params.Args)
	}
	SetCallerScene(&params.CallerScene, wire.MemoryCallerScene("forged_scene"))
	if params.CallerScene != "" {
		t.Fatalf("invalid scene was not cleared: %q", params.CallerScene)
	}
}

func TestResolveToolCallerScene(t *testing.T) {
	for _, tc := range []struct {
		name, want       string
		assistant        bool
		outwardOrBlocked bool
		assembled        wire.MemoryCallerScene
	}{
		{"owner main", string(wire.MemoryCallerSceneOwnerMain), true, false, wire.MemoryCallerSceneOwnerMain},
		{"owner leader", string(wire.MemoryCallerSceneOwnerLeader), true, false, wire.MemoryCallerSceneOwnerLeader},
		{"assistant unknown fails closed", string(wire.MemoryCallerSceneWorkSpace), true, false, ""},
		{"assistant invalid fails closed", string(wire.MemoryCallerSceneWorkSpace), true, false, "bogus"},
		{"assistant outward overrides main", string(wire.MemoryCallerSceneOutward), true, true, wire.MemoryCallerSceneOwnerMain},
		{"coding agent gets handoff", string(wire.MemoryCallerSceneDevAgentHandoff), false, false, ""},
		{"outward coding agent gets outward", string(wire.MemoryCallerSceneOutward), false, true, ""},
	} {
		if got := ResolveToolCallerScene(tc.assistant, tc.outwardOrBlocked, tc.assembled); string(got) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestNewCallContextAndCallerSceneHelpers(t *testing.T) {
	cc := NewCallContext("", "", "dev_1", true, []string{"finance"}, wire.MemoryCallerSceneOwnerMain)
	if cc.Track != "main" || cc.TrackKind != "" || cc.OriginDeviceID != "dev_1" || len(cc.Categories) != 1 || cc.CallerScene != wire.MemoryCallerSceneOwnerMain {
		t.Fatalf("main CallContext = %+v", cc)
	}
	sp := NewCallContext("team-a", "space", "", false, []string{"ignored"}, wire.MemoryCallerScene("invalid"))
	if sp.Track != "team-a" || sp.TrackKind != "space" || sp.Categories != nil || sp.CallerScene != "" {
		t.Fatalf("space CallContext = %+v", sp)
	}
	ctx := WithCallerScene(WithCallContext(t.Context(), cc), wire.MemoryCallerSceneOwnerLeader)
	got, ok := CallContextOf(ctx)
	if !ok || got.Track != "main" || got.CallerScene != wire.MemoryCallerSceneOwnerLeader {
		t.Fatalf("WithCallerScene = %+v (%v)", got, ok)
	}
	if ValidCallerScene(wire.MemoryCallerScene("bad")) != "" || ParseCallerScene("bad") != "" {
		t.Fatal("invalid scene was not cleared")
	}
}
