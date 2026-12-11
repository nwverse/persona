// Pure runtime projection for `core/composer.status-bar` (#28869 Phase 8-2).
// Lives in its own lazy-only module imported by AgentStatusLine so the cold first screen pays 0 B.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const COMPOSER_STATUS_BAR_REGION = "core/composer.status-bar" satisfies WebUIPlacementRegionID;

export const COMPOSER_STATUS_SOURCE = "core/composer.status-source" satisfies WebUIPlacementEntryID;
export const COMPOSER_STATUS_WORKSPACE = "core/composer.status-workspace" satisfies WebUIPlacementEntryID;
export const COMPOSER_STATUS_QUOTA = "core/composer.status-quota" satisfies WebUIPlacementEntryID;

export const composerStatusBarPlacementBinding = {
  region: COMPOSER_STATUS_BAR_REGION,
  entries: {
    [COMPOSER_STATUS_SOURCE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [COMPOSER_STATUS_WORKSPACE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [COMPOSER_STATUS_QUOTA]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type ComposerStatusBarEntryID = keyof typeof composerStatusBarPlacementBinding.entries;

const BUNDLED_ORDER: readonly ComposerStatusBarEntryID[] = [
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
  COMPOSER_STATUS_QUOTA,
];
const KNOWN_IDS = new Set<string>(BUNDLED_ORDER);

export interface ProjectedComposerStatusBar {
  live: boolean;
  showSource: boolean;
  showWorkspace: boolean;
  showQuota: boolean;
  /** Visible status-bar entries in projected order. */
  order: readonly ComposerStatusBarEntryID[];
}

export const DEFAULT_COMPOSER_STATUS_BAR: ProjectedComposerStatusBar = {
  live: false,
  showSource: true,
  showWorkspace: true,
  showQuota: true,
  order: BUNDLED_ORDER,
};

export function projectComposerStatusBar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedComposerStatusBar {
  if (!placements) return DEFAULT_COMPOSER_STATUS_BAR;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === COMPOSER_STATUS_BAR_REGION);
  if (!bucket?.entries?.length) return DEFAULT_COMPOSER_STATUS_BAR;

  const visById = new Map<string, UIPlacementVisibility>();
  const present: ComposerStatusBarEntryID[] = [];
  for (const entry of bucket.entries) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility || !KNOWN_IDS.has(entry.id)) continue;
    visById.set(entry.id, entry.visibility);
    present.push(entry.id as ComposerStatusBarEntryID);
  }
  if (!present.length) return DEFAULT_COMPOSER_STATUS_BAR;

  const order: ComposerStatusBarEntryID[] = [];
  const emitted = new Set<string>();
  let cursor = 0;
  for (const id of BUNDLED_ORDER) {
    if (visById.has(id)) {
      while (cursor < present.length) {
        const nextId = present[cursor++]!;
        if (emitted.has(nextId)) continue;
        emitted.add(nextId);
        if (visById.get(nextId) !== "hidden") order.push(nextId);
        break;
      }
    } else if (!emitted.has(id)) {
      emitted.add(id);
      order.push(id);
    }
  }
  for (const nextId of present) {
    if (!emitted.has(nextId)) {
      emitted.add(nextId);
      if (visById.get(nextId) !== "hidden") order.push(nextId);
    }
  }

  return {
    live: true,
    showSource: visById.get(COMPOSER_STATUS_SOURCE) !== "hidden",
    showWorkspace: visById.get(COMPOSER_STATUS_WORKSPACE) !== "hidden",
    showQuota: visById.get(COMPOSER_STATUS_QUOTA) !== "hidden",
    order,
  };
}
