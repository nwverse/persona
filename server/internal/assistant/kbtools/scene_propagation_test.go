package kbtools

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

func emptyScenePage() []wire.MemoryEntriesResult {
	return []wire.MemoryEntriesResult{{Tagged: true}}
}

func TestSemanticMainFactsPropagatesVerifiedScene(t *testing.T) {
	h := newHost(t)
	for _, tc := range []struct {
		name    string
		leader  bool
		want    wire.MemoryCallerScene
		project bool
	}{
		{name: "main", want: wire.MemoryCallerSceneOwnerMain},
		{name: "leader", leader: true, want: wire.MemoryCallerSceneOwnerLeader, project: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got wire.MemoryEntriesParams
			reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
				got = p
				return emptyScenePage()
			})
			ctx := WithMemoryPersonal(t.Context(), true)
			if tc.leader {
				ctx = WithMemoryProject(ctx, "atlas")
			} else {
				ctx = WithOwnerMain(ctx, nil)
			}
			semanticMainFacts(ctx, nil, h.e, reader, "warehouse delivery", true, extwire.MemoryTimeoutScopeMain)
			if got.CallerScene != tc.want {
				t.Fatalf("caller_scene = %q, want %q", got.CallerScene, tc.want)
			}
			if tc.project && (len(got.Projects) != 1 || got.Projects[0] != "atlas") {
				t.Fatalf("projects = %v, want atlas", got.Projects)
			}
		})
	}
}

func TestWorkerSharedFactsUseHandoffScene(t *testing.T) {
	h := newHost(t)
	var got wire.MemoryEntriesParams
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		got = p
		return emptyScenePage()
	})
	c := NewWithSync(h, reader)
	if _, ok := c.readSharedFacts(t.Context(), "warehouse delivery", workerScope{project: "atlas"}); !ok {
		t.Fatal("empty confirmed read failed")
	}
	if got.CallerScene != wire.MemoryCallerSceneDevAgentHandoff {
		t.Fatalf("caller_scene = %q, want dev_agent_handoff", got.CallerScene)
	}
}

func TestSearchRecallUsesAuthoritativeCallerScene(t *testing.T) {
	h := newHost(t)
	for _, scene := range []wire.MemoryCallerScene{
		wire.MemoryCallerSceneOwnerMain,
		wire.MemoryCallerSceneOwnerLeader,
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneDevAgentHandoff,
	} {
		t.Run(string(scene), func(t *testing.T) {
			var got wire.MemoryEntriesParams
			reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
				got = p
				return emptyScenePage()
			})
			c := NewWithSync(h, reader, WithCallerAuthority(h))
			ctx := WithMemoryPersonal(t.Context(), true)
			ctx = kbrel.WithCaller(ctx, kbrel.Caller{Known: true})
			ctx = connector.WithCallContext(ctx, connector.CallContext{CallerScene: scene})
			if _, status := c.searchRecall(ctx, h.e, "warehouse delivery", kb.KindProject, false); status.failed() {
				t.Fatalf("search failed: %+v", status)
			}
			if got.CallerScene != scene {
				t.Fatalf("caller_scene = %q, want %q", got.CallerScene, scene)
			}
		})
	}

	t.Run("unknown caller fails closed", func(t *testing.T) {
		var got wire.MemoryEntriesParams
		reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
			got = p
			return emptyScenePage()
		})
		h.retireFacts = CallerFacts{conversation: "side"}
		c := NewWithSync(h, reader, WithCallerAuthority(h))
		ctx := kbrel.WithCaller(WithMemoryPersonal(context.Background(), true), kbrel.Caller{Known: true})
		if _, status := c.searchRecall(ctx, h.e, "warehouse delivery", kb.KindProject, false); status.failed() {
			t.Fatalf("search failed: %+v", status)
		}
		if got.CallerScene != wire.MemoryCallerSceneWorkSpace {
			t.Fatalf("caller_scene = %q, want work_space", got.CallerScene)
		}
	})

	t.Run("leader boundProject reuse keeps owner_leader and projects", func(t *testing.T) {
		var got wire.MemoryEntriesParams
		reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
			got = p
			return emptyScenePage()
		})
		h.retireFacts = CallerFacts{conversation: "lead-1", isLeader: true, boundProject: "atlas"}
		c := NewWithSync(h, reader, WithCallerAuthority(h))
		ctx := kbrel.WithCaller(WithMemoryPersonal(context.Background(), true), kbrel.Caller{Known: true})
		if _, status := c.searchRecall(ctx, h.e, "warehouse delivery", "", true); status.failed() {
			t.Fatalf("leader reuse search failed: %+v", status)
		}
		if got.CallerScene != wire.MemoryCallerSceneOwnerLeader || len(got.Projects) != 1 || got.Projects[0] != "atlas" {
			t.Fatalf("leader reuse params = %+v, want owner_leader with project atlas", got)
		}
	})

	t.Run("guest caller fails closed to outward without leader boundProject", func(t *testing.T) {
		var got wire.MemoryEntriesParams
		reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
			got = p
			return emptyScenePage()
		})
		h.retireFacts = CallerFacts{conversation: "guest-1", isLeader: true, boundProject: "atlas"}
		c := NewWithSync(h, reader, WithCallerAuthority(h))
		ctx := WithGuestMemory(kbrel.WithCaller(context.Background(), kbrel.Caller{Known: true, Guest: true}), "guest-1")
		if _, status := c.searchRecall(ctx, h.e, "warehouse delivery", kb.KindProject, false); status.failed() {
			t.Fatalf("guest search failed: %+v", status)
		}
		if got.CallerScene != wire.MemoryCallerSceneOutward || len(got.Projects) != 0 {
			t.Fatalf("guest params = %+v, want outward with empty projects", got)
		}
	})

	t.Run("owner_main and owner_leader do not drop extension-released health entries", func(t *testing.T) {
		healthEntry := wire.MemoryEntry{
			ID: "health-sleep", Text: "sleep target eight hours", Domain: "health", OriginSpace: "health",
			Status: "active", Layer: "fact", SourceRef: "external:sleep-log",
		}
		for _, tc := range []struct {
			name   string
			scene  wire.MemoryCallerScene
			expect int
		}{
			{"owner_main", wire.MemoryCallerSceneOwnerMain, 1},
			{"owner_leader", wire.MemoryCallerSceneOwnerLeader, 1},
			{"work_space", wire.MemoryCallerSceneWorkSpace, 0},
			{"dev_agent_handoff", wire.MemoryCallerSceneDevAgentHandoff, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
					return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{healthEntry}}}
				})
				h.retireFacts = CallerFacts{}
				c := NewWithSync(h, reader, WithCallerAuthority(h))
				ctx := WithMemoryPersonal(t.Context(), true)
				ctx = kbrel.WithCaller(ctx, kbrel.Caller{Known: true})
				ctx = connector.WithCallContext(ctx, connector.CallContext{CallerScene: tc.scene})
				matches, status := c.searchRecall(ctx, h.e, "sleep target", "", true)
				if status.failed() {
					t.Fatalf("search failed: %+v", status)
				}
				if len(matches) != tc.expect {
					t.Fatalf("%s: matches = %+v, want %d", tc.name, matches, tc.expect)
				}
			})
		}
	})
}

func TestSemanticMainFactsHealthPassThrough(t *testing.T) {
	h := newHost(t)
	healthFact := wire.MemoryEntry{
		ID: "health-checkup", Text: "annual sleep checkup", Domain: "health", OriginSpace: "health",
		Status: "active", Layer: "fact", SourceRef: "external:health-note",
	}
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{healthFact}}}
	})
	mainCtx := WithOwnerMain(WithMemoryPersonal(t.Context(), true), nil)
	if got := semanticMainFacts(mainCtx, nil, h.e, reader, "sleep checkup", true, extwire.MemoryTimeoutScopeMain); len(got.entries) != 1 {
		t.Fatalf("owner_main dropped extension-released health fact: %+v", got.entries)
	}
	sideCtx := WithMemoryPersonal(t.Context(), true)
	if got := semanticMainFacts(sideCtx, nil, h.e, reader, "sleep checkup", true, extwire.MemoryTimeoutScopeMain); len(got.entries) != 0 {
		t.Fatalf("ordinary side conversation leaked health fact: %+v", got.entries)
	}
}
