// Live linked tasks for a key result. Only task ids are stored in OKR data; titles, status and the jump target
// are resolved from the shared task cache and the workspace title hydration hook. A task that is deleted or
// inaccessible resolves to a non-interactive short-id placeholder and never leaks a title or detail.
import { t } from "../../../i18n";
import {
  getCachedTaskDetail,
  taskStatusLabel,
  taskWaitWords,
  type TaskSummary,
} from "../../../features/tasks";
import { useTaskTitleHydration } from "../useTaskTitleHydration";
import { shortTaskId } from "./okr-model";

export interface OkrLinkedTasksProps {
  taskIds: readonly string[];
  manager?: string;
  owner: string;
  knownTasks?: ReadonlyMap<string, TaskSummary>;
  onSelectTask?: (id: string, manager?: string) => void;
}

export function OkrLinkedTasks({
  taskIds,
  manager,
  owner,
  knownTasks,
  onSelectTask,
}: OkrLinkedTasksProps) {
  const { hydratedById, resolveTaskTitle } = useTaskTitleHydration({
    taskIds,
    manager,
    owner,
    knownTasks,
  });

  if (taskIds.length === 0) {
    return (
      <p className="text-submeta text-ink-3" data-testid="tw-okr-kr-tasks-empty">
        {t("task-workspace.okr_kr_tasks_empty")}
      </p>
    );
  }

  return (
    <ul className="flex min-w-0 flex-col gap-1" data-testid="tw-okr-kr-tasks-list">
      {taskIds.map((id) => {
        const title = resolveTaskTitle(id, "");
        const summary = knownTasks?.get(id);
        const cached = getCachedTaskDetail(manager, id)?.detail.task;
        const task = summary ?? cached;
        const taskManager = summary?.manager || cached?.manager || manager;

        // Unknown, deleted or forbidden: the placeholder reveals only the short id and cannot be opened.
        if (!title.trim()) {
          return (
            <li key={id} className="flex min-w-0 items-center gap-2">
              <span
                className="truncate text-meta text-ink-3"
                data-testid={`tw-okr-task-placeholder-${id}`}
                data-task-id={id}
              >
                {t("task-workspace.okr_task_placeholder", { short: shortTaskId(id) })}
              </span>
            </li>
          );
        }

        const waitWords = task ? taskWaitWords(task.wait) : "";
        const status = waitWords || (task ? taskStatusLabel(task) : hydratedById[id]?.waitReason || "");

        const body = (
          <span className="flex min-w-0 flex-1 flex-col gap-0.5 text-left">
            <span className="truncate text-meta font-medium text-ink" title={title}>
              {title}
            </span>
            {status && (
              <span className="truncate text-submeta text-ink-3" data-testid={`tw-okr-task-status-${id}`}>
                {status}
              </span>
            )}
          </span>
        );

        return (
          <li key={id} className="flex min-w-0 items-center gap-2">
            {onSelectTask ? (
              <button
                type="button"
                className="tw-okr-task-link flex min-w-0 flex-1 items-center gap-2 rounded-chip px-1.5 py-1 text-left hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
                data-testid={`tw-okr-task-link-${id}`}
                onClick={() => onSelectTask(id, taskManager)}
              >
                {body}
              </button>
            ) : (
              <span className="flex min-w-0 flex-1 items-center gap-2" data-testid={`tw-okr-task-known-${id}`}>
                {body}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}
