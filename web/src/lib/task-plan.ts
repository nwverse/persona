// Claude Code's task tools (TaskCreate / TaskUpdate / TaskList) as one plan, the way the chat draws a TodoWrite's
// (docs/integrations/agent-goal.md "Plan", #29276). Unlike a TodoWrite, no single call holds the whole list: TaskCreate
// adds an item, TaskUpdate edits one by id, TaskList reads them all back. So the list a call leaves behind is folded from
// every task call before it in the chat, in order, with the hub's rules (server/internal/transcript fold_tasks.go and
// plan.go applyPlan): a failed call or an unknown id changes nothing, a deleted task goes, TaskList replaces the list
// and a task already known keeps its subject. A hub fold that took task calls away keeps their snapshots
// (`Fold.tasks`), which apply the same way.
import { sameValue } from "./stable-lines";
import type { FoldTaskSnapshot } from "./types";
import { stripToolResultTimestampHeaders, type Segment } from "./turns";
import { isTaskStep, type Todo, type ToolStep } from "./work-groups";

interface Entry {
  subject?: string;
  status: Todo["status"];
  activeForm?: string;
}

/** The list each task call (and each hub fold that kept task calls) left behind, by step id. */
export type TaskPlans = ReadonlyMap<string, Todo[]>;
export const NO_TASK_PLANS: TaskPlans = new Map();

const CREATED = /Task #([A-Za-z0-9_-]+) created successfully/;
const NOT_FOUND = /^Task #[A-Za-z0-9_-]+ not found$/;
const LISTED = /^#([A-Za-z0-9_-]+) \[(pending|in_progress|completed)\] (.+)$/;
const NO_TASKS = /^No tasks found\.?$/;

const str = (v: unknown): string | undefined => (typeof v === "string" ? v : typeof v === "number" ? String(v) : undefined);
const statusOf = (v: unknown): Todo["status"] | "deleted" | undefined =>
  v === "pending" || v === "in_progress" || v === "completed" || v === "deleted" ? v : undefined;
const record = (v: unknown): Record<string, unknown> | undefined =>
  v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : undefined;

function parseJSON(text: string): Record<string, unknown> | undefined {
  try {
    return record(JSON.parse(text));
  } catch {
    return undefined;
  }
}

/** Replaces the list with what a TaskList read back: a task already known keeps its subject (the text lines add the
 *  owner and blockers after it) and its activeForm. */
function replaceList(list: Map<string, Entry>, rows: { id: string; subject?: string; status: Todo["status"] }[]) {
  const before = new Map(list);
  list.clear();
  for (const r of rows) {
    const was = before.get(r.id);
    list.set(r.id, { subject: was?.subject ?? r.subject, status: r.status, activeForm: was?.activeForm });
  }
}

/** Applies one task call to `list`; false when it changed nothing (no result yet, failed, not understood). */
function applyCall(list: Map<string, Entry>, step: ToolStep): boolean {
  const result = step.result;
  if (!result || result.is_error) return false;
  const text = stripToolResultTimestampHeaders(result.text ?? "").trim();
  const obj = parseJSON(text);
  if (obj && (obj.success === false || (obj.error != null && obj.error !== false))) return false;
  const input = record(step.use.tool_input) ?? {};
  const fields = { ...input, ...(record(obj?.task) ?? obj) };
  switch (step.use.tool_name) {
    case "TaskCreate": {
      const id = str(fields.id) ?? str(fields.taskId) ?? text.match(CREATED)?.[1];
      if (!id) return false;
      const status = statusOf(fields.status);
      list.set(id, { subject: str(fields.subject), status: status && status !== "deleted" ? status : "pending", activeForm: str(fields.activeForm) });
      return true;
    }
    case "TaskUpdate": {
      // Claude Code answers an unknown id with text, not an error: nothing changed
      if (NOT_FOUND.test(text)) return false;
      const id = str(input.taskId) ?? str(fields.id) ?? str(fields.taskId);
      if (!id) return false;
      const status = statusOf(input.status);
      if (status === "deleted") return list.delete(id);
      const was = list.get(id);
      list.set(id, {
        subject: str(input.subject) ?? was?.subject,
        status: status ?? was?.status ?? "pending",
        activeForm: str(input.activeForm) ?? was?.activeForm,
      });
      return true;
    }
    case "TaskList": {
      const rows: { id: string; subject?: string; status: Todo["status"] }[] = [];
      if (Array.isArray(obj?.tasks)) {
        for (const t of obj.tasks) {
          const o = record(t);
          const id = str(o?.id);
          const status = statusOf(o?.status);
          if (id && status !== "deleted") rows.push({ id, subject: str(o?.subject), status: status ?? "pending" });
        }
      } else if (!NO_TASKS.test(text)) {
        for (const line of text.split("\n")) {
          const m = line.trim().match(LISTED);
          if (m) rows.push({ id: m[1], status: m[2] as Todo["status"], subject: m[3] });
        }
        if (!rows.length) return false;
      }
      replaceList(list, rows);
      return true;
    }
  }
  return false;
}

/** Applies the task snapshots a hub fold kept (the calls it folded away); false when it held none. */
function applyFold(list: Map<string, Entry>, snaps: FoldTaskSnapshot[] | undefined): boolean {
  let changed = false;
  for (const snap of snaps ?? []) {
    if (snap.replace === "todo") continue;
    const entries = snap.entries.filter((e) => e.id.startsWith("task:"));
    if (snap.replace === "task") {
      replaceList(list, entries.flatMap((e) => {
        const status = statusOf(e.status);
        return status === "deleted" ? [] : [{ id: e.id.slice("task:".length), subject: e.subject, status: status ?? "pending" }];
      }));
      changed = true;
      continue;
    }
    if (!entries.length) continue;
    const fallback = statusOf(snap.fallback_status);
    for (const e of entries) {
      const id = e.id.slice("task:".length);
      const status = statusOf(e.status);
      if (status === "deleted") {
        list.delete(id);
        continue;
      }
      const was = list.get(id);
      list.set(id, {
        subject: e.subject ?? was?.subject,
        status: status ?? was?.status ?? (fallback && fallback !== "deleted" ? fallback : "pending"),
        activeForm: was?.activeForm,
      });
    }
    changed = true;
  }
  return changed;
}

const byId = (a: string, b: string) => {
  const x = Number(a);
  const y = Number(b);
  return Number.isFinite(x) && Number.isFinite(y) ? x - y : a.localeCompare(b);
};

/** The list as the card draws it: in id order (the order the agent made them), leaving out the items whose subject is
 *  not loaded (made in history not read yet, with no TaskList since). */
function snapshot(list: Map<string, Entry>): Todo[] {
  return [...list.keys()].sort(byId).flatMap((id) => {
    const e = list.get(id)!;
    return e.subject ? [{ content: e.subject, status: e.status, ...(e.activeForm ? { activeForm: e.activeForm } : {}) }] : [];
  });
}

/** Folds the chat's task calls in order: the list after each call (or hub fold) that changed it, by its step id. */
export function taskPlans(segs: Segment[]): TaskPlans {
  const list = new Map<string, Entry>();
  const out = new Map<string, Todo[]>();
  for (const seg of segs) {
    for (const st of seg.steps) {
      if (st.kind === "fold") {
        if (applyFold(list, st.item.fold?.tasks)) out.set(st.id, snapshot(list));
      } else if (st.kind === "tool" && isTaskStep(st) && applyCall(list, st)) {
        out.set(st.id, snapshot(list));
      }
    }
  }
  return out.size ? out : NO_TASK_PLANS;
}

/** `next`, reusing `prev`'s lists where they are the same, and `prev` itself when nothing changed: the chat's exchanges
 *  read the lists through context, so they redraw only when a list did change, not on every streamed word. */
export function stableTaskPlans(prev: TaskPlans, next: TaskPlans): TaskPlans {
  if (next === prev) return prev;
  let same = next.size === prev.size;
  const out = new Map<string, Todo[]>();
  for (const [id, todos] of next) {
    const was = prev.get(id);
    if (was && sameValue(was, todos)) out.set(id, was);
    else {
      out.set(id, todos);
      same = false;
    }
  }
  return same ? prev : out;
}
