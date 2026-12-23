// What happens to a waiting task once its wait is over, said only where the manager is known to do it. The three ways,
// and where the manager does each:
//  - a started plan holds the task in its start queue until everything it waits for is done, then starts its Agent
//    (task_queue.go sweepAdmissionQueue, `todo_blockers`), or until each is accepted (`request_prerequisites`);
//  - a task linked to another one (`after`) with no such start is told to its supervisor once that one is done
//    (todo_after_ready.go), unless the owner turned supervision messages off;
//  - a task that handed its result over for a check goes back to its supervisor's review with the answer
//    (docs/assistant/todos.md "Confirmed handoffs between active to-dos").
// Anything else says nothing: a guess here would be a promise.
import type { TaskPlan } from "./feed";
import { planTaskOf } from "./start-retry";
import { fromCoreSummary } from "./task-wait";
import type { Todo } from "./todos";

export type WaitNext = "auto" | "accepted" | "told" | "handoff";

/** @param supervision the owner's `auto_supervision_mode`; undefined when the page does not know it */
export function waitNext(todo: Todo, plans: Record<string, TaskPlan>, supervision: string | undefined): WaitNext | undefined {
  const { wait } = todo;
  // a wait rolled up from a subtask (`step`) is over for that subtask, not for this task
  if (todo.done_at || todo.start_error || wait?.step) return undefined;
  if (todo.supervision?.state === "parked") {
    return todo.supervision.parked?.handoff && (wait == null || wait.kind === "todo_handoff") ? "handoff" : undefined;
  }
  if (wait == null) return undefined;
  const task = planTaskOf(todo, plans);
  if (task?.queue) {
    if (task.queue.claimed) return undefined;
    return task.queue.key === "todo_blockers" ? "auto" : task.queue.key === "request_prerequisites" ? "accepted" : undefined;
  }
  const target = wait.kind === "todo_handoff" ? wait.handoff_todo_id : undefined;
  // a To-dos row lists its links itself; a Core row names only tasks it is linked to (`blocked_by`)
  const links = todo.prerequisite_blockers ?? todo.after;
  const linked = !!target && (links ? links.includes(target) : fromCoreSummary(todo));
  if (!linked || !supervision || supervision === "off" || todo.kind === "concern") return undefined;
  if (todo.agents?.some((agent) => !agent.released_at)) return undefined;
  // a piece of a request may be held for an acceptance by a plan this page has not loaded
  return !task && (todo.part_of || todo.plan_id) ? undefined : "told";
}
