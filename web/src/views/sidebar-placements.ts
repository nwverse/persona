// Pure runtime projection for `core/navigation.sidebar-header` and `core/navigation.sidebar-conversations`
// (#28869 Phase 3-a3). Keeps `core/navigation.switch-assistant` and main-chat navigation host-protected,
// never reads or writes legacy `/navigation` page groups, and preserves zero-disturbance bundled defaults.
import { RECENT_DEFAULT } from "../lib/sidebar-recent";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { projectUIPlacements, scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";

export const SIDEBAR_HEADER_REGION = "core/navigation.sidebar-header" satisfies WebUIPlacementRegionID;
export const SIDEBAR_CONVERSATIONS_REGION = "core/navigation.sidebar-conversations" satisfies WebUIPlacementRegionID;

export const NAV_SEARCH_CHATS = "core/navigation.search-chats" satisfies WebUIPlacementEntryID;
export const NAV_OPEN_SPLIT = "core/navigation.open-split" satisfies WebUIPlacementEntryID;
export const NAV_THEME = "core/navigation.theme" satisfies WebUIPlacementEntryID;
export const NAV_FULLSCREEN = "core/navigation.fullscreen" satisfies WebUIPlacementEntryID;

export const NAV_CONVERSATION_DISPLAY = "core/navigation.conversation-display" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_CREATE = "core/navigation.conversation-create" satisfies WebUIPlacementEntryID;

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
  },
} as const;

export type SidebarHeaderEntryID = keyof typeof sidebarHeaderPlacementBinding.entries;
export type SidebarHeaderBarEntryID = typeof NAV_SEARCH_CHATS | typeof NAV_OPEN_SPLIT | typeof NAV_FULLSCREEN;
export type SidebarConversationsEntryID = keyof typeof sidebarConversationsPlacementBinding.entries;

const HEADER_BAR_IDS = new Set<string>([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, NAV_FULLSCREEN]);
const CONVERSATION_ACTION_IDS = new Set<string>([NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE]);

const BUNDLED_HEADER_BAR: readonly SidebarHeaderBarEntryID[] = [NAV_SEARCH_CHATS, NAV_OPEN_SPLIT];
const BUNDLED_CONV_ACTIONS: readonly SidebarConversationsEntryID[] = [NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE];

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
  actions: readonly SidebarConversationsEntryID[];
  showDisplay: boolean;
  showCreate: boolean;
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
      recentLimit: localRecentCount,
    };
  }

  const actions: SidebarConversationsEntryID[] = [];
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !CONVERSATION_ACTION_IDS.has(entry.id)) continue;
    if (entry.visibility !== "hidden") actions.push(entry.id as SidebarConversationsEntryID);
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
    recentLimit,
    limit: bucket.limit,
  };
}
