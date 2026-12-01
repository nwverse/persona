import { api, ApiError, enc } from "./api";
import { ownerHeaders } from "./manager-choice";
import type { TodoRound, TodoTimeline } from "./todo-view-wire";

const TIMELINE_PAGE_LIMIT = 100;

export interface TodoTimelineReadOptions {
  signal?: AbortSignal;
  manager?: string;
  before?: string;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isEntry(value: unknown): boolean {
  if (!isRecord(value) || typeof value.id !== "string" || typeof value.type !== "string" || typeof value.at !== "string") return false;
  if (!isRecord(value.actor) || typeof value.actor.kind !== "string") return false;
  if (value.line !== undefined && (!isRecord(value.line) || (value.line.args !== undefined && !isRecord(value.line.args)))) return false;
  return true;
}

function isRound(value: unknown): value is TodoRound {
  if (!isRecord(value) || typeof value.id !== "string" || typeof value.kind !== "string" || typeof value.at !== "string") return false;
  if (!Array.isArray(value.entries) || !value.entries.every(isEntry)) return false;
  return value.header === undefined || isEntry(value.header);
}

function normalizeTimeline(raw: unknown): TodoTimeline {
  if (!isRecord(raw) || !Array.isArray(raw.rounds)) return { rounds: [] };
  return {
    rounds: raw.rounds.filter(isRound),
    ...(raw.more === true ? { more: true } : {}),
  };
}

function query(before?: string): Record<string, string> {
  return { limit: String(TIMELINE_PAGE_LIMIT), ...(before ? { before } : {}) };
}

/**
 * Reads a to-do's full round history, following the hub's oldest-first pages until `more` is false. A hub that predates
 * the route is represented as null so the UI can hide itself without a banner or console error; network and service
 * failures remain retryable.
 */
export async function fetchTodoTimeline(
  todoId: string,
  signal?: AbortSignal,
  options: Omit<TodoTimelineReadOptions, "signal"> = {},
): Promise<TodoTimeline | null> {
  const path = `/todos/${enc(todoId)}/timeline`;
  const headers = ownerHeaders(options.manager);
  let before = options.before;
  let restartedAfterMissingRound = false;
  const rounds: TodoRound[] = [];

  try {
    for (;;) {
      const raw = await api<unknown>(path, { query: query(before), headers, signal });
      const page = normalizeTimeline(raw);
      rounds.push(...page.rounds);
      if (!page.more || page.rounds.length === 0) return { rounds };
      before = page.rounds[0].id;
    }
  } catch (error) {
    if (error instanceof ApiError && (error.status === 404 || error.status === 501)) return null;
    // A paging cursor can expire while the to-do gains newer rounds. Read the latest page once, then continue paging.
    if (error instanceof ApiError && error.status === 409 && error.code === "round_not_found" && before && !restartedAfterMissingRound) {
      restartedAfterMissingRound = true;
      before = undefined;
      return fetchTodoTimeline(todoId, signal, { ...options });
    }
    throw error;
  }
}
