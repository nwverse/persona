import { describe, expect, it } from "vitest";
import { stableTaskPlans, taskPlans } from "./task-plan";
import type { Segment, Step } from "./turns";
import type { FoldTaskSnapshot, Item } from "./types";
import { isPlanStep, isRowStep, planCardStep } from "./work-groups";

let seq = 0;
const call = (id: string, tool: string, input: Record<string, unknown>, result?: string, isError = false): Step => ({
  kind: "tool",
  id,
  use: { id, seq: ++seq, role: "assistant", kind: "tool_use", tool_name: tool, tool_input: input } as Item,
  ...(result !== undefined && { result: { id: `${id}-r`, seq: ++seq, role: "user", kind: "tool_result", text: result, is_error: isError } as Item }),
  images: [],
});
const create = (id: string, n: string, subject: string) =>
  call(id, "TaskCreate", { subject, description: "…", activeForm: `Doing ${subject}` }, `Task #${n} created successfully: ${subject}`);
const update = (id: string, n: string, input: Record<string, unknown>, result = `Updated task #${n} status`) => call(id, "TaskUpdate", { taskId: n, ...input }, result);
const fold = (id: string, tasks: FoldTaskSnapshot[]): Step => ({
  kind: "fold",
  id,
  item: { id, seq: ++seq, role: "assistant", kind: "fold", fold: { items: 4, tools: 2, thoughts: 0, through_seq: seq, tasks } } as Item,
});
const seg = (id: string, steps: Step[]): Segment => ({ id, steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] });
const doing = (content: string, status: "pending" | "in_progress" | "completed") => ({ content, status, activeForm: `Doing ${content}` });

describe("taskPlans", () => {
  it("folds creates and updates into the list each call leaves behind, in id order", () => {
    const plans = taskPlans([seg("a", [create("c2", "2", "Write the fix"), create("c1", "1", "Read the code"), update("u1", "1", { status: "in_progress" })])]);
    expect(plans.get("c2")).toEqual([doing("Write the fix", "pending")]);
    expect(plans.get("u1")).toEqual([doing("Read the code", "in_progress"), doing("Write the fix", "pending")]);
  });

  it("reads a create's id and subject from a JSON result too", () => {
    const plans = taskPlans([seg("a", [call("c", "TaskCreate", { subject: "From input" }, '{"task":{"id":"7","subject":"From result"}}')])]);
    expect(plans.get("c")).toEqual([{ content: "From result", status: "pending" }]);
  });

  it("carries the list across exchanges and drops deleted tasks", () => {
    const plans = taskPlans([
      seg("a", [create("c1", "1", "A"), create("c2", "2", "B"), create("c3", "3", "C")]),
      seg("b", [update("u1", "1", { status: "completed" }), update("d3", "3", { status: "deleted" }, "Updated task #3 deleted")]),
    ]);
    expect(plans.get("d3")).toEqual([doing("A", "completed"), doing("B", "pending")]);
  });

  it("changes nothing for a failed, refused, unknown or unanswered call", () => {
    const plans = taskPlans([seg("a", [
      create("c1", "1", "A"),
      call("err", "TaskUpdate", { taskId: "1", status: "completed" }, "boom", true),
      call("refused", "TaskUpdate", { taskId: "1", status: "completed" }, '{"success":false,"error":"no"}'),
      update("unknown", "9", { status: "completed" }, "Task #9 not found"),
      call("open", "TaskUpdate", { taskId: "1", status: "completed" }),
      update("gone", "9", { status: "deleted" }, "Updated task #9 deleted"),
    ])]);
    expect([...plans.keys()]).toEqual(["c1"]);
  });

  it("takes TaskList as the whole list; a task it already knew keeps its subject and activeForm", () => {
    const plans = taskPlans([seg("a", [
      create("c1", "1", "A"),
      create("c2", "2", "B"),
      call("l", "TaskList", {}, "#1 [completed] A (owner: tester)\n#4 [in_progress] D"),
      call("j", "TaskList", {}, '{"tasks":[{"id":"4","subject":"D","status":"completed"},{"id":"5","subject":"E"}]}'),
      call("bad", "TaskList", {}, "not a task list"),
      call("none", "TaskList", {}, "No tasks found"),
    ])]);
    expect(plans.get("l")).toEqual([doing("A", "completed"), { content: "D", status: "in_progress" }]);
    expect(plans.get("j")).toEqual([{ content: "D", status: "completed" }, { content: "E", status: "pending" }]);
    expect(plans.has("bad")).toBe(false);
    expect(plans.get("none")).toEqual([]);
  });

  it("goes on from the task snapshots a hub fold kept, and leaves a TodoWrite's alone", () => {
    const f = fold("f", [
      { fallback_status: "pending", entries: [{ id: "task:1", subject: "A" }], source_item_id: "c1", source_tool_use_id: "t1", source_seq: 1 },
      { entries: [{ id: "task:2", subject: "B", status: "in_progress" }], source_item_id: "c2", source_tool_use_id: "t2", source_seq: 2 },
      { replace: "todo", entries: [{ id: "todo:0", subject: "Other", status: "pending" }], source_item_id: "tw", source_tool_use_id: "tw", source_seq: 3 },
    ]);
    const listed = fold("g", [
      { replace: "task", entries: [{ id: "task:2", subject: "B (owner: tester)", status: "completed" }, { id: "task:3", subject: "C", status: "deleted" }], source_item_id: "l", source_tool_use_id: "l", source_seq: 4 },
    ]);
    const plans = taskPlans([seg("a", [f, update("u", "1", { status: "in_progress" }), listed])]);
    expect(plans.get("f")).toEqual([{ content: "A", status: "pending" }, { content: "B", status: "in_progress" }]);
    expect(plans.get("u")).toEqual([{ content: "A", status: "in_progress" }, { content: "B", status: "in_progress" }]);
    expect(plans.get("g")).toEqual([{ content: "B", status: "completed" }]);
  });

  it("leaves out a task whose subject is not loaded", () => {
    expect(taskPlans([seg("a", [create("c1", "1", "A"), update("u", "0", { status: "in_progress" })])]).get("u")).toEqual([doing("A", "pending")]);
  });

  it("keeps the same objects while no list changed", () => {
    const steps = [create("c1", "1", "A"), create("c2", "2", "B")];
    const first = taskPlans([seg("a", steps)]);
    expect(stableTaskPlans(first, taskPlans([seg("a", steps)]))).toBe(first);
    const next = stableTaskPlans(first, taskPlans([seg("a", [...steps, update("u", "1", { status: "completed" })])]));
    expect(next).not.toBe(first);
    expect(next.get("c2")).toBe(first.get("c2"));
  });
});

describe("planCardStep with task calls", () => {
  it("draws the card at the exchange's latest task call that left two or more items; the other calls stay rows", () => {
    const segs = [
      seg("a", [create("c1", "1", "A"), create("c2", "2", "B"), update("u1", "1", { status: "in_progress" })]),
      seg("b", [update("u2", "1", { status: "completed" })]),
    ];
    const plans = taskPlans(segs);
    expect(isPlanStep(segs[0].steps[0])).toBe(true);
    expect(isRowStep(segs[0].steps[0])).toBe(false);
    expect(planCardStep(segs[0].steps, plans)).toBe("u1");
    expect(planCardStep(segs[1].steps, plans)).toBe("u2");
    expect(planCardStep(segs[0].steps)).toBe("");
  });

  it("draws none for a list of one, and none from an earlier call the exchange has changed since", () => {
    const one = [create("c1", "1", "A")];
    expect(planCardStep(one, taskPlans([seg("a", one)]))).toBe("");
    const shrunk = [create("c1", "1", "A"), create("c2", "2", "B"), update("d2", "2", { status: "deleted" }, "Updated task #2 deleted")];
    expect(planCardStep(shrunk, taskPlans([seg("a", shrunk)]))).toBe("");
  });
});
