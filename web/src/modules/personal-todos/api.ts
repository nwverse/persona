// API client and pure helpers for the Personal To-dos module (/api/v1/modules/personal-todos/*).
// Kept inside src/modules/personal-todos so zero bytes load on the first screen when the module is off.
import { api, enc } from "../../lib/api";
import { BASE } from "../../lib/base";
import { currentHeaders, shownManager } from "../../lib/manager-choice";
import { parse, type Route } from "../../lib/router";

const PREFIX = "/modules/personal-todos";

export type PersonalTodoPriority = "" | "high" | "low";

export interface PersonalTodo {
  id: string;
  title: string;
  notes?: string;
  created_at: string;
  updated_at: string;
  done_at?: string | null;
  due_at?: string | null;
  due_date?: string;
  remind_at?: string | null;
  reminded_at?: string | null;
  priority?: string;
  someday_until?: string | null;
  restored_at?: string | null;
  schedule_only?: boolean;
}

export interface PersonalTodoPlanInput {
  due_at?: string | null;
  due_date?: string | null;
  remind_at?: string | null;
  priority?: string;
}

export interface CreatePersonalTodoInput extends PersonalTodoPlanInput {
  title: string;
  notes?: string;
}

export interface EditPersonalTodoInput extends PersonalTodoPlanInput {
  title?: string;
  notes?: string;
  done?: boolean;
}

export interface PersonalTodoDelegation {
  task_id: string;
}

export interface PersonalCalendarEntry {
  id: string;
  title: string;
  day: string;
  due_at?: string | null;
  all_day: boolean;
  done: boolean;
  reminding: boolean;
  schedule_only?: boolean;
}

export interface PersonalCalendarResponse {
  time_zone: string;
  entries: PersonalCalendarEntry[];
}

export interface ImportedReminderInput {
  external_id: string;
  title: string;
  notes?: string;
  due_at?: string | null;
  due_date?: string | null;
}

export interface ReminderImportResult {
  created: number;
  updated: number;
  unchanged: number;
  skipped: number;
}

export async function listPersonalTodos(signal?: AbortSignal): Promise<PersonalTodo[]> {
  const res = await api<{ items?: PersonalTodo[] }>(`${PREFIX}/items`, { headers: currentHeaders(), signal });
  return Array.isArray(res.items) ? res.items : [];
}

export async function getPersonalTodo(id: string, signal?: AbortSignal): Promise<PersonalTodo> {
  const res = await api<{ item: PersonalTodo }>(`${PREFIX}/items/${enc(id)}`, { headers: currentHeaders(), signal });
  return res.item;
}

export async function createPersonalTodo(input: CreatePersonalTodoInput): Promise<PersonalTodo> {
  const res = await api<{ item: PersonalTodo }>(`${PREFIX}/items`, {
    method: "POST",
    headers: currentHeaders(),
    json: input,
  });
  return res.item;
}

export async function editPersonalTodo(id: string, input: EditPersonalTodoInput): Promise<PersonalTodo> {
  const res = await api<{ item: PersonalTodo }>(`${PREFIX}/items/${enc(id)}`, {
    method: "PATCH",
    headers: currentHeaders(),
    json: input,
  });
  return res.item;
}

export async function deletePersonalTodo(id: string): Promise<void> {
  await api<void>(`${PREFIX}/items/${enc(id)}`, {
    method: "DELETE",
    headers: currentHeaders(),
  });
}

export async function markPersonalTodoSomeday(id: string, until?: string): Promise<PersonalTodo> {
  const res = await api<{ item: PersonalTodo }>(`${PREFIX}/items/${enc(id)}/someday`, {
    method: "PUT",
    headers: currentHeaders(),
    ...(until ? { json: { until } } : {}),
  });
  return res.item;
}

export async function clearPersonalTodoSomeday(id: string): Promise<PersonalTodo> {
  const res = await api<{ item: PersonalTodo }>(`${PREFIX}/items/${enc(id)}/someday`, {
    method: "DELETE",
    headers: currentHeaders(),
  });
  return res.item;
}

export async function restorePersonalTodo(id: string): Promise<PersonalTodo> {
  const res = await api<{ item: PersonalTodo }>(`${PREFIX}/items/${enc(id)}/restored`, {
    method: "PUT",
    headers: currentHeaders(),
  });
  return res.item;
}

export async function delegatePersonalTodo(id: string): Promise<PersonalTodoDelegation> {
  return api<PersonalTodoDelegation>(`${PREFIX}/items/${enc(id)}/delegate`, {
    method: "POST",
    headers: currentHeaders(),
  });
}

export async function fetchPersonalCalendar(
  from: string,
  to: string,
  showDone: boolean,
  signal?: AbortSignal,
): Promise<PersonalCalendarResponse> {
  const q = new URLSearchParams({ from, to });
  if (showDone) q.set("show_done", "true");
  const res = await api<PersonalCalendarResponse>(`${PREFIX}/calendar?${q.toString()}`, {
    headers: currentHeaders(),
    signal,
  });
  return {
    time_zone: res.time_zone || "",
    entries: Array.isArray(res.entries) ? res.entries : [],
  };
}

export async function importAppleReminders(items: ImportedReminderInput[]): Promise<ReminderImportResult> {
  return api<ReminderImportResult>(`${PREFIX}/import/reminders`, {
    method: "POST",
    headers: currentHeaders(),
    json: { items },
  });
}

// ---- pure item state helpers ----

export function isItemDone(item: Pick<PersonalTodo, "done_at">): boolean {
  return Boolean(item.done_at);
}

export function isItemSomeday(item: Pick<PersonalTodo, "someday_until" | "done_at">, now = Date.now()): boolean {
  if (item.done_at || !item.someday_until) return false;
  const ms = Date.parse(item.someday_until);
  return !Number.isNaN(ms) && ms > now;
}

export function isItemReminding(item: Pick<PersonalTodo, "done_at" | "remind_at" | "reminded_at">): boolean {
  return !item.done_at && Boolean(item.remind_at) && !item.reminded_at;
}

export function isItemOverdue(item: Pick<PersonalTodo, "done_at" | "due_at" | "due_date">, now = Date.now()): boolean {
  if (item.done_at) return false;
  if (item.due_at) {
    const ms = Date.parse(item.due_at);
    return !Number.isNaN(ms) && ms < now;
  }
  if (item.due_date) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(item.due_date);
    if (!m) return false;
    const endOfDay = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 23, 59, 59, 999).getTime();
    return endOfDay < now;
  }
  return false;
}

/** Resolve the route to a delegated Core Task: prefers /tasks/:id once the router supports it, otherwise falls back cleanly to /todos/:id. */
export function delegatedTaskRoute(taskId: string, manager?: string): Route {
  const m = manager || shownManager() || undefined;
  const query = m ? `?manager=${encodeURIComponent(m)}` : "";
  const coreRoute = parse(`/tasks/${encodeURIComponent(taskId)}`, query);
  if (coreRoute.name !== "not-found") return coreRoute;
  return { name: "todos", id: taskId, ...(m ? { manager: m } : {}) };
}

// ---- local cache of item_id -> delegated task_id per manager ----

function delegationKey(manager: string): string {
  return `persona${BASE}:personal-todos:delegations:${manager || "default"}`;
}

export function readDelegations(manager: string): Record<string, string> {
  try {
    const raw = localStorage.getItem(delegationKey(manager));
    if (!raw) return {};
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(parsed)) {
      if (typeof v === "string" && v.trim()) out[k] = v;
    }
    return out;
  } catch {
    return {};
  }
}

export function saveDelegation(manager: string, itemId: string, taskId: string): Record<string, string> {
  const next = { ...readDelegations(manager), [itemId]: taskId };
  try {
    localStorage.setItem(delegationKey(manager), JSON.stringify(next));
  } catch {
    // storage unavailable; caller still keeps the link in memory
  }
  return next;
}

/** Parse either Apple Reminders JSON (`{ items: [...] }` or `[...]`) or newline-separated quick titles into valid batch items. */
export function parseRemindersImportInput(raw: string): { items: ImportedReminderInput[]; error?: "empty" | "invalid" } {
  const text = raw.trim();
  if (!text) return { items: [], error: "empty" };
  if (text.startsWith("{") || text.startsWith("[")) {
    try {
      const parsed = JSON.parse(text) as unknown;
      const list = Array.isArray(parsed)
        ? parsed
        : parsed && typeof parsed === "object" && Array.isArray((parsed as { items?: unknown }).items)
          ? (parsed as { items: unknown[] }).items
          : null;
      if (!list) return { items: [], error: "invalid" };
      const items: ImportedReminderInput[] = [];
      for (let i = 0; i < list.length; i++) {
        const row = list[i];
        if (!row || typeof row !== "object") return { items: [], error: "invalid" };
        const rec = row as Record<string, unknown>;
        const title = typeof rec.title === "string" ? rec.title.trim() : "";
        if (!title) return { items: [], error: "invalid" };
        const ext = typeof rec.external_id === "string" && rec.external_id.trim()
          ? rec.external_id.trim()
          : `reminder-${i + 1}-${title.slice(0, 32)}`;
        const item: ImportedReminderInput = { external_id: ext, title };
        if (typeof rec.notes === "string" && rec.notes) item.notes = rec.notes;
        if (typeof rec.due_at === "string" && rec.due_at) item.due_at = rec.due_at;
        else if (typeof rec.due_date === "string" && rec.due_date) item.due_date = rec.due_date;
        items.push(item);
      }
      return items.length ? { items } : { items: [], error: "empty" };
    } catch {
      return { items: [], error: "invalid" };
    }
  }
  const lines = text.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
  if (!lines.length) return { items: [], error: "empty" };
  return {
    items: lines.map((line, i) => ({
      external_id: `web-import-${i + 1}-${line.slice(0, 40)}`,
      title: line,
    })),
  };
}

/** Convert a local date ("YYYY-MM-DD") and optional local time ("HH:MM") into the wire due_date or due_at field. */
export function buildDueFields(dateStr: string, timeStr: string): { due_date?: string | null; due_at?: string | null } {
  const d = dateStr.trim();
  const tm = timeStr.trim();
  if (!d) return {};
  if (!tm) return { due_date: d };
  const local = new Date(`${d}T${tm}:00`);
  if (Number.isNaN(local.getTime())) return { due_date: d };
  return { due_at: local.toISOString() };
}

/** Convert an ISO timestamp to a local `datetime-local` input value ("YYYY-MM-DDTHH:MM"). */
export function toDateTimeLocalValue(iso: string | null | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** Extract local "YYYY-MM-DD" and "HH:MM" from an item's due_at or due_date for form editing. */
export function splitDueFields(item: Pick<PersonalTodo, "due_at" | "due_date">): { date: string; time: string } {
  if (item.due_at) {
    const d = new Date(item.due_at);
    if (!Number.isNaN(d.getTime())) {
      const pad = (n: number) => String(n).padStart(2, "0");
      return {
        date: `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`,
        time: `${pad(d.getHours())}:${pad(d.getMinutes())}`,
      };
    }
  }
  return { date: item.due_date ?? "", time: "" };
}
