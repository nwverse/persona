package uiplacementscatalog

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestIOSPreAdoptionKeepsShippedVisibility locks the host-pre-adoption pattern used by the
// #45619 Apple registry gap pass: iOS recommendations start hidden, while the released
// pre_adoption mount keeps the control's shipped position until the owner chooses a layout.
func TestIOSPreAdoptionKeepsShippedVisibility(t *testing.T) {
	const menuRegion assistantwire.UIPlacementRegionID = "core/navigation.sidebar-conversation-menu"
	const detailRegion assistantwire.UIPlacementRegionID = "core/tasks.detail-toolbar"
	const listRegion assistantwire.UIPlacementRegionID = "core/tasks.list-toolbar"

	want := map[assistantwire.UIPlacementRegionID]map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{
		menuRegion: {
			"core/navigation.conversation-mark-read": more,
			"core/navigation.conversation-rename":    more,
			"core/navigation.conversation-compact":   more,
			"core/navigation.conversation-clear":     more,
			"core/navigation.conversation-new-main":  more,
			"core/navigation.conversation-archive":   more,
			"core/navigation.conversation-delete":    more,
		},
		detailRegion: {
			"core/tasks.edit":        more,
			"core/tasks.rename":      more,
			"core/tasks.link-agent":  more,
			"core/tasks.mark-seen":   more,
			"core/tasks.add-blocker": more,
		},
		listRegion: {
			"core/tasks.new-task":      pinned,
			"core/tasks.list-complete": more,
			"core/tasks.list-delete":   more,
			"core/tasks.list-open":     more,
		},
	}

	cat := PublicCatalog()
	for regionID, entries := range want {
		region, ok := cat.Region(regionID)
		if !ok {
			t.Fatalf("region %s missing", regionID)
		}
		byID := map[assistantwire.UIPlacementID]EntryDef{}
		for _, entry := range region.Entries() {
			byID[entry.ID()] = entry
		}
		for id, shipped := range entries {
			entry, ok := byID[id]
			if !ok {
				t.Fatalf("%s missing from %s", id, regionID)
			}
			for _, scope := range []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"} {
				se, supported := entry.Scope(scope)
				if !supported {
					t.Fatalf("%s not offered on %s", id, scope)
				}
				if se.Recommended().Visibility() != hidden {
					t.Fatalf("%s %s recommended = %q, want hidden", id, scope, se.Recommended().Visibility())
				}
				mount, ok := se.Released().Mount("pre_adoption")
				if !ok {
					t.Fatalf("%s %s has no pre_adoption mount", id, scope)
				}
				if mount.Visibility() != shipped {
					t.Fatalf("%s %s pre_adoption = %q, want %q", id, scope, mount.Visibility(), shipped)
				}
			}
		}
	}

	// iPad regular-only entries (Find in Chat / Context Details) must not be offered on iPhone compact.
	header, ok := cat.Region("core/conversation.header")
	if !ok {
		t.Fatal("conversation header region missing")
	}
	headerByID := map[assistantwire.UIPlacementID]EntryDef{}
	for _, entry := range header.Entries() {
		headerByID[entry.ID()] = entry
	}
	for _, id := range []assistantwire.UIPlacementID{
		"core/conversation.find", "core/conversation.context-details",
	} {
		entry := headerByID[id]
		if _, supported := entry.Scope("ios:compact"); supported {
			t.Fatalf("%s must not be offered on ios:compact", id)
		}
		se, supported := entry.Scope("ios:regular")
		if !supported {
			t.Fatalf("%s missing ios:regular", id)
		}
		if se.Recommended().Visibility() != hidden {
			t.Fatalf("%s ios:regular recommended = %q, want hidden", id, se.Recommended().Visibility())
		}
		mount, ok := se.Released().Mount("pre_adoption")
		if !ok || mount.Visibility() != more {
			t.Fatalf("%s ios:regular pre_adoption = %+v, want more", id, mount)
		}
	}

	// The Web declaration keeps its shipped recommendation for reused menu ids.
	menuRegionDef, _ := cat.Region(menuRegion)
	for _, entry := range menuRegionDef.Entries() {
		if !slices.Contains([]assistantwire.UIPlacementID{
			"core/navigation.conversation-mark-read", "core/navigation.conversation-delete",
		}, entry.ID()) {
			continue
		}
		se, ok := entry.Scope("web:regular")
		if !ok || se.Recommended().Visibility() != more {
			t.Fatalf("%s web:regular recommendation changed", entry.ID())
		}
	}
}
