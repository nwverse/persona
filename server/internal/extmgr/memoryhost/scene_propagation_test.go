package memoryhost

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReadSceneKeepsParamsAndCallsSeparate(t *testing.T) {
	tracker := Tracker{}
	hp := &testRuntime{}
	caller := &sceneCaller{}
	for _, tc := range []struct {
		name string
		p    wire.MemoryEntriesParams
		want wire.MemoryCallerScene
	}{
		{name: "main", p: wire.MemoryEntriesParams{Query: "q", CallerScene: wire.MemoryCallerSceneOwnerMain, Projects: []string{"proj-a"}}, want: wire.MemoryCallerSceneOwnerMain},
		{name: "work", p: wire.MemoryEntriesParams{Query: "q", CallerScene: wire.MemoryCallerSceneWorkSpace}, want: wire.MemoryCallerSceneWorkSpace},
		{name: "missing fails closed", p: wire.MemoryEntriesParams{Query: "q"}, want: wire.MemoryCallerSceneWorkSpace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.p
			r := MemorySourceRead{Contribution: "memory"}
			if !tracker.readScene(t.Context(), hp, 0, caller, memoryTestBounds(), p, &r) || r.Err != nil {
				t.Fatalf("readScene failed: %+v", r)
			}
			if p.CallerScene != tc.p.CallerScene {
				t.Fatalf("readScene mutated caller params: %q -> %q", tc.p.CallerScene, p.CallerScene)
			}
		})
	}
	reqs := caller.requests
	if len(reqs) != 3 {
		t.Fatalf("provider calls = %d, want 3 (no shared cached scene response)", len(reqs))
	}
	want := []wire.MemoryCallerScene{
		wire.MemoryCallerSceneOwnerMain,
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneWorkSpace,
	}
	for i, scene := range want {
		if reqs[i].CallerScene != scene {
			t.Fatalf("request %d scene = %q, want %q", i, reqs[i].CallerScene, scene)
		}
	}
	if len(reqs[0].Projects) != 1 || len(reqs[1].Projects) != 0 || len(reqs[2].Projects) != 0 {
		t.Fatalf("project bounds leaked across scene calls: %+v", reqs)
	}
}

func TestMemoryTensionBriefLegacyUnknownFieldRetriesOnceAndCaches(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"tension_brief"`)})
	caller := f.caller("provider-a")
	var logs []string
	f.manager.sources.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	caller.handle = func(_ context.Context, _ string, params any) (json.RawMessage, error) {
		p := params.(wire.MemoryTensionBriefParams)
		if p.CallerScene != "" || len(p.AuthorizedTiers) > 0 {
			return nil, &rpc.Error{Code: "invalid", Message: `invalid arguments: json: unknown field "caller_scene"`}
		}
		return briefResult("off"), nil
	}
	p := validBriefParams()
	p.CallerScene = wire.MemoryCallerSceneThirdPartyExt
	p.AuthorizedTiers = []string{"life"}
	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", p); err != nil {
		t.Fatal(err)
	}
	// Second call in the same generation skips the failing attempt directly.
	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", p); err != nil {
		t.Fatal(err)
	}
	sent := caller.snapshot()
	if len(sent) != 3 {
		t.Fatalf("calls=%d, want 2 on first call + 1 cached downgraded call", len(sent))
	}
	first := sent[0].params.(wire.MemoryTensionBriefParams)
	if first.CallerScene == "" || len(first.Projects) == 0 || len(first.AuthorizedTiers) == 0 {
		t.Fatalf("first request omitted new fields: %+v", first)
	}
	second := sent[1].params.(wire.MemoryTensionBriefParams)
	if second.CallerScene != "" || second.AuthorizedTiers != nil || len(second.Projects) == 0 {
		t.Fatalf("downgraded request did not preserve projects while stripping scene fields: %+v", second)
	}
	third := sent[2].params.(wire.MemoryTensionBriefParams)
	if third.CallerScene != "" || third.AuthorizedTiers != nil || len(third.Projects) == 0 {
		t.Fatalf("cached downgraded request = %+v", third)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "legacy scene-field downgrade") {
		t.Fatalf("downgrade logs = %v, want 1 cached log", logs)
	}
}

func TestMemoryTensionBriefUndeclaredLegacyProbeDowngrades(t *testing.T) {
	f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", ``)})
	caller := f.caller("provider-a")
	caller.handle = func(_ context.Context, _ string, params any) (json.RawMessage, error) {
		p := params.(wire.MemoryTensionBriefParams)
		if p.CallerScene != "" || len(p.AuthorizedTiers) > 0 {
			return nil, &rpc.Error{Code: "invalid", Message: `json: unknown field "caller_scene"`}
		}
		return briefResult("off"), nil
	}
	p := validBriefParams()
	p.CallerScene = wire.MemoryCallerSceneOwnerMain
	if _, err := f.manager.MemoryTensionBrief(t.Context(), "", p); err != nil {
		t.Fatalf("undeclared legacy provider probe failed: %v", err)
	}
	sent := caller.snapshot()
	// Call 1: probe with caller_scene (rejected); Call 2: probe without caller_scene (ok);
	// Call 3: real request directly downgraded without caller_scene, keeping projects.
	if len(sent) != 3 {
		t.Fatalf("undeclared probe calls = %d, want 3 (probe fail + probe retry + downgraded request)", len(sent))
	}
	realReq := sent[2].params.(wire.MemoryTensionBriefParams)
	if realReq.CallerScene != "" || len(realReq.Projects) == 0 {
		t.Fatalf("real request after probe downgrade = %+v", realReq)
	}
}

func TestMemoryTensionBriefLegacyProjectsRejectedAndUnrelatedErrorsNotRetried(t *testing.T) {
	t.Run("strips projects only when rejected", func(t *testing.T) {
		f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"tension_brief"`)})
		caller := f.caller("provider-a")
		caller.handle = func(_ context.Context, _ string, params any) (json.RawMessage, error) {
			p := params.(wire.MemoryTensionBriefParams)
			if p.CallerScene != "" {
				return nil, &rpc.Error{Code: "invalid", Message: `json: unknown field "caller_scene"`}
			}
			if len(p.Projects) > 0 {
				return nil, &rpc.Error{Code: "invalid", Message: `json: unknown field "projects"`}
			}
			return briefResult("off"), nil
		}
		p := validBriefParams()
		p.CallerScene = wire.MemoryCallerSceneOwnerLeader
		if _, err := f.manager.MemoryTensionBrief(t.Context(), "", p); err != nil {
			t.Fatal(err)
		}
		if _, err := f.manager.MemoryTensionBrief(t.Context(), "", p); err != nil {
			t.Fatal(err)
		}
		sent := caller.snapshot()
		if len(sent) != 4 {
			t.Fatalf("calls = %d, want 3 first + 1 cached", len(sent))
		}
		last := sent[3].params.(wire.MemoryTensionBriefParams)
		if last.CallerScene != "" || last.Projects != nil {
			t.Fatalf("cached super-legacy request = %+v", last)
		}
	})

	t.Run("unrelated unknown field text does not retry", func(t *testing.T) {
		f := newMemoryMethodFixture(t, map[string]string{"provider-a": memorySourceManifest("provider-a", `"tension_brief"`)})
		caller := f.caller("provider-a")
		caller.handle = func(_ context.Context, _ string, _ any) (json.RawMessage, error) {
			return nil, &rpc.Error{Code: "invalid", Message: `json: unknown field "other_field"`}
		}
		p := validBriefParams()
		p.CallerScene = wire.MemoryCallerSceneOwnerMain
		if _, err := f.manager.MemoryTensionBrief(t.Context(), "", p); err == nil {
			t.Fatal("expected error for unrelated unknown field")
		}
		if got := len(caller.snapshot()); got != 1 {
			t.Fatalf("calls = %d, want 1 (no retry for unrelated unknown field)", got)
		}
	})
}
