package memorybridge

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestBriefCallerRoleProjectsTiersAndHealth(t *testing.T) {
	healthSpace := wire.MemoryTensionBriefAnalogy{
		FrameID: "owner-health-space", OriginSpace: "health", OriginDomain: "health",
		MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"},
	}
	healthSpaceEmptyDomain := wire.MemoryTensionBriefAnalogy{
		FrameID: "owner-health-empty-dom", OriginSpace: "health", OriginDomain: "",
		MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"},
	}
	unknownDomainOnHealthSpace := wire.MemoryTensionBriefAnalogy{
		FrameID: "health-unknown-dom", OriginSpace: "health", OriginDomain: "medical",
		MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"},
	}
	hiddenSpaceHealth := wire.MemoryTensionBriefAnalogy{
		FrameID: "hidden-health", OriginSpace: "hidden", OriginDomain: "health",
		MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"},
	}
	for _, role := range []string{"main", "leader"} {
		t.Run(role, func(t *testing.T) {
			mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
				Mode: "on", Status: wire.MemoryTensionBriefStatusOk,
				Analogies: []wire.MemoryTensionBriefAnalogy{
					unknownDomainOnHealthSpace,
					hiddenSpaceHealth,
					healthSpace,
					healthSpaceEmptyDomain,
				},
			}}
			// Match production assistant.extensionHides where "health" and "hidden" are hidden from extension readers.
			svc := newTestService(mem, newFakeReceipts(), WithSpaceHidden(func(_ context.Context, space string) bool {
				return space == "health" || space == "hidden"
			}))
			caller := NewCaller(role, []string{"proj-a"}, []string{"life", "health"})
			grant, err := AuthorizeRead(nil, "", "general", "conv-"+role, true, true, false, false, false, caller)
			if err != nil {
				t.Fatal(err)
			}
			result, status, err := svc.Brief(context.Background(), grant, "Should we keep this release scope?")
			if err != nil || status != BriefOK || len(result.Analogies) != 2 ||
				result.Analogies[0].FrameID != "owner-health-space" || result.Analogies[1].FrameID != "owner-health-empty-dom" {
				t.Fatalf("Brief status=%q err=%v analogies=%+v", status, err, result.Analogies)
			}
			if len(mem.briefParams) != 1 {
				t.Fatalf("brief calls = %d", len(mem.briefParams))
			}
			p := mem.briefParams[0]
			wantScene := wire.MemoryCallerSceneOwnerMain
			if role == "leader" {
				wantScene = wire.MemoryCallerSceneOwnerLeader
			}
			if p.CallerScene != wantScene || len(p.Projects) != 1 || p.Projects[0] != "proj-a" || len(p.AuthorizedTiers) != 0 {
				t.Fatalf("brief params = %+v (want empty AuthorizedTiers for non-third-party scene)", p)
			}
		})
	}

	t.Run("third_party_ext_retains_explicit_tiers", func(t *testing.T) {
		mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
			Mode: "on", Status: wire.MemoryTensionBriefStatusOk,
			Analogies: []wire.MemoryTensionBriefAnalogy{healthSpace},
		}}
		svc := newTestService(mem, newFakeReceipts())
		grant := SpaceGrant{
			space:           "",
			domain:          "general",
			conversationID:  "conv-ext",
			callerScene:     wire.MemoryCallerSceneThirdPartyExt,
			projects:        []string{"proj-a"},
			authorizedTiers: []string{"life", "health", "invalid", "health"},
			valid:           true,
		}
		result, status, err := svc.Brief(context.Background(), grant, "Should we keep this release scope?")
		if err != nil || status != BriefOK || len(result.Analogies) != 0 {
			t.Fatalf("third_party_ext unexpectedly bypassed owner health check: status=%q err=%v %+v", status, err, result.Analogies)
		}
		p := mem.briefParams[0]
		if p.CallerScene != wire.MemoryCallerSceneThirdPartyExt || len(p.AuthorizedTiers) != 2 ||
			p.AuthorizedTiers[0] != "life" || p.AuthorizedTiers[1] != "health" {
			t.Fatalf("third_party_ext brief params = %+v", p)
		}
	})

	t.Run("worker", func(t *testing.T) {
		mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
			Mode: "on", Status: wire.MemoryTensionBriefStatusOk,
			Analogies: []wire.MemoryTensionBriefAnalogy{healthSpace},
		}}
		svc := newTestService(mem, newFakeReceipts())
		caller := NewCaller("worker", []string{"proj-a"}, nil)
		grant, err := AuthorizeRead(nil, "", "general", "conv-worker", true, true, false, false, false, caller)
		if err != nil {
			t.Fatal(err)
		}
		if grant.ownerPrivate {
			t.Fatal("worker grant became owner-private")
		}
		result, status, err := svc.Brief(context.Background(), grant, "Should we keep this release scope?")
		if err != nil || status != BriefOK || len(result.Analogies) != 0 {
			t.Fatalf("worker health analogy leaked: status=%q err=%v %+v", status, err, result.Analogies)
		}
		p := mem.briefParams[0]
		if p.CallerScene != wire.MemoryCallerSceneDevAgentHandoff || p.IsOwnerPrivateSpace {
			t.Fatalf("worker params = %+v", p)
		}
	})
}

func TestAuthorizeReadCallerRoleFailsClosed(t *testing.T) {
	cases := []struct {
		role, space string
		outward     bool
		want        wire.MemoryCallerScene
		private     bool
	}{
		{role: "main", want: wire.MemoryCallerSceneOwnerMain, private: true},
		{role: "leader", want: wire.MemoryCallerSceneOwnerLeader, private: true},
		{role: "worker", want: wire.MemoryCallerSceneDevAgentHandoff},
		{role: "side", want: wire.MemoryCallerSceneWorkSpace},
		{role: "background", want: wire.MemoryCallerSceneWorkSpace},
		{role: "worker", outward: true, want: wire.MemoryCallerSceneOutward},
		{role: "leader", space: "team-a", want: wire.MemoryCallerSceneWorkSpace},
	}
	for _, tc := range cases {
		grant, err := AuthorizeRead(nil, tc.space, "general", "conv-role", true, true, false, false, tc.outward, NewCaller(tc.role, nil, nil))
		if err != nil {
			t.Fatalf("%s/%s: %v", tc.role, tc.space, err)
		}
		if grant.callerScene != tc.want || grant.ownerPrivate != tc.private {
			t.Fatalf("%s/%s outward=%v: scene=%q private=%v, want %q %v",
				tc.role, tc.space, tc.outward, grant.callerScene, grant.ownerPrivate, tc.want, tc.private)
		}
	}
}
