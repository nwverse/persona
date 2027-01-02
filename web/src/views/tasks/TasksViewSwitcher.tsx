// Fixed-slot SegmentedTrack view switcher shared by Core `/tasks` and the Task Workspace header
// (#19908 P4-16b). Keeping identical labels, sizing, and padding guarantees the switcher, Refresh,
// and "+ New task" stay at pixel-identical coordinates when toggling between Workspace, List, and By request.
import { useEffect, useMemo, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { ONE_PANE, useMedia } from "../../lib/viewport";
import { onSegmentKey, SegmentedTrack } from "../../ui/Segmented";
import { projectTasksBoardToolbar, TASKS_BOARD_MODE } from "./tasks-board-toolbar-placements";
import "./tasks-core.css";

export type TasksViewMode = "workspace" | "basic" | "request";

export const TASKS_VIEW_KEY = "persona.tasks.view";

const viewListeners = new Set<() => void>();

export function readTasksViewPref(): TasksViewMode {
  try { const raw = localStorage.getItem(TASKS_VIEW_KEY); if (raw === "basic" || raw === "request") return raw; } catch {}
  return "workspace";
}

export function chooseTasksViewMode(next: TasksViewMode): void {
  try { if (next === "workspace") localStorage.removeItem(TASKS_VIEW_KEY); else localStorage.setItem(TASKS_VIEW_KEY, next); } catch {}
  viewListeners.forEach((listener) => listener());
}

const subscribeTasksViewPref = (listener: () => void) => { viewListeners.add(listener); return () => viewListeners.delete(listener); };

export function useTasksViewPref(): [TasksViewMode, (next: TasksViewMode) => void] {
  return [useSyncExternalStore<TasksViewMode>(subscribeTasksViewPref, readTasksViewPref, () => "workspace"), chooseTasksViewMode];
}

export interface TasksViewSwitcherProps {
  mode: TasksViewMode;
  onChange: (next: TasksViewMode) => void;
}

// A choice made with the keyboard swaps the page, and this switcher with it: the new page's switcher takes the focus.
let keyboardChoice = false;

/** Which view of the tasks the page shows: a value picked in a radio group (Segmented), not a tab bar (#24539). */
export function TasksViewSwitcher({ mode, onChange }: TasksViewSwitcherProps) {
  useEffect(() => {
    if (!keyboardChoice) return;
    keyboardChoice = false;
    document.querySelector<HTMLElement>('[data-testid="tasks-view-switcher"] [aria-checked="true"]')?.focus();
  }, []);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const boardPlacement = useMemo(
    () => projectTasksBoardToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const modes: readonly TasksViewMode[] = boardPlacement.showBoardMode ? ["workspace", "basic", "request"] : ["workspace", "basic"];
  const choose = (next: TasksViewMode) => {
    if (next !== mode) onChange(next);
  };
  const key = (e: React.KeyboardEvent<HTMLElement>, i: number) =>
    onSegmentKey(e, i, modes.length, (j) => {
      const target = modes[j]!;
      keyboardChoice = target !== mode;
      choose(target);
    });
  return (
    <SegmentedTrack
      role="radiogroup"
      label={t("tasks-core.view_mode_label")}
      data-testid="tasks-view-switcher"
      className="tasks-view-switcher"
      thumbClassName="tasks-view-switcher-thumb"
    >
      {/* module-owned Task Workspace view mode toggle (pending in task-workspace module) */}
      <button
        type="button"
        role="radio"
        aria-checked={mode === "workspace"}
        tabIndex={mode === "workspace" ? 0 : -1}
        data-selected={mode === "workspace" ? "true" : "false"}
        data-testid="tasks-switch-workspace"
        onClick={() => choose("workspace")}
        onKeyDown={(e) => key(e, 0)}
        className="tasks-view-switcher-btn"
      >
        {t("tasks-core.view_workspace")}
      </button>
      {/* switches back to the Core flat task list */}
      <button
        type="button"
        role="radio"
        aria-checked={mode === "basic"}
        tabIndex={mode === "basic" ? 0 : -1}
        data-selected={mode === "basic" ? "true" : "false"}
        data-testid="tw-switch-basic"
        onClick={() => choose("basic")}
        onKeyDown={(e) => key(e, 1)}
        className="tasks-view-switcher-btn"
      >
        {t("tasks-core.view_list")}
      </button>
      {boardPlacement.showBoardMode && (
        <button
          type="button"
          role="radio"
          data-ui-placement={TASKS_BOARD_MODE}
          aria-checked={mode === "request"}
          tabIndex={mode === "request" ? 0 : -1}
          data-selected={mode === "request" ? "true" : "false"}
          data-testid="tasks-switch-request"
          onClick={() => choose("request")}
          onKeyDown={(e) => key(e, 2)}
          className="tasks-view-switcher-btn"
        >
          {t("tasks-core.view_request")}
        </button>
      )}
    </SegmentedTrack>
  );
}
