// Runtime projection for `core/usage.task-outcomes` (#33506).
// Mirrors usage-popover-placements.ts: the Go catalog is the trusted default
// (new Core entries default hidden); the owner switch assistant.usage_task_outcomes
// remains the product gate. A missing region (older hub) falls back to the bundled
// controls, but the section itself is absent unless the task-outcomes API exists.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes" satisfies WebUIPlacementRegionID;

export const TASK_OUTCOMES_FILTER_ALL = "core/usage.task-outcomes.filter-all" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_FILTER_UPGRADED = "core/usage.task-outcomes.filter-upgraded" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_FILTER_UNKNOWN = "core/usage.task-outcomes.filter-unknown" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_FILTER_OPEN = "core/usage.task-outcomes.filter-open" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_NATURE = "core/usage.task-outcomes.nature-filter" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_TYPE_FILTER = "core/usage.task-outcomes.type-filter" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_OPEN_DETAIL = "core/usage.task-outcomes.open-detail" satisfies WebUIPlacementEntryID;

export const taskOutcomesPlacementBinding = {
  region: TASK_OUTCOMES_REGION,
  entries: {
    [TASK_OUTCOMES_FILTER_ALL]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_FILTER_UPGRADED]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_FILTER_UNKNOWN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_FILTER_OPEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_NATURE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_TYPE_FILTER]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_OPEN_DETAIL]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedTaskOutcomes {
  filterAllVisible: boolean;
  filterUpgradedVisible: boolean;
  filterUnknownVisible: boolean;
  filterOpenVisible: boolean;
  natureVisible: boolean;
  typeFilterVisible: boolean;
  openDetailVisible: boolean;
}

const ALL_FIELDS: readonly (keyof ProjectedTaskOutcomes)[] = [
  "filterAllVisible",
  "filterUpgradedVisible",
  "filterUnknownVisible",
  "filterOpenVisible",
  "natureVisible",
  "typeFilterVisible",
  "openDetailVisible",
];

// No projection store / region: keep the bundled controls usable for the local
// development and mock paths. The trusted Go default is hidden once the region exists.
export const DEFAULT_TASK_OUTCOMES: ProjectedTaskOutcomes = {
  filterAllVisible: true,
  filterUpgradedVisible: true,
  filterUnknownVisible: true,
  filterOpenVisible: true,
  natureVisible: true,
  typeFilterVisible: true,
  openDetailVisible: true,
};

export function projectTaskOutcomes(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedTaskOutcomes {
  if (!placements) return DEFAULT_TASK_OUTCOMES;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === TASK_OUTCOMES_REGION);
  if (!bucket) return DEFAULT_TASK_OUTCOMES;
  const visById = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (entry.binding?.hosts.includes("web") && entry.visibility) visById.set(entry.id, entry.visibility);
  }
  return {
    filterAllVisible: visById.get(TASK_OUTCOMES_FILTER_ALL) !== "hidden",
    filterUpgradedVisible: visById.get(TASK_OUTCOMES_FILTER_UPGRADED) !== "hidden",
    filterUnknownVisible: visById.get(TASK_OUTCOMES_FILTER_UNKNOWN) !== "hidden",
    filterOpenVisible: visById.get(TASK_OUTCOMES_FILTER_OPEN) !== "hidden",
    natureVisible: visById.get(TASK_OUTCOMES_NATURE) !== "hidden",
    typeFilterVisible: visById.get(TASK_OUTCOMES_TYPE_FILTER) !== "hidden",
    openDetailVisible: visById.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden",
  };
}

export function taskOutcomesFieldForEntry(entry: string): keyof ProjectedTaskOutcomes | null {
  switch (entry) {
    case TASK_OUTCOMES_FILTER_ALL: return "filterAllVisible";
    case TASK_OUTCOMES_FILTER_UPGRADED: return "filterUpgradedVisible";
    case TASK_OUTCOMES_FILTER_UNKNOWN: return "filterUnknownVisible";
    case TASK_OUTCOMES_FILTER_OPEN: return "filterOpenVisible";
    case TASK_OUTCOMES_NATURE: return "natureVisible";
    case TASK_OUTCOMES_TYPE_FILTER: return "typeFilterVisible";
    case TASK_OUTCOMES_OPEN_DETAIL: return "openDetailVisible";
    default: return null;
  }
}

export { ALL_FIELDS };
