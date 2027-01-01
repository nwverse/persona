// Registered UI placement host for `core/tasks.direction-okr` (`module/task-workspace/direction-okr`, #39544).
// Renders the lightweight direction OKR and independent metrics by default while the opt-in task-workspace module
// is enabled, and hides it immediately when the user overrides the placement to hidden in Settings › Interface Layout.
import type { TaskSummary } from "../../../features/tasks";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { TASKS_DIRECTION_OKR, projectTasksDirectionOkr } from "../../../views/tasks/tasks-direction-okr-placements";
import { DirectionOkrSection } from "./DirectionOkrSection";

export interface DirectionOkrSlotProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  compact?: boolean;
  taskById?: ReadonlyMap<string, TaskSummary>;
  onSelectTask?: (id: string, manager?: string) => void;
}

export function DirectionOkrSlot({
  directionId,
  directionLabel,
  manager,
  owner,
  canWrite,
  refreshTick,
  compact = false,
  taskById,
  onSelectTask,
}: DirectionOkrSlotProps) {
  const placements = usePublicUIPlacements();
  const okrPlacement = projectTasksDirectionOkr(placements, compact ? "compact" : "regular");

  return (
    <>
      {okrPlacement.shown && (
        <DirectionOkrSection
          data-ui-placement={TASKS_DIRECTION_OKR}
          directionId={directionId}
          directionLabel={directionLabel}
          manager={manager}
          owner={owner}
          canWrite={canWrite}
          refreshTick={refreshTick}
          taskById={taskById}
          onSelectTask={onSelectTask}
        />
      )}
    </>
  );
}
