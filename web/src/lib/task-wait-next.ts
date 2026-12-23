// What happens to a waiting task once its wait is over, said only where the manager is known to do it. The three ways,
// and where the manager does each:
//  - a started plan holds the task in its start queue until everything it waits for is done, then starts its Agent
//    (task_queue.go sweepAdmissionQueue, `todo_blockers`), or until each is accepted (`request_prerequisites`);
//  - a task linked to others (`after`) whose plan started and does not queue it is told to its supervisor once all of
//    them are done (todo_after_ready.go);
//  - a task that handed its result over for a check goes back to its supervisor's review with the answer
//    (docs/assistant/todos.md "Confirmed handoffs between active to-dos").
// The last two reach the supervisor as supervision messages, so nothing is said when the owner turned those off. A row
// names one of the things a task waits for and may leave others out (a Core row's `blocked_by` has no pull request and
// no manual check), so the words speak of everything it waits for.
// Anything else says nothing: a guess here would be a promise. So does a task whose plan this page has not loaded, as the
// list names no plan and that one may be about to start it. The first two also need every task it still waits for to be
// here and under way (`allComing`): one that nobody finishes holds it for good, whatever the others do.
import type { PlanTask, TaskPlan } from "./feed";
import { planTaskOf } from "./start-retry";
import { fromCoreSummary } from "./task-wait";
import { failedToStart, isCancelled, isSupersededFailedStart, type Todo } from "./todos";

export type WaitNext = "auto" | "accepted" | "told" | "handoff";

/** Whether everything the page knows this task still waits for can still be done. The manager names it on the plan's task,
 *  as the queue's blockers and as its prerequisites with which of them are done; a To-dos row lists its links too. One that
 *  was cancelled or did not start, replaced by another or not, holds the task until somebody acts
 *  (todo_blockers_reconcile.go). Nor is anything known of one the page does not have, or of a pull request. */
function allComing(todo: Todo, task: PlanTask, find: (id: string) => Todo | undefined): boolean {
  if (task.queue && !task.queue.blockers?.length) return false; // it is still being looked up
  const listed = task.prerequisites ?? [];
  const named = todo.wait?.handoff_todo_id;
  const ids = [...(task.queue?.blockers ?? []), ...listed.map((p) => p.todo_id), ...(todo.after ?? []), ...(named ? [named] : [])];
  return ids.every((id) => {
    if (listed.some((p) => p.todo_id === id && p.done)) return true;
    const other = find(id);
    return !!other && !isCancelled(other) && !failedToStart(other) && !isSupersededFailedStart(other);
  });
}

/** @param supervision the owner's `auto_supervision_mode`; undefined when the page does not know it
 *  @param find another task of the same manager, when the page has it */
export function waitNext(todo: Todo, plans: Record<string, TaskPlan>, supervision: string | undefined, find: (id: string) => Todo | undefined): WaitNext | undefined {
  const { wait } = todo;
  // a wait rolled up from a subtask (`step`) is over for that subtask, not for this task
  if (todo.done_at || todo.start_error || wait?.step) return undefined;
  const messages = !!supervision && supervision !== "off";
  if (todo.supervision?.state === "parked") {
    return messages && todo.supervision.parked?.handoff && (wait == null || wait.kind === "todo_handoff") ? "handoff" : undefined;
  }
  if (wait == null) return undefined;
  // A Core row does not say that it is parked, and a park outlasts the plan's queue: its wait on other work is the only
  // one the queue ends by itself.
  if (fromCoreSummary(todo) && wait.kind !== "todo_handoff") return undefined;
  const task = planTaskOf(todo, plans);
  // an open plan starts nothing before the owner presses Start
  if (!task || Object.values(plans).find((plan) => plan.tasks.includes(task))?.state !== "started" || !allComing(todo, task, find)) return undefined;
  if (task.queue) {
    if (task.queue.claimed) return undefined;
    return task.queue.key === "todo_blockers" ? "auto" : task.queue.key === "request_prerequisites" ? "accepted" : undefined;
  }
  const id = wait.kind === "todo_handoff" ? wait.handoff_todo_id : undefined;
  // a To-dos row lists its links itself; a Core row names only tasks it is linked to (`blocked_by`)
  const linked = !!id && (todo.after ? todo.after.includes(id) : fromCoreSummary(todo));
  // a piece of a request (`part_of`) may have to wait until each is accepted, which its row does not say
  if (!linked || !messages || todo.kind === "concern" || todo.part_of) return undefined;
  if (todo.agents?.some((agent) => !agent.released_at)) return undefined;
  return "told";
}
