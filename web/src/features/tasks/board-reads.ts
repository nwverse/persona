import type { TodoBoardProjection, TodoBoardRead } from "../../lib/todo-board-wire";
import { api, credentialOwner } from "../../lib/api";
import { shownManager, stampedHeaders, sameManager } from "../../lib/manager-choice";
import { applyScopedTodoBoard, getState } from "../../lib/store";
import { currentRoster } from "../../lib/managers";
import { TODO_LIST_CLOSED_LIMIT } from "../../lib/todos";
import { moduleFeatureEnabled, TASK_WORKSPACE_MODULE_FEATURE } from "../../lib/todo-domain-wire";

export { applyTodoCountDelta } from "./board-local";

let requested: { manager: string; source: TodoBoardProjection } | undefined;

/**
 * Whether the named manager serves the Task Workspace module. A roster row that publishes the `modules` marker is
 * authoritative for that assistant: an explicit list without the flag means the module is switched off there, and the
 * scoped board must not detour to the legacy `/todos` ledger. A row without module flags (an older hub, or a roster that
 * has not arrived) falls back to the aggregate hello, which is the N-1 compatibility case.
 */
function workspaceModuleState(manager: string, features: readonly string[]): "on" | "off" | "unknown" {
  const entry = currentRoster()?.managers.find((item) => sameManager(item.id, manager));
  if (Array.isArray(entry?.module_features)) {
    return entry.module_features.includes(TASK_WORKSPACE_MODULE_FEATURE) ? "on" : "off";
  }
  return moduleFeatureEnabled(features, TASK_WORKSPACE_MODULE_FEATURE) ? "on" : "unknown";
}

/** The merged list contains all managers' totals. The shown assistant's counts need its own projection. On a hub that
 *  advertises the Task Workspace module for the target manager the strict read fetches `/modules/task-workspace/board`
 *  (the same TodoBoardProjection shape); an older hub without module flags keeps the legacy
 *  `/todos?fields=list` scoped envelope. When the target explicitly switched the module off, keep the previous/local
 *  projection instead of reading the legacy list. A transient or absent route keeps the previous projection. */
export async function refreshScopedTodoBoard(manager: string, source: TodoBoardProjection) {
  if (getState().boardsByManager || getState().todoBoard !== source) return;
  if (requested?.manager === manager && requested.source === source) return;
  const workspaceDomain = workspaceModuleState(manager, getState().features);
  if (workspaceDomain === "off") return;
  const request = requested = { manager, source };
  const owner = credentialOwner();
  try {
    let board: TodoBoardProjection | null | undefined;
    let countRevision: string | null | undefined;
    if (workspaceDomain === "on") {
      board = await api<TodoBoardProjection>("/modules/task-workspace/board", { headers: stampedHeaders(manager) });
    } else {
      const answer = await api<TodoBoardRead>("/todos", {
        query: { closed_limit: TODO_LIST_CLOSED_LIMIT, fields: "list" }, headers: stampedHeaders(manager),
      });
      board = answer.board ?? null;
      countRevision = answer.count_revision;
    }
    if (requested !== request) return;
    if (getState().todoBoard === source && shownManager() === manager && credentialOwner() === owner) {
      applyScopedTodoBoard({ manager, board: board ?? null, countRevision }, source);
      return;
    }
  } catch {
    // Keep the previous projection for this assistant on a transient failure or a hub without the route.
  }
  if (requested === request) requested = undefined;
}
