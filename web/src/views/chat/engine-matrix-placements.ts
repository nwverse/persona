// Whether a gateway's engines × models show as one matrix (HarnessMatrix.tsx, docs/integrations/launchers.md "The
// matrix"). It is an optional view: without it, and on a hub that does not list the placement, each engine keeps a row
// of its own.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const MODEL_PICKER_VIEWS_REGION = "core/model.picker-views" satisfies WebUIPlacementRegionID;

export const MODEL_ENGINE_MATRIX = "core/model.engine-matrix" satisfies WebUIPlacementEntryID;

export const engineMatrixPlacementBinding = {
  region: MODEL_PICKER_VIEWS_REGION,
  entries: {
    [MODEL_ENGINE_MATRIX]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedModelPickerViews {
  showEngineMatrix: boolean;
}

export function projectModelPickerViews(placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor): ProjectedModelPickerViews {
  const visibility = new Map<string, UIPlacementVisibility>();
  const buckets = placements ? projectUIPlacements(placements.layout, placements.recommendation, webUIPlacementScope(formFactor)) : [];
  for (const entry of buckets.find((item) => item.region_id === MODEL_PICKER_VIEWS_REGION)?.entries ?? []) {
    if (entry.binding?.hosts.includes("web") && entry.visibility) visibility.set(entry.id, entry.visibility);
  }
  return { showEngineMatrix: visibility.get(MODEL_ENGINE_MATRIX) === "pinned" };
}
