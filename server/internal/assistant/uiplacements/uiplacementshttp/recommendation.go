package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ConversationHeader carries the registered optional conversation actions.
const ConversationHeader assistantwire.UIPlacementRegionID = "core/conversation.header"

// ConversationTasks is the stable ID shared with the Web header.
const ConversationTasks assistantwire.UIPlacementID = "core/conversation.tasks"

const (
	conversationLocate   assistantwire.UIPlacementID = "core/conversation.locate-in-sidebar"
	conversationOverview assistantwire.UIPlacementID = "core/conversation.session-overview"
	conversationFiles    assistantwire.UIPlacementID = "core/conversation.files"
	conversationNewChat  assistantwire.UIPlacementID = "core/conversation.new-chat"
	conversationShare    assistantwire.UIPlacementID = "core/conversation.share"
	conversationFind     assistantwire.UIPlacementID = "core/conversation.find"
	conversationTopics   assistantwire.UIPlacementID = "core/conversation.topics"
	conversationTerminal assistantwire.UIPlacementID = "core/conversation.terminal"
)

const privateComposer assistantwire.UIPlacementRegionID = "core/composer.saved-prompts"

func publicRecommendation() assistantwire.UIPlacementRecommendation {
	const (
		pinned = assistantwire.UIPlacementVisibilityPinned
		more   = assistantwire.UIPlacementVisibilityMore
		hidden = assistantwire.UIPlacementVisibilityHidden
	)
	web := func(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementEntry {
		return hostedPlacement(id, visibility, "web")
	}

	// The editable Web entries follow the Interface Layout catalog's IDs and order.
	// The conversation header also includes actions with existing native entry points.
	return recommendation([]assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: ConversationHeader, Limit: new(4),
			Entries: []assistantwire.UIPlacementEntry{
				web(ConversationTasks, pinned),
				web(conversationLocate, pinned),
				hostedPlacement(conversationOverview, pinned, "web", "android", "ios"),
				hostedPlacement(conversationFiles, pinned, "web", "android", "ios"),
				hostedPlacement(conversationNewChat, pinned, "web", "android", "harmony"),
				hostedPlacement(conversationShare, more, "web", "android", "harmony", "ios"),
				hostedPlacement(conversationFind, more, "web", "android"),
				hostedPlacement("core/conversation.knowledge", more, "web", "android", "ios"),
				hostedPlacement("core/conversation.ask-on-side", more, "web", "harmony"),
				hostedPlacement("core/conversation.rename", more, "web", "android", "ios"),
				hostedPlacement("core/conversation.export", more, "web", "harmony"),
				web("core/conversation.archive", more),
				hostedPlacement(conversationTopics, more, "android", "harmony"),
				hostedPlacement(conversationTerminal, more, "android", "ios", "macos"),
			},
		},
		{
			Scope: "global", RegionID: "core/message.footer",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/message.copy", pinned),
				web("core/message.fork", pinned),
				web("core/message.quote", pinned),
				web("core/message.translate", pinned),
				web("core/message.turn-usage", pinned),
				web("core/message.pin", more),
				web("core/message.forward", more),
				web("core/message.share-image", more),
				web("core/message.star", more),
				web("core/message.save-as-prompt", more),
			},
		},
		{
			Scope: "global", RegionID: "core/message.selection-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/message.selection-copy", pinned),
				web("core/message.selection-share", pinned),
				web("core/message.selection-translate", pinned),
				web("core/message.selection-ask-on-side", pinned),
				web("core/message.selection-add-image", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/composer.actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/composer.open-attachments", pinned),
				web("core/composer.model", pinned),
				web("module/voice/dictation", pinned),
				web("core/composer.context-meter", pinned),
				web("core/composer.attach-local", more),
				web("core/composer.attach-plan", more),
				web("core/composer.reference-file", more),
				web("core/composer.reference-session", more),
				web("core/composer.reference-skill", more),
			},
		},
		{
			Scope: "global", RegionID: "core/files.preview-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/files.view-mode", pinned),
				web("core/files.edit", pinned),
				web("core/files.review-comments", pinned),
				web("core/files.publish-review", more),
				web("core/files.preview-reload", more),
				web("core/files.preview-history", more),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-header",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.search-chats", pinned),
				web("core/navigation.open-split", pinned),
				web("core/navigation.theme", pinned),
				web("core/navigation.fullscreen", hidden),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-conversations", Limit: new(5),
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.conversation-display", pinned),
				web("core/navigation.conversation-create", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.mobile-tab-bar", Limit: new(4),
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.phone-messages", hidden),
				web("core/navigation.phone-external-chats", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/inbox.list-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/inbox.filters", pinned),
				web("core/inbox.search", pinned),
				web("core/inbox.folders", pinned),
				web("core/inbox.source-scopes", pinned),
			},
		},
		{
			Scope: "compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: ConversationTasks, Visibility: more},
				{ID: conversationLocate, Visibility: more},
				{ID: conversationOverview, Visibility: more},
				{ID: conversationFiles, Visibility: more},
				{ID: conversationNewChat, Visibility: more},
			},
		},
		{
			Scope: "android:compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationNewChat, Visibility: pinned},
				{ID: conversationTopics, Visibility: pinned},
			},
		},
		{
			Scope: "android:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationOverview, Visibility: more},
				{ID: conversationFiles, Visibility: more},
				{ID: conversationTopics, Visibility: pinned},
			},
		},
		{
			Scope: "harmony:compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement(conversationFiles, more, "harmony"),
				{ID: conversationNewChat, Visibility: pinned},
				hostedPlacement(conversationTerminal, more, "harmony"),
			},
		},
		{
			Scope: "ios:compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationOverview, Visibility: pinned},
				hostedPlacement(conversationNewChat, pinned, "ios"),
			},
		},
		{
			Scope: "ios:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: conversationFiles, Visibility: more},
				{ID: conversationShare, Visibility: pinned},
			},
		},
		{
			Scope: "macos:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{{ID: conversationTerminal, Visibility: pinned}},
		},
	})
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
		entries[i] = assistantwire.UIPlacementEntry{
			ID:         assistantwire.UIPlacementID("saved-prompt/fill_draft/" + id),
			Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
			Visibility: assistantwire.UIPlacementVisibilityMore,
		}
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
