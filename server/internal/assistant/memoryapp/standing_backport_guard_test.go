package memoryapp

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

func standingProtoEntry(id, domain, origin string, categories, tags []string) proto.AssistantEntry {
	return proto.AssistantEntry{
		ID:           proto.AssistantEntryID(id),
		Status:       "active",
		OriginSpace:  origin,
		Category:     categories,
		Tag:          tags,
		MemoryDomain: domain,
	}
}

func carriedByStandingSelection(e proto.AssistantEntry, scene Scene, space string, spaceKnown bool, outward bool) bool {
	scene = scene.WithMemoryVisibility(outward, false)
	f := NewAssembly(scene, RoleStanding, "").WithSource(space, spaceKnown, nil, true)
	info := sceneuse.InfoUse{Known: true}
	allow := func(sceneuse.InfoUse, sceneuse.Scene) sceneuse.UsageRule { return sceneuse.UsageAllow }
	return entryCarried(e, info, f, allow)
}

func TestStandingSelectionBlocksPrivateDomainsOutsidePrivateSpaces(t *testing.T) {
	general := standingProtoEntry("general-1", "general", "", nil, nil)
	work := standingProtoEntry("work-1", "work", "", nil, nil)
	explicitLife := standingProtoEntry("life-unmarked", "life", "", nil, nil)
	explicitHealth := standingProtoEntry("health-unmarked", "health", "", nil, nil)
	lifeTrack := standingProtoEntry("life-track", "", "", nil, []string{"track:life"})
	healthTrack := standingProtoEntry("health-track", "", "", nil, []string{"track:health"})
	portraitTrack := standingProtoEntry("portrait-track", "", "", nil, []string{"track:portrait"})
	healthOrigin := standingProtoEntry("health-origin", "", "health", nil, nil)
	healthCategory := standingProtoEntry("health-category", "", "", []string{"health"}, nil)

	normalScenes := []struct {
		name  string
		scene Scene
		space string
		known bool
	}{
		{"ordinary work space", NewScene("work", "work", nil, "track"), "work", true},
		{"main without a space", NewScene("", "", nil, ""), "", true},
		{"ordinary channel topic", NewScene("", "", nil, ""), "", true},
	}
	for _, tc := range normalScenes {
		t.Run(tc.name, func(t *testing.T) {
			for _, e := range []proto.AssistantEntry{general, work} {
				if !carriedByStandingSelection(e, tc.scene, tc.space, tc.known, false) {
					t.Fatalf("general/work standing entry %q was dropped", e.ID)
				}
			}
			for _, e := range []proto.AssistantEntry{explicitLife, explicitHealth, lifeTrack, healthTrack, portraitTrack, healthOrigin, healthCategory} {
				if carriedByStandingSelection(e, tc.scene, tc.space, tc.known, false) {
					t.Fatalf("private standing entry %q leaked into %s", e.ID, tc.name)
				}
			}
		})
	}

	lifeSpace := NewScene("life", "life", nil, "track")
	if !carriedByStandingSelection(explicitLife, lifeSpace, "life", true, false) {
		t.Fatal("a verified life private space should keep its existing life standing policy")
	}
	healthSpace := NewScene("health", "health", nil, "track")
	if !carriedByStandingSelection(explicitHealth, healthSpace, "health", true, false) {
		t.Fatal("a verified health private space should keep its existing health standing policy")
	}
	if carriedByStandingSelection(explicitHealth, NewScene("health", "work", nil, "track"), "health", true, false) {
		t.Fatal("a health slug with a work domain must not act as a private space")
	}
	if carriedByStandingSelection(explicitLife, lifeSpace, "life", false, false) {
		t.Fatal("an unverified space must not act as a private space")
	}
	if carriedByStandingSelection(general, NewScene("", "", nil, ""), "", true, true) {
		t.Fatal("outward, visitor, guest, inbox and extension scenes must receive no standing entries")
	}
}

func TestMemoryDomainIsCarriedFromWireIntoSelection(t *testing.T) {
	e, ok, _ := FromWire(wire.MemoryEntry{
		ID:       "explicit-domain",
		Status:   "active",
		Standing: true,
		Domain:   "life",
		Text:     "private synthetic rule",
	})
	if !ok {
		t.Fatal("expected a valid memory entry")
	}
	ae := e.Assistant("en")
	if ae.MemoryDomain != "life" {
		t.Fatalf("MemoryDomain = %q, want life", ae.MemoryDomain)
	}
	if ae.OriginSpace != "" || len(ae.Category) != 0 {
		t.Fatalf("test fixture must stay unmarked: origin=%q categories=%v", ae.OriginSpace, ae.Category)
	}
	if carriedByStandingSelection(ae, NewScene("work", "work", nil, "track"), "work", true, false) {
		t.Fatal("structured life domain leaked despite empty origin and categories")
	}
}

func TestStandingScopeKeyIncludesEveryVisibilityDimension(t *testing.T) {
	scene := NewScene("work", "work", []string{"alpha"}, "track")
	base := scene.StandingScopeKey("leader", "English", true, true)
	if base == "" {
		t.Fatal("verified owner leader scope must have a key")
	}
	tests := []struct {
		name string
		key  string
	}{
		{"role", scene.StandingScopeKey("main", "English", true, true)},
		{"space", NewScene("other", "work", []string{"alpha"}, "track").StandingScopeKey("leader", "English", true, true)},
		{"domain", NewScene("work", "general", []string{"alpha"}, "track").StandingScopeKey("leader", "English", true, true)},
		{"assembly", NewScene("work", "work", []string{"alpha"}, "space").StandingScopeKey("leader", "English", true, true)},
		{"projects", NewScene("work", "work", []string{"beta"}, "track").StandingScopeKey("leader", "English", true, true)},
		{"task context", scene.ForTask().StandingScopeKey("leader", "English", true, true)},
		{"language", scene.StandingScopeKey("leader", "日本語", true, true)},
		{"check", scene.StandingScopeKey("leader", "English", true, false)},
	}
	for _, tc := range tests {
		if tc.key == "" {
			t.Fatalf("%s variant unexpectedly returned an empty key", tc.name)
		}
		if tc.key == base {
			t.Fatalf("%s did not participate in StandingScopeKey: %q", tc.name, base)
		}
	}
	if got := scene.StandingScopeKey("", "English", true, true); got == "" {
		t.Fatal("an empty role is a distinct, allowed scope dimension")
	}
}
