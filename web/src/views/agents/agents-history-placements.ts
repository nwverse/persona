// Pure runtime projection for `core/agents.history-actions` (#28869 Phase 5-1).
// Aligns strictly with server/internal/assistant/uiplacements/uiplacementshttp/recommendation.go.
// Preserves host-protected navigation, open/view, retry, and pagination paths on History, Archives, and Compare Runs.
// History pages have no "More" menu (`countRule: "none"`), so a region limit never removes controls.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { releasedSpecFromDefaults, resolveRegionPlacements, type ReleasedRegionSpec } from "../../lib/ui-placements-resolve";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const AGENTS_HISTORY_REGION = uIPlacementRegionID("core/agents.history-actions" satisfies WebUIPlacementRegionID);

export const AGENTS_HISTORY_FILTER = "core/agents.history-filter" satisfies WebUIPlacementEntryID;
export const AGENTS_HISTORY_RESUME = "core/agents.history-resume" satisfies WebUIPlacementEntryID;
export const AGENTS_HISTORY_REFRESH = "core/agents.history-refresh" satisfies WebUIPlacementEntryID;
export const AGENTS_HISTORY_RESTORE = "core/agents.history-restore" satisfies WebUIPlacementEntryID;
export const AGENTS_HISTORY_COMPARE_RUNS = "core/agents.history-compare-runs" satisfies WebUIPlacementEntryID;

export const AGENTS_HISTORY_ENTRY_IDS = [
  AGENTS_HISTORY_FILTER,
  AGENTS_HISTORY_RESUME,
  AGENTS_HISTORY_REFRESH,
  AGENTS_HISTORY_RESTORE,
  AGENTS_HISTORY_COMPARE_RUNS,
] as const satisfies readonly WebUIPlacementEntryID[];

export type AgentsHistoryEntryID = (typeof AGENTS_HISTORY_ENTRY_IDS)[number];

export const AGENTS_HISTORY_DEFAULTS: Readonly<Record<AgentsHistoryEntryID, UIPlacementVisibility>> = {
  [AGENTS_HISTORY_FILTER]: "pinned",
  [AGENTS_HISTORY_RESUME]: "pinned",
  [AGENTS_HISTORY_REFRESH]: "pinned",
  [AGENTS_HISTORY_RESTORE]: "pinned",
  [AGENTS_HISTORY_COMPARE_RUNS]: "more",
};

export const agentsHistoryPlacementBinding = {
  region: "core/agents.history-actions" satisfies WebUIPlacementRegionID,
  entries: AGENTS_HISTORY_DEFAULTS,
} as const;

// Kept here, not in views/ui-placements-released.ts, which would bring this file onto the first screen.
export function releasedAgentsHistorySpec(): ReleasedRegionSpec<AgentsHistoryEntryID> {
  return releasedSpecFromDefaults(
    AGENTS_HISTORY_REGION,
    "none",
    AGENTS_HISTORY_ENTRY_IDS,
    AGENTS_HISTORY_DEFAULTS,
  );
}

export interface ProjectedAgentsHistory {
  live: boolean;
  visibility: Readonly<Record<AgentsHistoryEntryID, UIPlacementVisibility>>;
  order: readonly AgentsHistoryEntryID[];
  showFilter: boolean;
  showResume: boolean;
  showRefresh: boolean;
  showRestore: boolean;
  showCompareRuns: boolean;
}

const BUNDLED_FALLBACK: ProjectedAgentsHistory = {
  live: false,
  visibility: AGENTS_HISTORY_DEFAULTS,
  order: AGENTS_HISTORY_ENTRY_IDS,
  showFilter: true,
  showResume: true,
  showRefresh: true,
  showRestore: true,
  showCompareRuns: true,
};

export function projectAgentsHistory(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedAgentsHistory {
  if (!placements) return BUNDLED_FALLBACK;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedAgentsHistorySpec());
  if (!resolved.live) return BUNDLED_FALLBACK;

  return {
    live: true,
    visibility: resolved.visibility,
    order: resolved.order,
    showFilter: resolved.visibility[AGENTS_HISTORY_FILTER] !== "hidden",
    showResume: resolved.visibility[AGENTS_HISTORY_RESUME] !== "hidden",
    showRefresh: resolved.visibility[AGENTS_HISTORY_REFRESH] !== "hidden",
    showRestore: resolved.visibility[AGENTS_HISTORY_RESTORE] !== "hidden",
    showCompareRuns: resolved.visibility[AGENTS_HISTORY_COMPARE_RUNS] !== "hidden",
  };
}
