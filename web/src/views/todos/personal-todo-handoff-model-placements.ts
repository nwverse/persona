// Pure runtime projection for `core/todos.handoff-model`: the Personal To-do hand-off bar's model, preset and
// computer picker (web/src/modules/personal-todos/PersonalTodoHandOff.tsx). Opt-in and hidden by default until the
// owner enables it in Settings › Interface layout; before placements load or on an older hub without this entry, it
// stays hidden.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const PERSONAL_TODO_HANDOFF_MODEL_REGION = "core/todos.handoff-model" satisfies WebUIPlacementRegionID;
export const PERSONAL_TODO_HANDOFF_MODEL = "module/personal-todos/handoff-model" satisfies WebUIPlacementEntryID;

export const personalTodoHandoffModelPlacementBinding = {
  region: PERSONAL_TODO_HANDOFF_MODEL_REGION,
  entries: {
    [PERSONAL_TODO_HANDOFF_MODEL]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedPersonalTodoHandoffModel {
  /** Whether a Personal to-do hand-off to a new chat offers the model, preset and computer picker. */
  shown: boolean;
}

export function projectPersonalTodoHandoffModel(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedPersonalTodoHandoffModel {
  let visibility: UIPlacementVisibility = "hidden";
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === PERSONAL_TODO_HANDOFF_MODEL_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (entry.id === PERSONAL_TODO_HANDOFF_MODEL && entry.visibility && entry.binding?.hosts.includes("web")) {
      visibility = entry.visibility;
    }
  }
  return { shown: visibility !== "hidden" };
}
