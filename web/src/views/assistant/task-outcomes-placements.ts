// Runtime projection for `core/usage.task-outcomes` (#33506).
//
// Two independent explicit choices govern this region:
//   1. `assistant.usage_task_outcomes` (default false) is the product exposure gate.
//      When it is off the section does not mount and issues no usage requests.
//   2. Placement overrides are the owner's fine-grained layout choice. An explicit
//      hidden override hides one control; pinned/more shows it.
//
// The Go catalog ships every new Core entry as `hidden` to satisfy the governance
// default-exposure rule. That recommendation baseline is the *factory* default, not a
// second runtime gate once the owner has explicitly enabled the feature via (1): the
// whole region would otherwise be unreachable on a freshly initialized hub and would
// flash visible before the placement snapshot lands. So this reader honours only the
// owner's explicit `layout.overrides` layer; the factory baseline hidden is treated as
// "no owner preference". A missing snapshot, region or entry (not-ready / older hub /
// partial layout) likewise keeps the controls reachable because the feature switch
// and the API authorization already gate the data.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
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

/**
 * Read only the owner's explicit override visibility for this region. The accepted
 * baseline and the Go recommendation carry the factory `hidden` default, which must
 * not silence a feature the owner explicitly switched on via
 * `assistant.usage_task_outcomes`; overrides are the layer a user/editor changed.
 * Scope resolution follows the same global → size → client order as projectUIPlacements,
 * with more specific scopes winning.
 */
function explicitOverrideVisibility(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): Map<string, UIPlacementVisibility> {
  const visById = new Map<string, UIPlacementVisibility>();
  if (!placements) return visById;
  const scopes = scopeLayers(webUIPlacementScope(formFactor));
  for (const scope of scopes) {
    for (const bucket of placements.layout.overrides ?? []) {
      if (bucket.scope !== scope || bucket.region_id !== TASK_OUTCOMES_REGION) continue;
      for (const entry of bucket.entries ?? []) {
        if (entry.visibility) visById.set(entry.id, entry.visibility);
      }
    }
  }
  return visById;
}

export function projectTaskOutcomes(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedTaskOutcomes {
  // No snapshot / region / entry / explicit override means the owner made no layout
  // choice: keep the control reachable behind the product switch. Only an explicit
  // owner "hidden" override hides an individual control.
  const visById = explicitOverrideVisibility(placements, formFactor);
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
