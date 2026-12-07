// To-dos split into Personal To-dos and Tasks (#24893): with the Task Kernel reads on for the assistant shown and the
// Personal To-dos module's page there, the sidebar lists those two pages in To-dos' place and a To-dos address opens
// the matching one; with either missing (the switch off, or the module not loaded yet) To-dos stays as it was
// (docs/web/web.md "To-dos, Personal To-dos and Tasks").
import { enabledNavItems, useModuleStates } from "../core/module-host";
import { api } from "./api";
import { itemHeaders, useShownManager } from "./manager-choice";
import { useRoster } from "./managers";
import type { Route } from "./router";
import { useStore } from "./store";

/** The Personal To-dos module's page key (its nav item, modules/personal-todos/module.ts). */
export const PERSONAL_TODOS_PAGE = "personal-todos";

/** Whether the Task Kernel reads are on for the assistant shown: its roster entry's flag, else the hub's. */
export function useTasksKernelOn(): boolean {
  const roster = useRoster();
  const shown = useShownManager();
  const hub = useStore((s) => s.features.includes("tasks_contracts_v1") || s.assistant?.tasks_kernel === true);
  const entry = roster?.managers.find((m) => m.id === shown);
  return entry ? entry.tasks_contracts_v1 === true : hub;
}

/** Whether To-dos has given way to Personal To-dos and Tasks: both pages are there to open. */
export function useTodosSplit(): boolean {
  useModuleStates();
  const tasks = useTasksKernelOn();
  return tasks && enabledNavItems().some((n) => n.key === PERSONAL_TODOS_PAGE);
}

type TodosRoute = Extract<Route, { name: "todos" }>;

/** Where a To-dos address goes once To-dos is split: a to-do to its own page, Personal To-dos' for one of its items
 *  (a task with a personal schedule stays a task) and Tasks' otherwise, the addresses the Inbox opens them at
 *  (`inboxWorkRoute`, lib/inbox-work.ts); the calendar to Personal To-dos' calendar; anything else to Tasks, where what
 *  needs the owner is. */
export async function todosSplitTarget(route: TodosRoute, signal?: AbortSignal): Promise<Route> {
  const manager = route.manager ? { manager: route.manager } : {};
  const personal = (path: string[]): Route => ({ name: "module", module: PERSONAL_TODOS_PAGE, base: PERSONAL_TODOS_PAGE, path, ...manager });
  if (route.id) return (await isPersonalItem(route.id, route.manager, signal)) ? personal(["items", route.id]) : { name: "tasks", id: route.id, ...manager };
  return route.view === "calendar" ? personal(["calendar"]) : { name: "tasks", ...manager };
}

/** Whether `id` is one of Personal To-dos' own items: the module answers 404 for one outside its checklist. Any other
 *  failure counts as a task, whose page says what went wrong. */
async function isPersonalItem(id: string, manager: string | undefined, signal?: AbortSignal): Promise<boolean> {
  try {
    const res = await api<{ item?: { schedule_only?: boolean } }>(`/modules/personal-todos/items/${encodeURIComponent(id)}`, {
      headers: itemHeaders(manager),
      signal,
    });
    return res?.item !== undefined && res.item.schedule_only !== true;
  } catch (e) {
    if (signal?.aborted) throw e;
    return false;
  }
}
