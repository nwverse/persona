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

const (
	messageFooter assistantwire.UIPlacementRegionID = "core/message.footer"
	mobileTabBar  assistantwire.UIPlacementRegionID = "core/navigation.mobile-tab-bar"
	messageCopy   assistantwire.UIPlacementID       = "core/message.copy"
	messageFork   assistantwire.UIPlacementID       = "core/message.fork"
	messageQuote  assistantwire.UIPlacementID       = "core/message.quote"
	messageEdit   assistantwire.UIPlacementID       = "core/message.edit"
	phoneMessages assistantwire.UIPlacementID       = "core/navigation.phone-messages"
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
	// HarmonyOS and iOS offer these shortcuts in their long-press menus.
	messageMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: messageCopy, Visibility: more},
		{ID: messageFork, Visibility: more},
		{ID: messageQuote, Visibility: more},
		{ID: messageEdit, Visibility: more},
	}

	// Web entries reuse the Interface Layout registry IDs and preserve the order of existing entries.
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
				// Web places this menu entry alongside its independent terminal switch.
				hostedPlacement(conversationTerminal, more, "web", "android", "ios", "macos"),
				web("core/conversation.compact", more),
				web("core/conversation.clear", more),
				web("core/conversation.new-main", more),
				web("core/conversation.pin", more),
				web("core/conversation.mute", more),
				web("core/conversation.git", more),
				web("core/conversation.review-changes", more),
				web("core/conversation.copy-session-id", more),
				web("core/conversation.delete", more),
			},
		},
		{
			Scope: "global", RegionID: messageFooter,
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement(messageCopy, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement(messageFork, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement(messageQuote, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.translate", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/message.turn-usage", pinned, "web", "android", "harmony", "ios"),
				web("core/message.pin", more),
				hostedPlacement("core/message.forward", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.share-image", more, "web", "android", "ios"),
				hostedPlacement("core/message.star", more, "web", "android", "harmony", "ios"),
				web("core/message.save-as-prompt", more),
				hostedPlacement(messageEdit, pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.select-text", more, "web", "android", "harmony", "ios"),
				web("core/message.scroll-to-top", pinned),
				hostedPlacement("core/message.use-as-context", more, "web", "android", "harmony"),
				hostedPlacement("core/message.rewind-conversation", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.rewind-code", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/message.delete", more, "web", "android", "ios"),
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
				hostedPlacement("core/composer.open-attachments", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/composer.model", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("module/voice/dictation", pinned, "web", "android", "harmony", "ios"),
				web("core/composer.context-meter", pinned),
				hostedPlacement("core/composer.expand", pinned, "android", "harmony", "ios"),
				hostedPlacement("core/composer.attach-local", more, "web", "android", "harmony", "ios"),
				web("core/composer.attach-plan", more),
				hostedPlacement("core/composer.reference-file", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/composer.reference-session", more, "web", "android", "harmony", "ios"),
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
			Scope: "global", RegionID: "core/navigation.sidebar-conversation-menu",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.conversation-group", more),
				web("core/navigation.conversation-mark-read", more),
				web("core/navigation.conversation-compact", more),
				web("core/navigation.conversation-clear", more),
				web("core/navigation.conversation-new-main", more),
				web("core/navigation.conversation-move-direction", more),
				web("core/navigation.conversation-rename", more),
				web("core/navigation.conversation-archive", more),
				web("core/navigation.conversation-copy-id", more),
				web("core/navigation.conversation-delete", more),
			},
		},
		{
			Scope: "global", RegionID: mobileTabBar, Limit: new(4),
			Entries: []assistantwire.UIPlacementEntry{
				web(phoneMessages, hidden),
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
		{Scope: "harmony:compact", RegionID: messageFooter, Entries: messageMenuDefaults},
		{Scope: "harmony:regular", RegionID: messageFooter, Entries: messageMenuDefaults},
		{Scope: "ios:compact", RegionID: messageFooter, Entries: messageMenuDefaults},
		{Scope: "ios:regular", RegionID: messageFooter, Entries: messageMenuDefaults},
		{
			Scope: "ios:compact", RegionID: mobileTabBar,
			Entries: []assistantwire.UIPlacementEntry{hostedPlacement(phoneMessages, hidden, "ios")},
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
