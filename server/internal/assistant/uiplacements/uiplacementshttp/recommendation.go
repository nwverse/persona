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

	// Native windows share these deviations from the global defaults.
	androidPreviewDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.view-mode", Visibility: more},
	}
	iosPreviewDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.view-mode", Visibility: more},
		{ID: "core/files.edit", Visibility: more},
		{ID: "core/files.archive-entry-download", Visibility: more},
	}
	androidDirectoryDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/agents.directory-search", Visibility: more},
		{ID: "core/agents.directory-sort", Visibility: more},
		{ID: "core/agents.directory-terminal-history", Visibility: more},
	}
	iosDirectoryDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/agents.directory-search", Visibility: hidden},
		{ID: "core/agents.directory-grouping", Visibility: more},
		{ID: "core/agents.directory-sort", Visibility: more},
	}
	fileBrowserMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.upload", Visibility: more},
		{ID: "core/files.copy-path", Visibility: more},
	}
	androidFileBrowserDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.copy-path", Visibility: more},
	}
	iosWorkspaceMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/files.workspace-browser", Visibility: more},
		{ID: "core/files.workspace-git", Visibility: more},
	}
	harmonyTerminalDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/terminal.rename-tab", Visibility: pinned},
		{ID: "core/terminal.close-tab", Visibility: pinned},
	}
	iosTerminalDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/terminal.wrap", Visibility: pinned},
		{ID: "core/terminal.settings", Visibility: pinned},
		{ID: "core/terminal.reconnect", Visibility: pinned},
	}
	androidTerminalDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/terminal.settings", Visibility: pinned},
	}
	iosInboxDetailDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/inbox.create-todo", Visibility: more},
		{ID: "core/inbox.open-source", Visibility: pinned},
		{ID: "core/inbox.hand-off", Visibility: pinned},
		{ID: "core/inbox.detail-status", Visibility: more},
		{ID: "core/inbox.reply-quote", Visibility: more},
	}
	inboxHandOffDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/inbox.hand-off", Visibility: pinned},
	}
	androidTaskDetailDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/tasks.done-check", Visibility: pinned},
	}
	harmonyTaskDetailDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/tasks.done-check", Visibility: pinned},
		{ID: "core/tasks.quiet", Visibility: pinned},
		{ID: "core/tasks.delete", Visibility: pinned},
	}
	linkPreviewMenuDefaults := []assistantwire.UIPlacementEntry{
		{ID: "core/web-and-document-preview.open-tab", Visibility: more},
	}

	// Keep existing placement IDs and their relative order.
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
				web("core/conversation.move-direction", pinned),
				web("core/conversation.background-activity", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.chrome",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.nav-rail", pinned),
				web("core/conversation.relation-bar", pinned),
				web("core/conversation.topics-bar", pinned),
				web("core/conversation.pinned-anchor-bar", pinned),
				web("core/conversation.goal-bar", pinned),
				web("core/conversation.running-status-bar", pinned),
				web("core/conversation.queue-strip", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/conversation.task-tray",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/conversation.task-tray-bar", pinned),
				web("core/conversation.task-tray-needs", pinned),
				web("core/conversation.task-tray-running", pinned),
				web("core/conversation.task-tray-verify", pinned),
				web("core/conversation.task-tray-parked", pinned),
				web("core/conversation.task-tray-review", pinned),
				web("core/conversation.task-tray-finished", pinned),
				web("core/conversation.task-tray-wrapup", pinned),
				web("core/conversation.task-tray-summary", pinned),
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
			Scope: "global", RegionID: "core/message.process-blocks",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/message.thinking-block", pinned, "web", "ios"),
				hostedPlacement("core/message.work-steps", pinned, "web", "ios"),
				hostedPlacement("core/message.answer-body", pinned, "web", "ios", "macos"),
				web("core/message.turn-sources", pinned),
				hostedPlacement("core/message.turn-changes", pinned, "web", "ios"),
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
				web("core/composer.permission-mode", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/composer.status-bar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/composer.status-source", pinned),
				web("core/composer.status-workspace", pinned),
				web("core/composer.status-quota", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/files.preview-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/files.view-mode", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.edit", pinned, "web", "harmony", "ios"),
				web("core/files.review-comments", pinned),
				web("core/files.publish-review", more),
				hostedPlacement("core/files.preview-reload", more, "web", "android", "ios"),
				web("core/files.preview-history", more),
				hostedPlacement("core/files.preview-port", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.archive-entry-download", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.archive-filter", pinned, "web", "harmony", "ios"),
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
				web("core/navigation.conversation-status-counts", pinned),
				web("core/navigation.conversation-hover-card", pinned),
				web("core/navigation.conversation-view-all", pinned),
				web("core/navigation.conversation-pinned-section", pinned),
				web("core/navigation.conversation-tag-groups", pinned),
				web("core/navigation.conversation-waiting-section", pinned),
				web("core/navigation.conversation-recent-section", pinned),
				web("core/navigation.conversation-direction-todos", pinned),
				web("core/navigation.conversation-direction-details", pinned),
				web("core/navigation.conversation-row-todo-tag", pinned),
				web("core/navigation.conversation-row-machine", pinned),
				web("core/navigation.conversation-row-origin", pinned),
				web("core/navigation.conversation-row-timestamp", pinned),
				web("core/navigation.conversation-row-secondary-hints", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-hover-card",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.hover-preview", pinned),
				web("core/navigation.hover-chips", pinned),
				web("core/navigation.hover-activity", pinned),
				web("core/navigation.hover-machine", pinned),
				web("core/navigation.hover-workspace", pinned),
				web("core/navigation.hover-branch", pinned),
				web("core/navigation.hover-source", pinned),
				web("core/navigation.hover-todo", pinned),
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
			Scope: "global", RegionID: "core/navigation.sidebar-agents",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.sidebar-agents-section", pinned),
				web("core/navigation.sidebar-agents-counts", pinned),
				web("core/navigation.sidebar-agents-pinned-chip", pinned),
				web("core/navigation.sidebar-agents-display", pinned),
				web("core/navigation.sidebar-agents-add", pinned),
				web("core/navigation.sidebar-history", pinned),
				web("core/navigation.sidebar-terminal", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/navigation.sidebar-footer",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/navigation.sidebar-spaces", pinned),
				web("core/navigation.sidebar-usage", pinned),
			},
		},
		{
			Scope: "global", RegionID: "core/usage.popover",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/usage.refresh", pinned),
				web("core/usage.view-toggle", pinned),
				web("core/usage.scale-toggle", pinned),
				web("core/usage.pinned-bar", pinned),
				web("core/usage.reset-timeline", pinned),
				web("core/usage.unconnected", pinned),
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
				hostedPlacement("core/inbox.filters", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.search", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.folders", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/inbox.source-scopes", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.history", pinned, "web", "harmony", "ios", "macos"),
				hostedPlacement("core/inbox.history-refresh", pinned, "web", "harmony"),
				hostedPlacement("core/inbox.selection-actions", pinned, "web", "android", "harmony", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.directory-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/agents.directory-search", pinned, "web", "android", "harmony", "ios", "macos"),
				hostedPlacement("core/agents.directory-filters", pinned, "web", "android", "harmony", "ios", "macos"),
				hostedPlacement("core/agents.directory-grouping", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.directory-sort", pinned, "web", "android", "ios"),
				hostedPlacement("core/agents.directory-style", more, "web", "android", "ios"),
				hostedPlacement("core/agents.directory-new-agent", pinned, "web", "android", "harmony", "ios"),
				web("core/agents.directory-new-terminal", more),
				hostedPlacement("core/agents.directory-shell", more, "web", "ios"),
				hostedPlacement("core/agents.directory-terminal-history", pinned, "web", "android"),
				hostedPlacement("core/agents.directory-new-in-group", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.directory-group-actions", more, "web", "android", "harmony", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.row-menu",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/agents.row-seen", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.row-attach", more, "web", "android", "ios"),
				web("core/agents.row-open-spatial", more),
				web("core/agents.row-open-split", more),
				hostedPlacement("core/agents.row-pin", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.row-rename", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.row-mute", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.row-hand-off", more, "web", "android", "ios"),
				hostedPlacement("core/agents.row-link-todo", more, "web", "android", "ios"),
				hostedPlacement("core/agents.row-unlink-todo", more, "web", "android", "ios"),
				hostedPlacement("core/agents.row-move-direction", more, "web", "ios"),
				hostedPlacement("core/agents.row-copy-folder", more, "web", "android", "ios"),
				hostedPlacement("core/agents.row-copy-resume", more, "web", "android", "ios"),
				hostedPlacement("core/agents.row-archive", more, "web", "android"),
				hostedPlacement("core/agents.row-close", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.row-delete", more, "web", "android", "harmony", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.worktree-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/agents.worktree-open", more, "web", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-new-agent", more, "web", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-new-child", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-rename", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-copy-name", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-copy-path", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-parent", more, "web", "harmony", "ios"),
				web("core/agents.worktree-close", more),
				hostedPlacement("core/agents.worktree-delete", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.worktree-close-space", more, "web", "harmony"),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.history-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/agents.history-filter", pinned, "web", "android", "harmony"),
				hostedPlacement("core/agents.history-resume", pinned, "web", "android"),
				hostedPlacement("core/agents.history-refresh", pinned, "web", "android"),
				hostedPlacement("core/agents.history-restore", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/agents.history-compare-runs", more, "web", "android"),
			},
		},
		{
			Scope: "global", RegionID: "core/agents.workspace-board-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/agents.board-select", pinned, "web", "android"),
				hostedPlacement("core/agents.board-move", more, "web", "android"),
				hostedPlacement("core/agents.board-pin", more, "web", "android"),
				hostedPlacement("core/agents.board-rename", more, "web", "android"),
				hostedPlacement("core/agents.board-reorder", more, "web", "android"),
			},
		},
		{
			Scope: "global", RegionID: "core/files.browser-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/files.tree", more),
				hostedPlacement("core/files.hidden-files", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.new-folder", more, "web", "harmony", "ios"),
				hostedPlacement("core/files.new-text", more, "web", "harmony", "ios"),
				hostedPlacement("core/files.upload", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/files.open", more, "web", "harmony"),
				hostedPlacement("core/files.download", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.rename", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.move", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.copy-to", more, "web", "harmony", "ios"),
				hostedPlacement("core/files.copy-path", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.delete", more, "web", "android", "harmony", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/files.workspace-browser", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.workspace-git", pinned, "web", "android", "harmony", "ios"),
				web("core/files.workspace-changes", pinned),
				hostedPlacement("core/files.workspace-review", pinned, "web", "ios"),
				hostedPlacement("core/files.git-refresh", pinned, "web", "android", "harmony"),
				hostedPlacement("core/files.git-history", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/files.diff-scope", pinned, "web", "ios"),
				web("core/files.diff-view", pinned),
				hostedPlacement("core/files.review-commit", pinned, "web", "ios"),
				web("core/files.worktree-menu", more),
			},
		},
		{
			Scope: "global", RegionID: "core/terminal.history-and-pane-actions",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/terminal.new", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/terminal.history", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.rename-tab", more, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.close-tab", more, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.shortcuts", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/terminal.wrap", more, "web", "android", "ios"),
				web("core/terminal.files", more),
				hostedPlacement("core/terminal.settings", more, "web", "android", "ios"),
				hostedPlacement("core/terminal.reconnect", more, "web", "ios"),
				web("core/terminal.pane-actions", more),
			},
		},
		{
			Scope: "global", RegionID: "core/inbox.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				web("core/inbox.link-task", pinned),
				hostedPlacement("core/inbox.create-todo", pinned, "web", "harmony", "ios"),
				hostedPlacement("core/inbox.open-source", more, "web", "ios"),
				hostedPlacement("core/inbox.hand-off", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.detail-status", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/inbox.reply-quote", pinned, "web", "android", "harmony", "ios"),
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
				hostedPlacement("core/tasks.board-find", pinned, "web", "android", "harmony", "ios"),
				hostedPlacement("core/tasks.open-detail", pinned, "web", "android", "harmony", "ios"),
			},
		},
		{
			Scope: "global", RegionID: "core/tasks.detail-toolbar",
			Entries: []assistantwire.UIPlacementEntry{
				hostedPlacement("core/tasks.done-check", more, "web", "android", "harmony"),
				hostedPlacement("core/tasks.quiet", more, "web", "android", "harmony", "ios"),
				web("core/tasks.refresh", more),
				hostedPlacement("core/tasks.delete", more, "web", "android", "harmony", "ios"),
				hostedPlacement("core/tasks.open-deliverables", pinned, "web", "harmony"),
				hostedPlacement("core/tasks.handoff", pinned, "web", "harmony", "ios"),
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
				hostedPlacement("core/web-and-document-preview.copy-link", more, "web", "android", "ios"),
				hostedPlacement("core/web-and-document-preview.open-tab", pinned, "web", "android", "ios"),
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
		// Secondary pages inherit the global entries and override only native placement differences.
		{Scope: "android:compact", RegionID: "core/files.preview-toolbar", Entries: androidPreviewDefaults},
		{Scope: "android:regular", RegionID: "core/files.preview-toolbar", Entries: androidPreviewDefaults},
		{Scope: "ios:compact", RegionID: "core/files.preview-toolbar", Entries: iosPreviewDefaults},
		{Scope: "ios:regular", RegionID: "core/files.preview-toolbar", Entries: iosPreviewDefaults},
		{Scope: "android:compact", RegionID: "core/agents.directory-actions", Entries: androidDirectoryDefaults},
		{Scope: "android:regular", RegionID: "core/agents.directory-actions", Entries: androidDirectoryDefaults},
		{
			Scope: "harmony:compact", RegionID: "core/agents.directory-actions",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/agents.directory-search", Visibility: more},
				hostedPlacement("core/agents.directory-style", more, "harmony"),
				{ID: "core/agents.directory-new-in-group", Visibility: more},
			},
		},
		{Scope: "ios:compact", RegionID: "core/agents.directory-actions", Entries: iosDirectoryDefaults},
		{Scope: "ios:regular", RegionID: "core/agents.directory-actions", Entries: iosDirectoryDefaults},
		{
			Scope: "harmony:regular", RegionID: "core/agents.directory-actions",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/agents.directory-grouping", Visibility: more},
				{ID: "core/agents.directory-new-in-group", Visibility: more},
			},
		},
		{Scope: "harmony:compact", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "harmony:regular", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "ios:compact", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "ios:regular", RegionID: "core/files.browser-toolbar", Entries: fileBrowserMenuDefaults},
		{Scope: "android:compact", RegionID: "core/files.browser-toolbar", Entries: androidFileBrowserDefaults},
		{Scope: "android:regular", RegionID: "core/files.browser-toolbar", Entries: androidFileBrowserDefaults},
		{
			Scope: "harmony:compact", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{
				{ID: "core/files.workspace-browser", Visibility: more},
				{ID: "core/files.workspace-git", Visibility: more},
				{ID: "core/files.git-refresh", Visibility: more},
			},
		},
		{
			Scope: "harmony:regular", RegionID: "core/files.workspace-tabs",
			Entries: []assistantwire.UIPlacementEntry{{ID: "core/files.git-refresh", Visibility: more}},
		},
		{Scope: "ios:compact", RegionID: "core/files.workspace-tabs", Entries: iosWorkspaceMenuDefaults},
		{Scope: "ios:regular", RegionID: "core/files.workspace-tabs", Entries: iosWorkspaceMenuDefaults},
		{Scope: "harmony:compact", RegionID: "core/terminal.history-and-pane-actions", Entries: harmonyTerminalDefaults},
		{Scope: "harmony:regular", RegionID: "core/terminal.history-and-pane-actions", Entries: harmonyTerminalDefaults},
		{Scope: "ios:compact", RegionID: "core/terminal.history-and-pane-actions", Entries: iosTerminalDefaults},
		{Scope: "ios:regular", RegionID: "core/terminal.history-and-pane-actions", Entries: iosTerminalDefaults},
		{Scope: "android:compact", RegionID: "core/terminal.history-and-pane-actions", Entries: androidTerminalDefaults},
		{Scope: "android:regular", RegionID: "core/terminal.history-and-pane-actions", Entries: androidTerminalDefaults},
		{Scope: "ios:compact", RegionID: "core/inbox.detail-toolbar", Entries: iosInboxDetailDefaults},
		{Scope: "ios:regular", RegionID: "core/inbox.detail-toolbar", Entries: iosInboxDetailDefaults},
		{Scope: "android:compact", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "android:regular", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "harmony:compact", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "harmony:regular", RegionID: "core/inbox.detail-toolbar", Entries: inboxHandOffDefaults},
		{Scope: "android:compact", RegionID: "core/tasks.detail-toolbar", Entries: androidTaskDetailDefaults},
		{Scope: "android:regular", RegionID: "core/tasks.detail-toolbar", Entries: androidTaskDetailDefaults},
		{Scope: "harmony:compact", RegionID: "core/tasks.detail-toolbar", Entries: harmonyTaskDetailDefaults},
		{Scope: "harmony:regular", RegionID: "core/tasks.detail-toolbar", Entries: harmonyTaskDetailDefaults},
		{Scope: "android:compact", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
		{Scope: "android:regular", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
		{Scope: "ios:compact", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
		{Scope: "ios:regular", RegionID: "core/web-and-document-preview.toolbar", Entries: linkPreviewMenuDefaults},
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
