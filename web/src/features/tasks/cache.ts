// Lightweight in-memory cache and pure helpers for Core Task Kernel views (#19908).
// Never stores or requests workspace `board` projections. Keyed by (manager, id)
// and cleared automatically whenever auth credentials change.

import { onCredentialChange } from "../../lib/api";
import { defaultManager } from "../../lib/manager-choice";
import type {
  CoreTaskPhase,
  CoreTaskWait,
  TaskDetailsResponse,
  TaskListCounts,
  TaskSummary,
  TaskTimeline,
  TaskWritten,
} from "./types";
import { parseCoreTaskPhase, parseTaskWaitKind } from "./types";

export type TaskListFilter = "active" | "needs_you" | "done";

export interface TaskListCacheEntry {
  tasks: TaskSummary[];
  counts: TaskListCounts;
  nextCursor?: string;
  etag?: string;
  revision?: string;
  fetchedAt: number;
}

export interface TaskDetailCacheEntry {
  detail: TaskDetailsResponse;
  timeline?: TaskTimeline;
  fetchedAt: number;
}

const listCache = new Map<string, TaskListCacheEntry>();
const detailCache = new Map<string, TaskDetailCacheEntry>();
const listeners = new Set<() => void>();

function notify() {
  listeners.forEach((l) => l());
}

/** Composite identity key for one task across managers. */
export function taskCompositeKey(manager: string | undefined, id: string): string {
  return `${manager || defaultManager()}\u0000${id}`;
}

/** Scope key for a manager's flat list cache ("" = merged default scope). */
export function listScopeKey(manager?: string): string {
  return manager?.trim() || "";
}

export function subscribeTaskCache(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function getCachedTaskList(manager?: string): TaskListCacheEntry | undefined {
  return listCache.get(listScopeKey(manager));
}

export function setCachedTaskList(
  manager: string | undefined,
  entry: TaskListCacheEntry,
  mode: "replace" | "append" = "replace",
): TaskListCacheEntry {
  const key = listScopeKey(manager);
  let next = entry;
  if (mode === "append") {
    const prev = listCache.get(key);
    if (prev) {
      const seen = new Set(prev.tasks.map((item) => taskCompositeKey(item.manager, item.id)));
      const merged = [...prev.tasks];
      for (const row of entry.tasks) {
        const rk = taskCompositeKey(row.manager, row.id);
        if (!seen.has(rk)) {
          seen.add(rk);
          merged.push(row);
        }
      }
      next = {
        ...entry,
        tasks: merged,
        // Keep the first page's ETag/revision for revalidation, update cursor to latest page.
        etag: prev.etag ?? entry.etag,
        revision: entry.revision ?? prev.revision,
      };
    }
  }
  listCache.set(key, next);
  notify();
  return next;
}

export function getCachedTaskDetail(manager: string | undefined, id: string): TaskDetailCacheEntry | undefined {
  return detailCache.get(taskCompositeKey(manager, id));
}

export function setCachedTaskDetail(
  manager: string | undefined,
  id: string,
  detail: TaskDetailsResponse,
  timeline?: TaskTimeline,
): TaskDetailCacheEntry {
  const effectiveManager = detail.task.manager || manager || defaultManager();
  const key = taskCompositeKey(effectiveManager, id);
  const prev = detailCache.get(key);
  const entry: TaskDetailCacheEntry = {
    detail,
    timeline: timeline ?? prev?.timeline,
    fetchedAt: Date.now(),
  };
  detailCache.set(key, entry);
  // Keep any matching summary row in sync with fresh title/phase/wait/updated_at.
  for (const [scopeKey, cachedList] of listCache) {
    const idx = cachedList.tasks.findIndex((row) => taskCompositeKey(row.manager, row.id) === key);
    if (idx >= 0) {
      const updatedTasks = cachedList.tasks.slice();
      updatedTasks[idx] = {
        id: detail.task.id,
        manager: detail.task.manager,
        title: detail.task.title,
        phase: detail.task.phase,
        updated_at: detail.task.updated_at,
        ...(detail.task.wait ? { wait: detail.task.wait } : {}),
      };
      listCache.set(scopeKey, { ...cachedList, tasks: updatedTasks });
    }
  }
  notify();
  return entry;
}

export function setCachedTaskTimeline(manager: string | undefined, id: string, timeline: TaskTimeline): void {
  const key = taskCompositeKey(manager, id);
  const prev = detailCache.get(key);
  if (!prev) return;
  detailCache.set(key, { ...prev, timeline });
  notify();
}

export function applyTaskWrittenToCache(written: TaskWritten): void {
  const key = taskCompositeKey(written.manager, written.id);
  const prevDetail = detailCache.get(key);
  if (prevDetail) {
    const isDone = Boolean(written.done_at);
    const nextPhase: CoreTaskPhase = isDone
      ? (prevDetail.detail.task.phase === "cancelled" ? "cancelled" : "done")
      : (prevDetail.detail.task.phase === "done" || prevDetail.detail.task.phase === "cancelled" ? "idle" : prevDetail.detail.task.phase);
    detailCache.set(key, {
      ...prevDetail,
      detail: {
        ...prevDetail.detail,
        task: {
          ...prevDetail.detail.task,
          title: written.title,
          notes: written.notes,
          updated_at: written.updated_at,
          done_at: written.done_at ?? null,
          reopened_at: written.reopened_at ?? null,
          seen_at: written.seen_at ?? null,
          quiet: written.quiet,
          phase: nextPhase,
          ...(written.external_run !== undefined ? { external_run: written.external_run } : {}),
        },
      },
    });
  }
  for (const [scopeKey, cachedList] of listCache) {
    const idx = cachedList.tasks.findIndex((row) => taskCompositeKey(row.manager, row.id) === key);
    if (idx >= 0) {
      const prevRow = cachedList.tasks[idx]!;
      const nextPhase: CoreTaskPhase = written.done_at
        ? (prevRow.phase === "cancelled" ? "cancelled" : "done")
        : (prevRow.phase === "done" || prevRow.phase === "cancelled" ? "idle" : prevRow.phase);
      const updatedTasks = cachedList.tasks.slice();
      updatedTasks[idx] = {
        ...prevRow,
        title: written.title,
        updated_at: written.updated_at,
        phase: nextPhase,
      };
      listCache.set(scopeKey, { ...cachedList, tasks: updatedTasks });
    }
  }
  notify();
}

export function removeTaskFromCache(manager: string | undefined, id: string): void {
  const key = taskCompositeKey(manager, id);
  detailCache.delete(key);
  for (const [scopeKey, cachedList] of listCache) {
    const nextTasks = cachedList.tasks.filter((row) => taskCompositeKey(row.manager, row.id) !== key);
    if (nextTasks.length !== cachedList.tasks.length) {
      listCache.set(scopeKey, { ...cachedList, tasks: nextTasks });
    }
  }
  notify();
}

export function clearTaskCache(): void {
  listCache.clear();
  detailCache.clear();
  notify();
}

onCredentialChange(() => {
  clearTaskCache();
});

export function isTerminalTaskPhase(phase: string): boolean {
  const parsed = parseCoreTaskPhase(phase);
  return parsed === "done" || parsed === "cancelled";
}

export function isNeedsYouTaskPhase(phase: string): boolean {
  const parsed = parseCoreTaskPhase(phase);
  return parsed === "needs_you" || parsed === "pending_review";
}

/** Filters flat Core task summaries by filter bucket and search text. */
export function filterTaskSummaries(
  tasks: readonly TaskSummary[],
  filter: TaskListFilter,
  query: string,
): TaskSummary[] {
  const q = query.trim().toLowerCase();
  return tasks.filter((task) => {
    if (filter === "done") {
      if (!isTerminalTaskPhase(task.phase)) return false;
    } else if (filter === "needs_you") {
      if (!isNeedsYouTaskPhase(task.phase)) return false;
    } else {
      if (isTerminalTaskPhase(task.phase)) return false;
    }
    if (!q) return true;
    const hay = [task.title, task.id, task.manager, task.wait?.reason ?? "", task.wait?.kind ?? ""]
      .join(" ")
      .toLowerCase();
    return hay.includes(q);
  });
}

export type TaskPhaseTone = "attention" | "green" | "orange" | "ai" | "muted";

export function taskPhaseTone(phase: string): TaskPhaseTone {
  const parsed = parseCoreTaskPhase(phase);
  switch (parsed) {
    case "needs_you":
      return "attention";
    case "working":
    case "done":
      return "green";
    case "waiting":
      return "orange";
    case "pending_review":
      return "ai";
    default:
      return "muted";
  }
}

export function taskWaitKey(wait: CoreTaskWait | undefined): string | null {
  if (!wait) return null;
  const parsed = parseTaskWaitKind(wait.kind);
  return typeof parsed === "string" ? parsed : "unknown";
}
