// Pure runtime projection for `core/inbox.list-toolbar` (#28869 Phase 3-a3).
// Controls visibility, ordering, and optional exposure limit for Inbox filters, search, folders, and source scopes
// under Option A per-client scopes (`web:regular` / `web:compact`).
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const INBOX_LIST_TOOLBAR_REGION = "core/inbox.list-toolbar" satisfies WebUIPlacementRegionID;

export const INBOX_FILTERS = "core/inbox.filters" satisfies WebUIPlacementEntryID;
export const INBOX_SEARCH = "core/inbox.search" satisfies WebUIPlacementEntryID;
export const INBOX_FOLDERS = "core/inbox.folders" satisfies WebUIPlacementEntryID;
export const INBOX_SOURCE_SCOPES = "core/inbox.source-scopes" satisfies WebUIPlacementEntryID;

export const inboxListToolbarPlacementBinding = {
  region: INBOX_LIST_TOOLBAR_REGION,
  entries: {
    [INBOX_FILTERS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_SEARCH]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_FOLDERS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_SOURCE_SCOPES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type InboxListToolbarEntryID = keyof typeof inboxListToolbarPlacementBinding.entries;
export type InboxListControlID = typeof INBOX_FILTERS | typeof INBOX_SEARCH | typeof INBOX_FOLDERS;

const KNOWN_ENTRIES = new Set<string>(Object.keys(inboxListToolbarPlacementBinding.entries));
const LIST_CONTROL_IDS = new Set<string>([INBOX_FILTERS, INBOX_SEARCH, INBOX_FOLDERS]);

const BUNDLED_VISIBLE: readonly InboxListToolbarEntryID[] = [
  INBOX_SEARCH,
  INBOX_FILTERS,
  INBOX_FOLDERS,
  INBOX_SOURCE_SCOPES,
];

const BUNDLED_LIST_ORDER: readonly InboxListControlID[] = [
  INBOX_SEARCH,
  INBOX_FILTERS,
  INBOX_FOLDERS,
];

export interface ProjectedInboxListToolbar {
  /** All visible entries in projected order (capped by Limit when configured). */
  visible: readonly InboxListToolbarEntryID[];
  /** Visible list-column controls (`search`, `filters`, `folders`) in projected render order. */
  listOrder: readonly InboxListControlID[];
  showFilters: boolean;
  showSearch: boolean;
  showFolders: boolean;
  showSourceScopes: boolean;
  limit?: number;
}

export function projectInboxListToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedInboxListToolbar {
  if (!placements) {
    return {
      visible: BUNDLED_VISIBLE,
      listOrder: BUNDLED_LIST_ORDER,
      showFilters: true,
      showSearch: true,
      showFolders: true,
      showSourceScopes: true,
    };
  }
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === INBOX_LIST_TOOLBAR_REGION);
  if (!bucket) {
    return {
      visible: BUNDLED_VISIBLE,
      listOrder: BUNDLED_LIST_ORDER,
      showFilters: true,
      showSearch: true,
      showFolders: true,
      showSourceScopes: true,
    };
  }

  const rawVisible: InboxListToolbarEntryID[] = [];
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !KNOWN_ENTRIES.has(entry.id)) continue;
    if (entry.visibility === "pinned") {
      rawVisible.push(entry.id as InboxListToolbarEntryID);
    }
  }

  const cap = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const visible = cap !== undefined ? rawVisible.slice(0, cap) : rawVisible;
  const visibleSet = new Set<InboxListToolbarEntryID>(visible);
  const listOrder = visible.filter((id): id is InboxListControlID => LIST_CONTROL_IDS.has(id));

  return {
    visible,
    listOrder,
    showFilters: visibleSet.has(INBOX_FILTERS),
    showSearch: visibleSet.has(INBOX_SEARCH),
    showFolders: visibleSet.has(INBOX_FOLDERS),
    showSourceScopes: visibleSet.has(INBOX_SOURCE_SCOPES),
    limit: bucket.limit,
  };
}
