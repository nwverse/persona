package memoryapp

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUnsetSpaceDomainIsNotTreatedAsWork(t *testing.T) {
	entry, ok, _ := FromWire(wire.MemoryEntry{
		ID: "unscoped-entry", Text: "release checklist", Status: "active", Layer: "fact",
		SpeakerVerified: wire.MemorySpeakerVerifiedFalse,
	})
	if !ok {
		t.Fatal("invalid synthetic entry")
	}
	otherSpace, ok, _ := FromWire(wire.MemoryEntry{
		ID: "other-space-entry", Text: "team-b note", OriginSpace: "team-b", Status: "active", Layer: "fact",
		SpeakerVerified: wire.MemorySpeakerVerifiedFalse,
	})
	if !ok {
		t.Fatal("invalid cross-space entry")
	}
	sameSpace, ok, _ := FromWire(wire.MemoryEntry{
		ID: "same-space-entry", Text: "team-a note", OriginSpace: "team-a", Status: "active", Layer: "fact",
		SpeakerVerified: wire.MemorySpeakerVerifiedFalse,
	})
	if !ok {
		t.Fatal("invalid same-space entry")
	}
	for _, asm := range []string{"", "track"} {
		unset := NewScene("team-a", "", nil, asm).WithCallerScene(wire.MemoryCallerSceneWorkSpace)
		if !unset.Includes(entry) {
			t.Fatalf("asm=%q: unset space domain blocked an unscoped entry", asm)
		}
		if !unset.Includes(sameSpace) {
			t.Fatalf("asm=%q: unset space domain blocked its own space entry", asm)
		}
		if unset.Includes(otherSpace) {
			t.Fatalf("asm=%q: unset space domain leaked an undomain entry from team-b", asm)
		}
		if unset.Includes(Entry{record: wire.MemoryEntry{Domain: "life", Status: "active"}}) {
			t.Fatalf("asm=%q: unset space domain leaked a life entry", asm)
		}
		if unset.Includes(Entry{record: wire.MemoryEntry{Domain: "health", OriginSpace: "health", Status: "active"}}) {
			t.Fatalf("asm=%q: unset space domain leaked a health entry", asm)
		}
		if !unset.Narrow("", nil, "") {
			t.Fatalf("asm=%q: unset space domain refused tool narrowing", asm)
		}
	}
	explicitWork := NewScene("team-work", "work", nil, "track").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	if explicitWork.Includes(entry) {
		t.Fatal("explicit work domain no longer blocks an undomain legacy entry")
	}
	if explicitWork.Includes(otherSpace) {
		t.Fatal("explicit work domain leaked an undomain entry from team-b")
	}
}

func TestSelectEntitiesPreservesOwnerHealthWithoutLeakingOtherScenes(t *testing.T) {
	healthEntry, ok, _ := FromWire(wire.MemoryEntry{
		ID: "health-fact", Text: "annual sleep checkup", Domain: "health", OriginSpace: "health",
		Status: "active", Layer: "fact", SpeakerVerified: wire.MemorySpeakerVerifiedFalse,
	})
	if !ok {
		t.Fatal("invalid health entry")
	}
	healthEntry = healthEntry.AtSource("memory-ext", true, true)
	financeEntry, ok, _ := FromWire(wire.MemoryEntry{
		ID: "finance-fact", Text: "tax filing note", Categories: []string{"finance"},
		Status: "active", Layer: "fact", SpeakerVerified: wire.MemorySpeakerVerifiedFalse,
	})
	if !ok {
		t.Fatal("invalid finance entry")
	}
	financeEntry = financeEntry.AtSource("memory-ext", true, true)

	infoFn := func(e proto.AssistantEntry) sceneuse.InfoUse {
		return ExtensionInfoUse(e, true, func(space string) ([]string, bool) {
			if space == "health" {
				return []string{"health"}, true
			}
			return nil, true
		}, func(c []string) ([]string, bool) { return c, true })
	}
	ruleFn := func(info sceneuse.InfoUse, sc sceneuse.Scene) sceneuse.UsageRule {
		return sceneuse.BaseUsage(info, sc, sceneuse.Grant{})
	}
	for _, sc := range []wire.MemoryCallerScene{wire.MemoryCallerSceneOwnerMain, wire.MemoryCallerSceneOwnerLeader} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		got := SelectEntities([]Entry{healthEntry, financeEntry}, NewAssembly(scene, RoleRecall, "").WithSource("", true, nil, true), infoFn, ruleFn)
		if len(got) != 1 || got[0].ID() != "health-fact" {
			t.Fatalf("SelectEntities(%q) = %+v, want only health-fact", sc, got)
		}
		if !healthEntry.AutoFactInScene(sc, "", sc == wire.MemoryCallerSceneOwnerMain) {
			t.Fatalf("AutoFactInScene(%q) rejected extension-released health fact", sc)
		}
	}
	for _, sc := range []wire.MemoryCallerScene{
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneThirdPartyExt,
	} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		got := SelectEntities([]Entry{healthEntry}, NewAssembly(scene, RoleRecall, "").WithSource("", true, nil, true), infoFn, ruleFn)
		if len(got) != 0 {
			t.Fatalf("SelectEntities(%q) leaked health entry: %+v", sc, got)
		}
		if healthEntry.AutoFactInScene(sc, "", false) || healthEntry.SearchableInScene(sc, "", nil) {
			t.Fatalf("scene %q admitted health entry", sc)
		}
	}
}
