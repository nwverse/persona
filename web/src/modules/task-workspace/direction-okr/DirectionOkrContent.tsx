// Mutual-exclusion content for the single `core/tasks.direction-okr` placement host. The host owns the visibility
// gate and the placement attribute; this component only selects the global overview or the selected-direction section
// so the slot never mounts two placement entries or adds a second slot.
import type { TaskSummary } from "../../../features/tasks";
import { DirectionOkrOverview } from "./DirectionOkrOverview";
import { DirectionOkrSection } from "./DirectionOkrSection";

export interface DirectionOkrContentProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  taskById?: ReadonlyMap<string, TaskSummary>;
  onSelectTask?: (id: string, manager?: string) => void;
  onSelectDirection: (directionId: string) => void;
  "data-ui-placement"?: string;
}

export function DirectionOkrContent({
  directionId,
  directionLabel,
  manager,
  owner,
  canWrite,
  refreshTick,
  taskById,
  onSelectTask,
  onSelectDirection,
  "data-ui-placement": dataUiPlacement,
}: DirectionOkrContentProps) {
  if (directionId) {
    return (
      <DirectionOkrSection
        data-ui-placement={dataUiPlacement}
        directionId={directionId}
        directionLabel={directionLabel}
        manager={manager}
        owner={owner}
        canWrite={canWrite}
        refreshTick={refreshTick}
        taskById={taskById}
        onSelectTask={onSelectTask}
      />
    );
  }
  return (
    <DirectionOkrOverview
      data-ui-placement={dataUiPlacement}
      manager={manager}
      owner={owner}
      refreshTick={refreshTick}
      onSelectDirection={onSelectDirection}
    />
  );
}
