// Pure runtime projection for `core/navigation.sidebar-header`, `core/navigation.sidebar-conversations`,
// `core/navigation.sidebar-agents`, and `core/navigation.sidebar-footer` (#28869 Phase 3-a3 & Phase 7-1).
// Keeps `core/navigation.switch-assistant`, main-chat navigation, and sidebar collapse host-protected,
// never reads or writes legacy `/navigation` page groups, and preserves zero-disturbance bundled defaults.
import { RECENT_DEFAULT } from "../lib/sidebar-recent";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { projectUIPlacements, scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";

export const SIDEBAR_HEADER_REGION = "core/navigation.sidebar-header" satisfies WebUIPlacementRegionID;
export const SIDEBAR_CONVERSATIONS_REGION = "core/navigation.sidebar-conversations" satisfies WebUIPlacementRegionID;
export const SIDEBAR_AGENTS_REGION = "core/navigation.sidebar-agents" satisfies WebUIPlacementRegionID;
export const SIDEBAR_FOOTER_REGION = "core/navigation.sidebar-footer" satisfies WebUIPlacementRegionID;

export const NAV_SEARCH_CHATS = "core/navigation.search-chats" satisfies WebUIPlacementEntryID;
export const NAV_OPEN_SPLIT = "core/navigation.open-split" satisfies WebUIPlacementEntryID;
export const NAV_THEME = "core/navigation.theme" satisfies WebUIPlacementEntryID;
export const NAV_FULLSCREEN = "core/navigation.fullscreen" satisfies WebUIPlacementEntryID;

export const NAV_CONVERSATION_DISPLAY = "core/navigation.conversation-display" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_CREATE = "core/navigation.conversation-create" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_STATUS_COUNTS = "core/navigation.conversation-status-counts" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_HOVER_CARD = "core/navigation.conversation-hover-card" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_VIEW_ALL = "core/navigation.conversation-view-all" satisfies WebUIPlacementEntryID;

export const NAV_SIDEBAR_AGENTS_SECTION = "core/navigation.sidebar-agents-section" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_COUNTS = "core/navigation.sidebar-agents-counts" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_PINNED_CHIP = "core/navigation.sidebar-agents-pinned-chip" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_DISPLAY = "core/navigation.sidebar-agents-display" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_ADD = "core/navigation.sidebar-agents-add" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_HISTORY = "core/navigation.sidebar-history" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_TERMINAL = "core/navigation.sidebar-terminal" satisfies WebUIPlacementEntryID;

export const NAV_SIDEBAR_SPACES = "core/navigation.sidebar-spaces" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_USAGE = "core/navigation.sidebar-usage" satisfies WebUIPlacementEntryID;

export const sidebarHeaderPlacementBinding = {
  region: SIDEBAR_HEADER_REGION,
  entries: {
    [NAV_SEARCH_CHATS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_OPEN_SPLIT]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_THEME]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_FULLSCREEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export const sidebarConversationsPlacementBinding = {
  region: SIDEBAR_CONVERSATIONS_REGION,
  entries: {
    [NAV_CONVERSATION_DISPLAY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_CREATE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_STATUS_COUNTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_HOVER_CARD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_VIEW_ALL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export const sidebarAgentsPlacementBinding = {
  region: SIDEBAR_AGENTS_REGION,
  entries: {
    [NAV_SIDEBAR_AGENTS_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_COUNTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_PINNED_CHIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_DISPLAY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_ADD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_HISTORY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_TERMINAL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export const sidebarFooterPlacementBinding = {
  region: SIDEBAR_FOOTER_REGION,
  entries: {
    [NAV_SIDEBAR_SPACES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_USAGE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type SidebarHeaderEntryID = keyof typeof sidebarHeaderPlacementBinding.entries;
export type SidebarHeaderBarEntryID = typeof NAV_SEARCH_CHATS | typeof NAV_OPEN_SPLIT | typeof NAV_FULLSCREEN;
export type SidebarConversationActionEntryID = typeof NAV_CONVERSATION_DISPLAY | typeof NAV_CONVERSATION_CREATE;
export type SidebarConversationsEntryID = keyof typeof sidebarConversationsPlacementBinding.entries;
export type SidebarAgentsEntryID = keyof typeof sidebarAgentsPlacementBinding.entries;
export type SidebarFooterEntryID = keyof typeof sidebarFooterPlacementBinding.entries;

const HEADER_BAR_IDS = new Set<string>([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, NAV_FULLSCREEN]);
const CONVERSATION_ACTION_IDS = new Set<string>([NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE]);

const BUNDLED_HEADER_BAR: readonly SidebarHeaderBarEntryID[] = [NAV_SEARCH_CHATS, NAV_OPEN_SPLIT];
const BUNDLED_CONV_ACTIONS: readonly SidebarConversationActionEntryID[] = [NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE];

function webVisibilityMap(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  regionId: WebUIPlacementRegionID,
): Map<string, UIPlacementVisibility> | undefined {
  if (!placements) return undefined;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === regionId);
  if (!bucket) return undefined;
  const map = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    map.set(entry.id, entry.visibility);
  }
  return map;
}

export interface ProjectedSidebarHeader {
  /** Header action buttons shown beside the host-protected AssistantSwitcher, in projected order. */
  barOrder: readonly SidebarHeaderBarEntryID[];
  showSearch: boolean;
  showSplit: boolean;
  showThemeInMenu: boolean;
  showFullscreenInBar: boolean;
  /** Whether fullscreen is allowed inside AssistantSwitcherMenu (true in bundled mode for mobile compat; follows placement when Hub-backed). */
  showFullscreenInMenu: boolean;
  /** True when `core/navigation.fullscreen` was explicitly pinned via placements (allows desktop fullscreen too). */
  fullscreenPinned: boolean;
}

export function projectSidebarHeader(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarHeader {
  if (!placements) {
    return {
      barOrder: BUNDLED_HEADER_BAR,
      showSearch: true,
      showSplit: true,
      showThemeInMenu: true,
      showFullscreenInBar: false,
      showFullscreenInMenu: true,
      fullscreenPinned: false,
    };
  }
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === SIDEBAR_HEADER_REGION);
  if (!bucket) {
    return {
      barOrder: BUNDLED_HEADER_BAR,
      showSearch: true,
      showSplit: true,
      showThemeInMenu: true,
      showFullscreenInBar: false,
      showFullscreenInMenu: true,
      fullscreenPinned: false,
    };
  }

  const rawBar: SidebarHeaderBarEntryID[] = [];
  let themeVis: UIPlacementVisibility = "hidden";
  let fullscreenVis: UIPlacementVisibility = "hidden";

  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (entry.id === NAV_THEME) {
      themeVis = entry.visibility;
      continue;
    }
    if (entry.id === NAV_FULLSCREEN) {
      fullscreenVis = entry.visibility;
    }
    if (HEADER_BAR_IDS.has(entry.id) && entry.visibility === "pinned") {
      rawBar.push(entry.id as SidebarHeaderBarEntryID);
    }
  }

  const cap = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const barOrder = cap !== undefined ? rawBar.slice(0, cap) : rawBar;
  const barSet = new Set<SidebarHeaderBarEntryID>(barOrder);

  return {
    barOrder,
    showSearch: barSet.has(NAV_SEARCH_CHATS),
    showSplit: barSet.has(NAV_OPEN_SPLIT),
    showThemeInMenu: themeVis !== "hidden",
    showFullscreenInBar: barSet.has(NAV_FULLSCREEN),
    showFullscreenInMenu: fullscreenVis !== "hidden",
    fullscreenPinned: fullscreenVis === "pinned",
  };
}

export interface ProjectedSidebarConversations {
  /** Visible section-header action buttons in projected order. */
  actions: readonly SidebarConversationActionEntryID[];
  showDisplay: boolean;
  showCreate: boolean;
  showStatusCounts: boolean;
  showHoverCard: boolean;
  showViewAll: boolean;
  /** Effective Recent conversations count (`Infinity` when placement limit is `0`). */
  recentLimit: number;
  /** Raw projected placement limit when available (`undefined` if unconfigured). */
  limit?: number;
}

export function projectSidebarConversations(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  localRecentCount: number = RECENT_DEFAULT,
): ProjectedSidebarConversations {
  if (!placements) {
    return {
      actions: BUNDLED_CONV_ACTIONS,
      showDisplay: true,
      showCreate: true,
      showStatusCounts: true,
      showHoverCard: true,
      showViewAll: true,
      recentLimit: localRecentCount,
    };
  }
  const scope = webUIPlacementScope(formFactor);
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    scope,
  ).find((item) => item.region_id === SIDEBAR_CONVERSATIONS_REGION);
  if (!bucket) {
    return {
      actions: BUNDLED_CONV_ACTIONS,
      showDisplay: true,
      showCreate: true,
      showStatusCounts: true,
      showHoverCard: true,
      showViewAll: true,
      recentLimit: localRecentCount,
    };
  }

  const actions: SidebarConversationActionEntryID[] = [];
  const visById = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visById.set(entry.id, entry.visibility);
    if (CONVERSATION_ACTION_IDS.has(entry.id) && entry.visibility !== "hidden") {
      actions.push(entry.id as SidebarConversationActionEntryID);
    }
  }

  const layers = scopeLayers(scope);
  const hasExplicitLimitOverride = placements.layout.overrides.some(
    (b) => b.region_id === SIDEBAR_CONVERSATIONS_REGION && layers.includes(b.scope) && b.limit !== undefined,
  );

  let recentLimit = localRecentCount;
  if (bucket.limit !== undefined && bucket.limit >= 0) {
    if (hasExplicitLimitOverride || localRecentCount === RECENT_DEFAULT) {
      recentLimit = bucket.limit === 0 ? Number.MAX_SAFE_INTEGER : bucket.limit;
    }
  }

  return {
    actions,
    showDisplay: actions.includes(NAV_CONVERSATION_DISPLAY),
    showCreate: actions.includes(NAV_CONVERSATION_CREATE),
    showStatusCounts: visById.get(NAV_CONVERSATION_STATUS_COUNTS) !== "hidden",
    showHoverCard: visById.get(NAV_CONVERSATION_HOVER_CARD) !== "hidden",
    showViewAll: visById.get(NAV_CONVERSATION_VIEW_ALL) !== "hidden",
    recentLimit,
    limit: bucket.limit,
  };
}

export interface ProjectedSidebarAgents {
  showSection: boolean;
  showCounts: boolean;
  showPinnedChip: boolean;
  showDisplay: boolean;
  showAdd: boolean;
  showHistory: boolean;
  showTerminal: boolean;
}

export const DEFAULT_SIDEBAR_AGENTS: ProjectedSidebarAgents = {
  showSection: true,
  showCounts: true,
  showPinnedChip: true,
  showDisplay: true,
  showAdd: true,
  showHistory: true,
  showTerminal: true,
};

export function projectSidebarAgents(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarAgents {
  const visById = webVisibilityMap(placements, formFactor, SIDEBAR_AGENTS_REGION);
  if (!visById) return DEFAULT_SIDEBAR_AGENTS;
  return {
    showSection: visById.get(NAV_SIDEBAR_AGENTS_SECTION) !== "hidden",
    showCounts: visById.get(NAV_SIDEBAR_AGENTS_COUNTS) !== "hidden",
    showPinnedChip: visById.get(NAV_SIDEBAR_AGENTS_PINNED_CHIP) !== "hidden",
    showDisplay: visById.get(NAV_SIDEBAR_AGENTS_DISPLAY) !== "hidden",
    showAdd: visById.get(NAV_SIDEBAR_AGENTS_ADD) !== "hidden",
    showHistory: visById.get(NAV_SIDEBAR_HISTORY) !== "hidden",
    showTerminal: visById.get(NAV_SIDEBAR_TERMINAL) !== "hidden",
  };
}

export interface ProjectedSidebarFooter {
  showSpaces: boolean;
  showUsage: boolean;
}

export const DEFAULT_SIDEBAR_FOOTER: ProjectedSidebarFooter = {
  showSpaces: true,
  showUsage: true,
};

export function projectSidebarFooter(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarFooter {
  const visById = webVisibilityMap(placements, formFactor, SIDEBAR_FOOTER_REGION);
  if (!visById) return DEFAULT_SIDEBAR_FOOTER;
  return {
    showSpaces: visById.get(NAV_SIDEBAR_SPACES) !== "hidden",
    showUsage: visById.get(NAV_SIDEBAR_USAGE) !== "hidden",
  };
}
