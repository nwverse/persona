package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

// CompactFocusPresetID is the first built-in curated layout preset. It is offered only to the fixed hub-public owner;
// the assistant-private recommendation carries no preset catalog.
const CompactFocusPresetID assistantwire.UIPlacementPresetID = "compact_focus"

func compactFocusPreset() assistantwire.UIPlacementPreset {
	return assistantwire.UIPlacementPreset{
		ID: CompactFocusPresetID,
		Overrides: []assistantwire.UIPlacementBucket{
			{
				Scope: "global", RegionID: ConversationHeader, Limit: limitPtr(2),
				Entries: []assistantwire.UIPlacementEntry{
					{ID: ConversationFiles, Visibility: more},
					{ID: ConversationNewChat, Visibility: more},
				},
			},
			{
				// Collapse the contextual bars so the conversation itself gets the space. The structural chrome
				// (nav rail, pinned anchor, running status and queue strip) stays untouched and therefore visible.
				Scope: "global", RegionID: "core/conversation.chrome",
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/conversation.relation-bar", Visibility: hidden},
					{ID: "core/conversation.topics-bar", Visibility: hidden},
					{ID: "core/conversation.goal-bar", Visibility: hidden},
				},
			},
			{
				// Fold background activity into the compact row. This is the one leaf that remains global on apply.
				Scope: "global", RegionID: MessageProcessBlocks,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: MessageBackgroundActivity, Visibility: hidden},
				},
			},
			{
				// A denser conversation list: three rows and no per-row machine/origin/hints or hover card.
				Scope: "global", RegionID: "core/navigation.sidebar-conversations", Limit: limitPtr(3),
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/navigation.conversation-status-counts", Visibility: hidden},
					{ID: "core/navigation.conversation-row-machine", Visibility: hidden},
					{ID: "core/navigation.conversation-row-origin", Visibility: hidden},
					{ID: "core/navigation.conversation-row-secondary-hints", Visibility: hidden},
					{ID: "core/navigation.conversation-hover-card", Visibility: hidden},
				},
			},
			{
				// Keep the Agents directory but drop its counts and pinned-chip clutter.
				Scope: "global", RegionID: "core/navigation.sidebar-agents",
				Entries: []assistantwire.UIPlacementEntry{
					{ID: "core/navigation.sidebar-agents-counts", Visibility: hidden},
					{ID: "core/navigation.sidebar-agents-pinned-chip", Visibility: hidden},
				},
			},
		},
	}
}

// PublicPresets returns a fresh slice of the curated preset catalog mounted on the hub-public recommendation.
func PublicPresets() []assistantwire.UIPlacementPreset {
	return []assistantwire.UIPlacementPreset{compactFocusPreset()}
}
