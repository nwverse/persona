// What a waiting task says will happen next (lib/task-wait-next.ts): each promise only where the manager keeps it.
import { describe, expect, it } from "vitest";
import type { TaskPlan } from "./feed";
import { waitNext } from "./task-wait-next";
import type { Todo } from "./todos";

const AT = "2026-12-22T08:00:00Z";
const wait = { kind: "todo_handoff", waiting_on: "Release verification", handoff_todo_id: "check" };
const row = (more: Record<string, unknown> = {}) => ({ id: "notes", title: "Release notes", created_at: AT, updated_at: AT, phase: "waiting", wait, ...more }) as unknown as Todo;
const plan = (queue?: { key?: string; reason: string; claimed?: boolean }) => ({ p: { id: "p", conversation: "main", state: "started", created_at: AT,
  tasks: [{ title: "Release notes", prompt: "", machine: "m", cwd: "/demo", todo_id: "notes", queue }] } }) as unknown as Record<string, TaskPlan>;

describe("waitNext", () => {
  it("says a planned task starts by itself only while its plan's queue holds it for what it waits for", () => {
    expect(waitNext(row(), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBe("auto");
    expect(waitNext(row({ wait: { kind: "pr_merge", waiting_on: "PR #7" } }), plan({ key: "todo_blockers", reason: "Waiting" }), "off")).toBe("auto");
    expect(waitNext(row(), plan({ key: "request_prerequisites", reason: "Waiting" }), "all")).toBe("accepted");
    // another reason to queue, or a start already on its way
    expect(waitNext(row(), plan({ key: "assistant-tasks.admission_load", reason: "Busy" }), "all")).toBeUndefined();
    expect(waitNext(row(), plan({ key: "todo_blockers", reason: "Waiting", claimed: true }), "all")).toBeUndefined();
  });

  it("says Persona is told when a task it is linked to is done, unless the owner turned that off or nobody knows", () => {
    expect(waitNext(row(), {}, "all")).toBe("told");
    expect(waitNext(row(), plan(), "outcomes")).toBe("told");
    expect(waitNext(row(), {}, "off")).toBeUndefined();
    expect(waitNext(row(), {}, undefined)).toBeUndefined();
    // a To-dos row lists its own links
    expect(waitNext(row({ phase: undefined, prerequisite_blockers: ["check"] }), {}, "all")).toBe("told");
    expect(waitNext(row({ phase: undefined, prerequisite_blockers: ["other"] }), {}, "all")).toBeUndefined();
    expect(waitNext(row({ phase: undefined }), {}, "all")).toBeUndefined();
    // … and may carry the phase its Agent reported, which is not the Core one
    expect(waitNext(row({ view: { section: "waiting", phase: "waiting", reason: "parked" } }), {}, "all")).toBeUndefined();
    // its own Agent is on it, a plan or a request this page has not loaded may hold it, a wait on nothing named
    expect(waitNext(row({ agents: [{ machine_id: "m", session_id: "s", linked_at: AT }] }), {}, "all")).toBeUndefined();
    expect(waitNext(row({ plan_id: "elsewhere" }), {}, "all")).toBeUndefined();
    expect(waitNext(row({ part_of: "request" }), {}, "all")).toBeUndefined();
    expect(waitNext(row({ wait: { kind: "todo_handoff" } }), {}, "all")).toBeUndefined();
  });

  it("says a result asked of another task comes back to Persona's review", () => {
    const parked = { supervisor: "main", state: "parked", parked: { reason: "", waiting_on: "todo_handoff", handoff: { todo_id: "check", title: "Release verification", check: "Sign-in works" } } };
    expect(waitNext(row({ supervision: parked }), {}, "all")).toBe("handoff");
    expect(waitNext(row({ supervision: parked, wait: undefined }), {}, "all")).toBe("handoff");
    expect(waitNext(row({ supervision: { ...parked, parked: { reason: "Later", waiting_on: "date" } } }), {}, "all")).toBeUndefined();
  });

  it("promises nothing for a closed task, one that did not start, a subtask's wait or a task that does not wait", () => {
    for (const more of [{ done_at: AT }, { start_error: "Offline" }, { wait: { ...wait, step: "Second step" } }, { wait: undefined }]) {
      expect(waitNext(row(more), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBeUndefined();
    }
  });
});
