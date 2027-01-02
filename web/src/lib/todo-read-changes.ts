// Open detail and search surfaces listen independently of the list's validators.
type Change = { id: string; manager?: string } | "detail" | "reset" | undefined;
const listeners = new Set<(change: Change) => void>();

export function onTodoReadsChanged(listener: (change: Change) => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function todoReadsChanged(change?: Change) {
  listeners.forEach((listener) => listener(change));
}

// A foreground page can release the cold sidebar as soon as its own read settles.
export type TaskPage = "task-workspace" | "personal-todos";
const pages = new Set<(page: TaskPage) => void>();

export function onTaskPageSettled(listener: (page: TaskPage) => void) {
  pages.add(listener);
  return () => { pages.delete(listener); };
}

export function taskPageSettled(page: TaskPage) {
  pages.forEach((listener) => listener(page));
}
