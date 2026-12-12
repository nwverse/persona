package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const privateComposer assistantwire.UIPlacementRegionID = "core/composer.saved-prompts"

const (
	pinned = assistantwire.UIPlacementVisibilityPinned
	more   = assistantwire.UIPlacementVisibilityMore
	hidden = assistantwire.UIPlacementVisibilityHidden
)

func publicRecommendation() assistantwire.UIPlacementRecommendation {
	// Keep existing placement IDs and their relative order.
	return recommendation(slices.Concat(
		globalChatBuckets(),
		globalFilePreviewBuckets(),
		globalNavigationBuckets(),
		globalInboxListBuckets(),
		globalAgentBuckets(),
		globalWorkspaceBuckets(),
		globalSecondaryPageBuckets(),
		globalLinkPreviewBuckets(),

		compactHeaderDefaults(),
		// The Agents directory and Inbox detail move these buttons into menus at phone widths.
		webCompactAgentDefaults(),
		webCompactInboxDefaults(),

		// Native windows share these deviations from the global defaults.
		nativeFilePreviewDefaults(),
		nativeAgentDefaults(),
		nativeWorkspaceDefaults(),
		nativeSecondaryPageDefaults(),
		nativeLinkPreviewDefaults(),
		nativeChatDefaults(),
		nativeNavigationDefaults(),
	))
}

func web(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementEntry {
	return hostedPlacement(id, visibility, "web")
}

func hostedPlacement(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility, hosts ...string) assistantwire.UIPlacementEntry {
	return assistantwire.UIPlacementEntry{ID: id, Visibility: visibility, Binding: &assistantwire.UIPlacementBinding{Hosts: hosts}}
}

func privateRecommendation(ctx context.Context, store Store) (assistantwire.UIPlacementRecommendation, error) {
	ids, err := saved.PromptIDs(ctx, store)
	if err != nil {
		return assistantwire.UIPlacementRecommendation{}, err
	}
	entries := make([]assistantwire.UIPlacementEntry, len(ids))
	for i, id := range ids {
		// The namespace gives the composer one fixed action for the referenced prompt.
		entries[i] = hostedPlacement(assistantwire.UIPlacementID("saved-prompt/fill_draft/"+id),
			assistantwire.UIPlacementVisibilityMore, "web", "android", "harmony", "ios", "macos")
	}
	return recommendation([]assistantwire.UIPlacementBucket{{Scope: "global", RegionID: privateComposer, Entries: entries}}), nil
}

func recommendation(baseline []assistantwire.UIPlacementBucket) assistantwire.UIPlacementRecommendation {
	rec := assistantwire.UIPlacementRecommendation{Baseline: baseline}
	encoded, _ := json.Marshal(rec)
	digest := sha256.Sum256(encoded)
	rec.Digest = hex.EncodeToString(digest[:])
	return rec
}
