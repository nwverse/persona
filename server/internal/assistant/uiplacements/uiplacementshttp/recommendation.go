package uiplacementshttp

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const privateComposer assistantwire.UIPlacementRegionID = "core/composer.saved-prompts"

const (
	pinned = assistantwire.UIPlacementVisibilityPinned
	more   = assistantwire.UIPlacementVisibilityMore
	hidden = assistantwire.UIPlacementVisibilityHidden
)

// Re-exported catalog constants preserved for existing callers and tests.
const (
	ConversationHeader   = uiplacementscatalog.ConversationHeader
	ConversationTasks    = uiplacementscatalog.ConversationTasks
	CompactFocusPresetID = uiplacementscatalog.CompactFocusPresetID
)

const (
	conversationLocate        = uiplacementscatalog.ConversationLocate
	conversationOverview      = uiplacementscatalog.ConversationOverview
	conversationFiles         = uiplacementscatalog.ConversationFiles
	conversationNewChat       = uiplacementscatalog.ConversationNewChat
	conversationShare         = uiplacementscatalog.ConversationShare
	conversationFind          = uiplacementscatalog.ConversationFind
	conversationTopics        = uiplacementscatalog.ConversationTopics
	conversationTerminal      = uiplacementscatalog.ConversationTerminal
	messageFooter             = uiplacementscatalog.MessageFooter
	messageCopy               = uiplacementscatalog.MessageCopy
	messageFork               = uiplacementscatalog.MessageFork
	messageQuote              = uiplacementscatalog.MessageQuote
	messageEdit               = uiplacementscatalog.MessageEdit
	messageBackgroundActivity = uiplacementscatalog.MessageBackgroundActivity
	messageProcessBlocks      = uiplacementscatalog.MessageProcessBlocks
	mobileTabBar              = uiplacementscatalog.MobileTabBar
	phoneMessages             = uiplacementscatalog.PhoneMessages
)

func publicRecommendation() assistantwire.UIPlacementRecommendation {
	return uiplacementscatalog.PublicRecommendation()
}

func presentationRecommendation(public assistantwire.UIPlacementRecommendation, composerSlots bool) assistantwire.UIPlacementRecommendation {
	return uiplacementscatalog.BuildPresentationRecommendation(
		public,
		composerSlots,
		uiplacementsadapt.ComposerBaseline,
		uiplacementsadapt.CanonicalComposerSlots,
	)
}

func publicPresets() []assistantwire.UIPlacementPreset {
	return uiplacementscatalog.PublicPresets()
}

// UpgradeBaseline freezes the last known default for the migrated Web conversation action.
func UpgradeBaseline() []assistantwire.UIPlacementBucket {
	return uiplacementscatalog.UpgradeBaseline()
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
	// The assistant-private owner never advertises the hub-public preset catalog.
	return withDigest(assembleRecommendation([]assistantwire.UIPlacementBucket{{Scope: "global", RegionID: privateComposer, Entries: entries}})), nil
}

func recommendation(baseline []assistantwire.UIPlacementBucket, choices ...assistantwire.UIPlacementEntryChoices) assistantwire.UIPlacementRecommendation {
	rec := assembleRecommendation(baseline, choices...)
	rec.Presets = publicPresets()
	return withDigest(rec)
}

func assembleRecommendation(baseline []assistantwire.UIPlacementBucket, choices ...assistantwire.UIPlacementEntryChoices) assistantwire.UIPlacementRecommendation {
	return uiplacementscatalog.AssembleRecommendation(baseline, choices...)
}

func withDigest(rec assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	return uiplacementscatalog.WithDigest(rec)
}
