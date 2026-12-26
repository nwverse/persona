// Centralized released-default specs for Web runtime placement resolution (#28869).
// Temporarily references each region's existing constants until catalog task C lands generated constants.
// Each builder is pure and exported individually so Vite tree-shakes lazy-page specs off FIRST_SCREEN_BUDGET.
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import {
  releasedSpecFromDefaults,
  type ReleasedEntrySpec,
  type ReleasedRegionSpec,
} from "./ui-placements-resolve";
import type { UIPlacementVisibility } from "./ui-placements-wire";
import {
  AGENTS_HISTORY_DEFAULTS,
  AGENTS_HISTORY_ENTRY_IDS,
  AGENTS_HISTORY_REGION,
  type AgentsHistoryEntryID,
} from "../views/agents/agents-history-placements";
import {
  COMPOSER_ACTIONS_DEFAULTS,
  COMPOSER_ACTIONS_ENTRY_IDS,
  COMPOSER_ACTIONS_REGION,
  type ComposerActionEntryID,
} from "../views/chat/composer-actions-placements";
import {
  COMPOSER_DRAFT_PREVIEW,
  COMPOSER_DRAFT_TOOLS,
} from "../views/chat/composer-draft-placements";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
} from "../views/chat/composer-saved-prompt-placements";
import {
  COMPOSER_STATUS_BAR_REGION,
  COMPOSER_STATUS_QUOTA,
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
  type ComposerStatusBarEntryID,
} from "../views/chat/composer-status-bar-placements";
import {
  CONVERSATION_CHROME_REGION,
  conversationChromePlacementBinding,
  type ConversationChromeEntryID,
} from "../views/chat/conversation-chrome-placements";
import {
  CONVERSATION_HEADER_REGION,
  type PlacementID as ConversationHeaderEntryID,
} from "../views/chat/conversation-header-placements";
import {
  MESSAGE_FOOTER_DEFAULTS,
  MESSAGE_FOOTER_ENTRY_IDS,
  MESSAGE_FOOTER_REGION,
  messageMorePlacementBinding,
  type MessageFooterEntryID,
} from "../views/chat/message-footer-placements";
import {
  DEFAULT_PROCESS_BLOCK_ORDER,
  MESSAGE_BACKGROUND_ACTIVITY,
  MESSAGE_PROCESS_BLOCKS_REGION,
  messageProcessBlocksPlacementBinding,
  type MessageProcessBlockID,
} from "../views/chat/message-process-blocks-placements";
import {
  SELECTION_TOOLBAR_DEFAULTS,
  SELECTION_TOOLBAR_ENTRY_IDS,
  SELECTION_TOOLBAR_REGION,
  type SelectionToolbarEntryID,
} from "../views/chat/selection-toolbar-placements";
import {
  MOBILE_TAB_BAR_REGION,
  PHONE_EXTERNAL_CHATS_TAB,
  PHONE_MESSAGES_TAB,
  mobileTabBarPlacementBinding,
} from "../views/phone-tab-bar-placements";
import {
  SIDEBAR_CONVERSATION_MENU_DEFAULTS,
  SIDEBAR_CONVERSATION_MENU_ENTRY_IDS,
  sidebarConversationMenuPlacementBinding,
  type SidebarConversationMenuEntryID,
} from "../views/sidebar-conversation-menu-placements";
import {
  SIDEBAR_HOVER_CARD_REGION,
  SIDEBAR_HOVER_DETAIL_ORDER,
  sidebarHoverCardPlacementBinding,
  type SidebarHoverCardEntryID,
} from "../views/sidebar-hover-card-placements";
import {
  CONVERSATION_ACTION_IDS,
  CONVERSATION_SECTION_IDS,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_SIDEBAR_SPACES,
  NAV_SIDEBAR_USAGE,
  NAV_THEME,
  SIDEBAR_AGENTS_REGION,
  SIDEBAR_CONVERSATIONS_REGION,
  SIDEBAR_FOOTER_REGION,
  SIDEBAR_HEADER_REGION,
  sidebarAgentsPlacementBinding,
  sidebarConversationsPlacementBinding,
  sidebarHeaderPlacementBinding,
  type SidebarAgentsEntryID,
  type SidebarConversationsEntryID,
  type SidebarFooterEntryID,
  type SidebarHeaderEntryID,
} from "../views/sidebar-placements";

export type MessageMoreEntryID = keyof typeof messageMorePlacementBinding.entries;
export type MessageMoreMount = "desktop" | "context" | "side";
export type MobileTabBarEntryID = keyof typeof mobileTabBarPlacementBinding.entries;

export function releasedConversationHeaderSpec(
  order: readonly ConversationHeaderEntryID[],
  visibilityOf: (id: ConversationHeaderEntryID, formFactor: UIPlacementFormFactor) => UIPlacementVisibility,
  formFactor: UIPlacementFormFactor,
): ReleasedRegionSpec<ConversationHeaderEntryID> {
  return {
    regionId: CONVERSATION_HEADER_REGION,
    countRule: "overflow",
    entries: order.map((id) => ({ id, visibility: visibilityOf(id, formFactor) })),
  };
}

export function releasedConversationChromeSpec(): ReleasedRegionSpec<ConversationChromeEntryID> {
  const entries = (Object.entries(conversationChromePlacementBinding.entries) as [
    ConversationChromeEntryID,
    { readonly defaultVisibility: UIPlacementVisibility },
  ][]).map(([id, spec]): ReleasedEntrySpec<ConversationChromeEntryID> => ({
    id,
    visibility: spec.defaultVisibility,
  }));
  return {
    regionId: CONVERSATION_CHROME_REGION,
    countRule: "none",
    entries,
  };
}

export function releasedComposerActionsSpec(): ReleasedRegionSpec<ComposerActionEntryID> {
  return releasedSpecFromDefaults(
    COMPOSER_ACTIONS_REGION,
    "overflow",
    COMPOSER_ACTIONS_ENTRY_IDS,
    COMPOSER_ACTIONS_DEFAULTS,
  );
}

export function releasedComposerStatusBarSpec(): ReleasedRegionSpec<ComposerStatusBarEntryID> {
  return {
    regionId: COMPOSER_STATUS_BAR_REGION,
    countRule: "overflow",
    entries: [
      { id: COMPOSER_STATUS_SOURCE, visibility: "pinned" },
      { id: COMPOSER_STATUS_WORKSPACE, visibility: "pinned" },
      { id: COMPOSER_STATUS_QUOTA, visibility: "pinned" },
    ],
  };
}

export function releasedComposerDraftToolsSpec(): ReleasedRegionSpec<typeof COMPOSER_DRAFT_PREVIEW> {
  return {
    regionId: COMPOSER_DRAFT_TOOLS,
    countRule: "none",
    entries: [{ id: COMPOSER_DRAFT_PREVIEW, visibility: "hidden" }],
  };
}

export function releasedComposerTrailingSpec(): ReleasedRegionSpec<"module/voice/call"> {
  return {
    regionId: "core/composer.trailing-actions",
    countRule: "overflow",
    entries: [{ id: "module/voice/call", visibility: "pinned" }],
  };
}

export function releasedComposerSavedPromptsSpec(): ReleasedRegionSpec<string> {
  return {
    regionId: COMPOSER_SAVED_PROMPTS_REGION,
    countRule: "truncate",
    entries: [],
    allowDynamicIds: true,
  };
}

export function releasedMessageFooterSpec(): ReleasedRegionSpec<MessageFooterEntryID> {
  return releasedSpecFromDefaults(
    MESSAGE_FOOTER_REGION,
    "overflow",
    MESSAGE_FOOTER_ENTRY_IDS,
    MESSAGE_FOOTER_DEFAULTS,
  );
}

function messageMoreReleasedVisibility(id: MessageMoreEntryID, mount: MessageMoreMount): UIPlacementVisibility {
  switch (id) {
    case "core/message.send-to-parent": return mount === "desktop" ? "pinned" : "more";
    case "core/message.promote-side-question": return mount === "desktop" ? "pinned" : "hidden";
    case "core/message.pick-for-forward": return mount === "context" ? "more" : "hidden";
    case "core/message.read-side-threads":
    case "core/message.publish-review": return "more";
  }
}

export function releasedMessageMoreSpec(mount: MessageMoreMount): ReleasedRegionSpec<MessageMoreEntryID> {
  const ids = Object.keys(messageMorePlacementBinding.entries) as readonly MessageMoreEntryID[];
  return {
    regionId: messageMorePlacementBinding.region,
    mount,
    countRule: "none",
    entries: ids.map((id) => ({ id, visibility: messageMoreReleasedVisibility(id, mount) })),
  };
}

export function releasedMessageProcessBlocksSpec(): ReleasedRegionSpec<MessageProcessBlockID> {
  return {
    regionId: MESSAGE_PROCESS_BLOCKS_REGION,
    countRule: "none",
    entries: DEFAULT_PROCESS_BLOCK_ORDER.map((id) => ({
      id,
      visibility: messageProcessBlocksPlacementBinding.entries[id].defaultVisibility,
    })),
  };
}

export function releasedBackgroundActivitySpec(): ReleasedRegionSpec<typeof MESSAGE_BACKGROUND_ACTIVITY> {
  return {
    regionId: MESSAGE_PROCESS_BLOCKS_REGION,
    countRule: "none",
    entries: [{
      id: MESSAGE_BACKGROUND_ACTIVITY,
      visibility: messageProcessBlocksPlacementBinding.entries[MESSAGE_BACKGROUND_ACTIVITY].defaultVisibility,
    }],
  };
}

export function releasedMobileTabBarSpec(): ReleasedRegionSpec<MobileTabBarEntryID> {
  return {
    regionId: MOBILE_TAB_BAR_REGION,
    countRule: "protected_total",
    entries: [
      { id: PHONE_MESSAGES_TAB, visibility: mobileTabBarPlacementBinding.entries[PHONE_MESSAGES_TAB].defaultVisibility },
      { id: PHONE_EXTERNAL_CHATS_TAB, visibility: mobileTabBarPlacementBinding.entries[PHONE_EXTERNAL_CHATS_TAB].defaultVisibility },
    ],
  };
}

export function releasedSelectionToolbarSpec(): ReleasedRegionSpec<SelectionToolbarEntryID> {
  return releasedSpecFromDefaults(
    SELECTION_TOOLBAR_REGION,
    "truncate",
    SELECTION_TOOLBAR_ENTRY_IDS,
    SELECTION_TOOLBAR_DEFAULTS,
  );
}

export function releasedAgentsHistorySpec(): ReleasedRegionSpec<AgentsHistoryEntryID> {
  return releasedSpecFromDefaults(
    AGENTS_HISTORY_REGION,
    "none",
    AGENTS_HISTORY_ENTRY_IDS,
    AGENTS_HISTORY_DEFAULTS,
  );
}

export function releasedSidebarHeaderSpec(): ReleasedRegionSpec<SidebarHeaderEntryID> {
  return {
    regionId: SIDEBAR_HEADER_REGION,
    countRule: "overflow",
    entries: [
      { id: NAV_SEARCH_CHATS, visibility: sidebarHeaderPlacementBinding.entries[NAV_SEARCH_CHATS].defaultVisibility, variant: "icon" },
      { id: NAV_OPEN_SPLIT, visibility: sidebarHeaderPlacementBinding.entries[NAV_OPEN_SPLIT].defaultVisibility, variant: "icon" },
      { id: NAV_THEME, visibility: sidebarHeaderPlacementBinding.entries[NAV_THEME].defaultVisibility, variant: "icon" },
      { id: NAV_FULLSCREEN, visibility: sidebarHeaderPlacementBinding.entries[NAV_FULLSCREEN].defaultVisibility, variant: "icon" },
    ],
  };
}

export function releasedSidebarConversationsSpec(): ReleasedRegionSpec<SidebarConversationsEntryID> {
  const entries = (Object.entries(sidebarConversationsPlacementBinding.entries) as [
    SidebarConversationsEntryID,
    { readonly defaultVisibility: UIPlacementVisibility },
  ][]).map(([id, spec]): ReleasedEntrySpec<SidebarConversationsEntryID> => ({
    id,
    visibility: spec.defaultVisibility,
  }));
  return {
    regionId: SIDEBAR_CONVERSATIONS_REGION,
    countRule: "content",
    entries,
    orderGroups: [CONVERSATION_ACTION_IDS, CONVERSATION_SECTION_IDS],
  };
}

export function releasedSidebarAgentsSpec(): ReleasedRegionSpec<SidebarAgentsEntryID> {
  // On Web, all 9 sidebar-agents entries shipped visible before adoption (including mark-all-seen & archives).
  const ids = Object.keys(sidebarAgentsPlacementBinding.entries) as readonly SidebarAgentsEntryID[];
  return {
    regionId: SIDEBAR_AGENTS_REGION,
    countRule: "none",
    entries: ids.map((id) => ({ id, visibility: "pinned" })),
  };
}

export function releasedSidebarFooterSpec(): ReleasedRegionSpec<SidebarFooterEntryID> {
  return {
    regionId: SIDEBAR_FOOTER_REGION,
    countRule: "none",
    entries: [
      { id: NAV_SIDEBAR_SPACES, visibility: "pinned", variant: "icon-label" },
      { id: NAV_SIDEBAR_USAGE, visibility: "pinned", variant: "summary" },
    ],
  };
}

export function releasedSidebarConversationMenuSpec(): ReleasedRegionSpec<SidebarConversationMenuEntryID> {
  return releasedSpecFromDefaults(
    sidebarConversationMenuPlacementBinding.region,
    "overflow",
    SIDEBAR_CONVERSATION_MENU_ENTRY_IDS,
    SIDEBAR_CONVERSATION_MENU_DEFAULTS,
  );
}

export function releasedSidebarHoverCardSpec(): ReleasedRegionSpec<SidebarHoverCardEntryID> {
  const entries = (Object.entries(sidebarHoverCardPlacementBinding.entries) as [
    SidebarHoverCardEntryID,
    { readonly defaultVisibility: UIPlacementVisibility },
  ][]).map(([id, spec]): ReleasedEntrySpec<SidebarHoverCardEntryID> => ({
    id,
    visibility: spec.defaultVisibility,
  }));
  return {
    regionId: SIDEBAR_HOVER_CARD_REGION,
    countRule: "none",
    entries,
    orderGroups: [SIDEBAR_HOVER_DETAIL_ORDER],
  };
}
