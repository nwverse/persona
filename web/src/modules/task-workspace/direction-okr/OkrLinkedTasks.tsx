// Live linked tasks for a key result. OKR data stores only task ids; titles/status/navigation come exclusively
// from (a) the current workspace scope's taskById prop, or (b) a successful live detail read for the current scope.
// A refresh, an identity change or a change in the visible task set starts a new scope: earlier details stop
// rendering in that same render and must be read again under the current authorization.
// Historical detail/list caches are deliberately never read: a task removed from the current scope, deleted or
// unauthorized resolves to a non-interactive short-id placeholder and must not reveal an old cached title.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import {
  readTaskDetail,
  taskStatusLabel,
  taskWaitWords,
  type TaskDetailRow,
  type TaskSummary,
} from "../../../features/tasks";
import { shortTaskId } from "./okr-model";

export interface OkrLinkedTasksProps {
  taskIds: readonly string[];
  manager?: string;
  owner: string;
  /** Changes on every refresh of the direction; details read before it are no longer trusted. */
  refreshTick: number;
  /** Current visible-task map from the workspace canvas; the only prop-side title source. */
  knownTasks?: ReadonlyMap<string, TaskSummary>;
  onSelectTask?: (id: string, manager?: string) => void;
}

export function OkrLinkedTasks({
  taskIds,
  manager,
  owner,
  refreshTick,
  knownTasks,
  onSelectTask,
}: OkrLinkedTasksProps) {
  const uniqueIds = useMemo(() => {
    const uniq: string[] = [];
    const seen = new Set<string>();
    for (const raw of taskIds) {
      const id = raw.trim();
      if (!id || seen.has(id)) continue;
      seen.add(id);
      uniq.push(id);
    }
    return uniq;
  }, [taskIds]);
  // The parent may rebuild the map without changing what is visible, so the scope compares ids, not map identity.
  const visibleKey = useMemo(
    () =>
      JSON.stringify(
        [...(knownTasks?.entries() ?? [])]
          .filter(([, task]) => task.title?.trim())
          .map(([id]) => id)
          .sort(),
      ),
    [knownTasks],
  );
  const missingKey = JSON.stringify(uniqueIds.filter((id) => !knownTasks?.get(id)?.title?.trim()));
  const scopeKey = JSON.stringify([owner, manager ?? "", refreshTick, visibleKey, missingKey]);

  // Details carry the scope they were read in, so a stale one is unusable before any effect runs.
  const [live, setLive] = useState<{ scope: string; byId: Record<string, TaskDetailRow> }>({ scope: "", byId: {} });
  const liveById = live.scope === scopeKey ? live.byId : {};

  useEffect(() => {
    const ac = new AbortController();
    for (const id of JSON.parse(missingKey) as string[]) {
      // Never join a read that started before this scope: its answer may predate a deletion or a lost permission.
      readTaskDetail(id, { manager, owner, signal: ac.signal, dedupe: false })
        .then((res) => {
          if (ac.signal.aborted) return;
          setLive((prev) => ({
            scope: scopeKey,
            byId: { ...(prev.scope === scopeKey ? prev.byId : {}), [id]: res.task },
          }));
        })
        .catch(() => {
          // Deleted, forbidden or unknown: the placeholder stays until the next scope.
        });
    }
    return () => ac.abort();
  }, [scopeKey, missingKey, manager, owner]);

  if (uniqueIds.length === 0) {
    return (
      <p className="text-submeta text-ink-3" data-testid="tw-okr-kr-tasks-empty">
        {t("task-workspace.okr_kr_tasks_empty")}
      </p>
    );
  }

  return (
    <ul className="flex min-w-0 flex-col gap-1" data-testid="tw-okr-kr-tasks-list">
      {uniqueIds.map((id) => {
        const known = knownTasks?.get(id);
        const live = liveById[id];
        const title = known?.title?.trim() || live?.title?.trim() || "";

        // Unknown, deleted or forbidden: the placeholder reveals only the short id and cannot be opened.
        if (!title) {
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

        const task = known ?? live;
        const taskManager = known?.manager || live?.manager || manager;
        const waitWords = task ? taskWaitWords(task.wait) : "";
        const status = waitWords || (task ? taskStatusLabel(task) : "");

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
