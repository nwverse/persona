// Fixed-slot SegmentedTrack view switcher shared by Core `/tasks` and the Task Workspace header
// (#19908 P4-16b). Keeping identical labels, sizing, and padding guarantees the switcher, Refresh,
// and "+ New task" stay at pixel-identical coordinates when toggling between Workspace and List.
import { t } from "../../i18n";
import { SegmentedTrack } from "../../ui/Segmented";
import "./tasks-core.css";

export type TasksViewMode = "workspace" | "basic";

export interface TasksViewSwitcherProps {
  mode: TasksViewMode;
  onChange: (next: TasksViewMode) => void;
}

export function TasksViewSwitcher({ mode, onChange }: TasksViewSwitcherProps) {
  return (
    <SegmentedTrack
      role="tablist"
      label={t("tasks-core.view_mode_label")}
      data-testid="tasks-view-switcher"
      className="tasks-view-switcher"
      thumbClassName="tasks-view-switcher-thumb"
    >
      <button
        type="button"
        role="tab"
        aria-selected={mode === "workspace"}
        data-selected={mode === "workspace" ? "true" : "false"}
        data-testid="tasks-switch-workspace"
        onClick={() => {
          if (mode !== "workspace") onChange("workspace");
        }}
        className="tasks-view-switcher-btn"
      >
        {t("tasks-core.view_workspace")}
      </button>
      <button
        type="button"
        role="tab"
        aria-selected={mode === "basic"}
        data-selected={mode === "basic" ? "true" : "false"}
        data-testid="tw-switch-basic"
        onClick={() => {
          if (mode !== "basic") onChange("basic");
        }}
        className="tasks-view-switcher-btn"
      >
        {t("tasks-core.view_list")}
      </button>
    </SegmentedTrack>
  );
}
