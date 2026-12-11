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
				web("core/files.preview-port", pinned),
				web("core/files.archive-entry-download", pinned),
				web("core/files.archive-filter", pinned),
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
				web("core/inbox.history", pinned),
				web("core/inbox.history-refresh", pinned),
				web("core/inbox.selection-actions", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.directory-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/agents.directory-search", pinned),
				web("core/agents.directory-filters", pinned),
				web("core/agents.directory-grouping", pinned),
				web("core/agents.directory-sort", pinned),
				web("core/agents.directory-style", more),
				web("core/agents.directory-new-agent", pinned),
				web("core/agents.directory-new-terminal", more),
				web("core/agents.directory-shell", more),
				web("core/agents.directory-terminal-history", pinned),
				web("core/agents.directory-new-in-group", pinned),
				web("core/agents.directory-group-actions", more),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.row-menu",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/agents.row-seen", more),
				web("core/agents.row-attach", more),
				web("core/agents.row-open-spatial", more),
				web("core/agents.row-open-split", more),
				web("core/agents.row-pin", more),
				web("core/agents.row-rename", more),
				web("core/agents.row-mute", more),
				web("core/agents.row-hand-off", more),
				web("core/agents.row-link-todo", more),
				web("core/agents.row-unlink-todo", more),
				web("core/agents.row-move-direction", more),
				web("core/agents.row-copy-folder", more),
				web("core/agents.row-copy-resume", more),
				web("core/agents.row-archive", more),
				web("core/agents.row-close", more),
				web("core/agents.row-delete", more),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.worktree-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/agents.worktree-open", more),
				web("core/agents.worktree-new-agent", more),
				web("core/agents.worktree-new-child", more),
				web("core/agents.worktree-rename", more),
				web("core/agents.worktree-copy-name", more),
				web("core/agents.worktree-copy-path", more),
				web("core/agents.worktree-parent", more),
				web("core/agents.worktree-close", more),
				web("core/agents.worktree-delete", more),
				web("core/agents.worktree-close-space", more),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.history-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/agents.history-filter", pinned),
				web("core/agents.history-resume", pinned),
				web("core/agents.history-refresh", pinned),
				web("core/agents.history-restore", pinned),
				web("core/agents.history-compare-runs", more),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.workspace-board-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/agents.board-select", pinned),
				web("core/agents.board-move", more),
				web("core/agents.board-pin", more),
				web("core/agents.board-rename", more),
				web("core/agents.board-reorder", more),
			},
		},
		{
			Scope: "global", RegionID: "core/files.browser-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/files.tree", more),
				web("core/files.hidden-files", more),
				web("core/files.new-folder", more),
				web("core/files.new-text", more),
				web("core/files.upload", pinned),
				web("core/files.open", more),
				web("core/files.download", more),
				web("core/files.rename", more),
				web("core/files.move", more),
				web("core/files.copy-to", more),
				web("core/files.copy-path", pinned),
				web("core/files.delete", more),
			},
		},
		{
			Scope: "global", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/files.workspace-browser", pinned),
				web("core/files.workspace-git", pinned),
				web("core/files.workspace-changes", pinned),
				web("core/files.workspace-review", pinned),
				web("core/files.git-refresh", pinned),
				web("core/files.git-history", pinned),
				web("core/files.diff-scope", pinned),
				web("core/files.diff-view", pinned),
				web("core/files.review-commit", pinned),
				web("core/files.worktree-menu", more),
			},
		},
		{
			Scope: "global", RegionID: "core/terminal.history-and-pane-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/terminal.new", pinned),
				web("core/terminal.history", pinned),
				web("core/terminal.rename-tab", more),
				web("core/terminal.close-tab", more),
				web("core/terminal.shortcuts", pinned),
				web("core/terminal.wrap", more),
				web("core/terminal.files", more),
				web("core/terminal.settings", more),
				web("core/terminal.reconnect", more),
				web("core/terminal.pane-actions", more),
			},
		},
		{
			Scope: "global", RegionID: "core/inbox.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/inbox.link-task", pinned),
				web("core/inbox.create-todo", pinned),
				web("core/inbox.open-source", more),
				web("core/inbox.hand-off", more),
				web("core/inbox.detail-status", pinned),
				web("core/inbox.reply-quote", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/overview.header",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/overview.follow-all", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/tasks.board-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/tasks.board-find", pinned),
				web("core/tasks.open-detail", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/tasks.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/tasks.done-check", more),
				web("core/tasks.quiet", more),
				web("core/tasks.refresh", more),
				web("core/tasks.delete", more),
				web("core/tasks.open-deliverables", pinned),
				web("core/tasks.handoff", pinned),
				web("core/tasks.watch-info", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/schedules.automation-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/schedules.new-routine", pinned),
				web("core/schedules.run-routine", more),
				web("core/schedules.skip-next", more),
				web("core/schedules.edit-routine", more),
				web("core/schedules.delete-routine", more),
				web("core/schedules.remove-watch", pinned),
				web("core/schedules.refresh-subscriptions", pinned),
				web("core/schedules.filter-sources", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/devices.actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/devices.view-mode", pinned),
				web("core/devices.load-definition", pinned),
				web("core/devices.add-computer", pinned),
				web("core/devices.copy-setup", pinned),
				web("core/devices.share-setup", pinned),
				web("core/devices.connection-details", pinned),
				web("core/devices.paired-devices", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/projects.spaces-actions",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/projects.space-history", pinned),
				web("core/projects.space-new-chat", pinned),
				web("core/projects.space-refresh", pinned),
				web("core/projects.space-pin", more),
				web("core/projects.space-mute", more),
				web("core/projects.space-edit-readme", more),
				web("core/projects.space-archive", more),
				web("core/projects.space-link-todo", pinned),
				web("core/projects.space-unlink-todo", more),
			},
		},
		{
			Scope: "global", RegionID: "core/messages.workspace-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/messages.pin", pinned),
				web("core/messages.refresh", pinned),
				web("core/messages.new-collaboration", pinned),
				web("core/messages.settings", pinned),
				web("core/messages.collaboration-mentions", pinned),
				web("core/messages.collaboration-quarantine", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/web-and-document-preview.toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/web-and-document-preview.copy-link", more),
				web("core/web-and-document-preview.open-tab", pinned),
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
		// The Agents directory and Inbox detail move these buttons into menus at phone widths.
		{
			Scope: "web:compact", RegionID: "core/agents.directory-actions",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/agents.directory-new-agent", Visibility: more},
			},
		},
		{
			Scope: "web:compact", RegionID: "core/inbox.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/inbox.link-task", Visibility: more},
				{ID: "core/inbox.create-todo", Visibility: more},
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
