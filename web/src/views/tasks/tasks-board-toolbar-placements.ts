// Pure runtime projection for Core entries of `core/tasks.board-toolbar` (#28869 Phase 5-3).
// Governs `core/tasks.board-find` and `core/tasks.open-detail` under Option A per-client scopes
// (`web:regular` / `web:compact`). `module/task-workspace/board-mode` is drawn by the `tasks.page` module slot
// (`lib/ui-placements-module-slots.ts`), which reads the same entry.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { resolveRegionPlacements, type ReleasedRegionSpec } from "../../lib/ui-placements-resolve";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const TASKS_BOARD_TOOLBAR_REGION = "core/tasks.board-toolbar" satisfies WebUIPlacementRegionID;

export const TASKS_BOARD_FIND = "core/tasks.board-find" satisfies WebUIPlacementEntryID;
export const TASKS_OPEN_DETAIL = "core/tasks.open-detail" satisfies WebUIPlacementEntryID;
export const TASKS_BOARD_MODE = "module/task-workspace/board-mode" satisfies WebUIPlacementEntryID;
export const TASKS_PANORAMA = "module/task-workspace/panorama" satisfies WebUIPlacementEntryID;

export const tasksBoardToolbarPlacementBinding = {
  region: TASKS_BOARD_TOOLBAR_REGION,
  entries: {
    [TASKS_BOARD_FIND]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [TASKS_OPEN_DETAIL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [TASKS_BOARD_MODE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASKS_PANORAMA]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export type TasksBoardToolbarEntryID = keyof typeof tasksBoardToolbarPlacementBinding.entries;

const KNOWN_IDS = new Set<string>(Object.keys(tasksBoardToolbarPlacementBinding.entries));

const BUNDLED_VISIBLE: readonly TasksBoardToolbarEntryID[] = [
  TASKS_BOARD_FIND,
  TASKS_OPEN_DETAIL,
  TASKS_BOARD_MODE,
];

export interface ProjectedTasksBoardToolbar {
  visible: readonly TasksBoardToolbarEntryID[];
  showBoardFind: boolean;
  showOpenDetail: boolean;
  showBoardMode: boolean;
}

export function releasedTasksBoardToolbarSpec(): ReleasedRegionSpec<TasksBoardToolbarEntryID> {
  return {
    regionId: TASKS_BOARD_TOOLBAR_REGION,
    countRule: "none",
    entries: ([...BUNDLED_VISIBLE, TASKS_PANORAMA] as const).map((id) => ({
      id, visibility: id === TASKS_PANORAMA ? "hidden" : "pinned",
    })),
  };
}

export function projectTasksBoardToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedTasksBoardToolbar {
  const vis = new Map<string, UIPlacementVisibility>([
    [TASKS_BOARD_FIND, "pinned"],
    [TASKS_OPEN_DETAIL, "pinned"],
    [TASKS_BOARD_MODE, "pinned"],
    [TASKS_PANORAMA, "hidden"],
  ]);
  let visible: readonly TasksBoardToolbarEntryID[] = BUNDLED_VISIBLE;
  if (placements) {
    const resolved = resolveRegionPlacements(placements, formFactor, releasedTasksBoardToolbarSpec());
    if (resolved.fromServerResolved || resolved.hasBucket) {
      const adoptedIds = new Set<TasksBoardToolbarEntryID>();
      const rawVisible: TasksBoardToolbarEntryID[] = [];
      for (const entry of resolved.entries) {
        if (!KNOWN_IDS.has(entry.id)) continue;
        const id = entry.id as TasksBoardToolbarEntryID;
        adoptedIds.add(id);
        if (entry.visibility === "pinned") {
          rawVisible.push(id);
        }
      }
      if (adoptedIds.size > 0) {
        visible = rawVisible;
        const visibleSet = new Set<TasksBoardToolbarEntryID>(rawVisible);
        for (const id of adoptedIds) {
          vis.set(id, visibleSet.has(id) ? "pinned" : "hidden");
        }
      }
    }
  }
  return {
    visible,
    showBoardFind: vis.get(TASKS_BOARD_FIND) !== "hidden",
    showOpenDetail: vis.get(TASKS_OPEN_DETAIL) !== "hidden",
    showBoardMode: vis.get(TASKS_BOARD_MODE) !== "hidden",
  };
}
