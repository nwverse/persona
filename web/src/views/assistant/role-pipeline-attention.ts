// Whose turn a pipeline is, for the task tray and the pipeline views, which load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import type { RolePipelineAttentionState, RolePipelineEffectiveState } from "../../lib/task-core-wire";
import { rolePipelineEffectiveState, rolePipelineVisibleInDock, type AttentionSource, type DockTodo } from "./role-pipeline-open";

const settledState = (state: RolePipelineEffectiveState | undefined): boolean =>
  state === undefined || state === "completed" || state === "cancelled" || state === "closed" || state === "task_waiting";

/** The single authoritative attention category of a pipeline summary. Newer managers project attention_state and
 *  owner_action_required; an older manager falls back to the same rules from effective_state. */
export function rolePipelineAttention(source: AttentionSource | undefined): RolePipelineAttentionState {
  if (!source) return "terminal";
  if (source.attention_state) return source.attention_state;
  const state = rolePipelineEffectiveState(source);
  if (settledState(state)) return "terminal";
  if (typeof source.owner_action_required === "boolean") {
    return source.owner_action_required ? "owner_action_required" : "auto_processing";
  }
  // Older managers omit attention_state: needs_user, blocked, failed and interrupted ask for the owner; ready,
  // running, rework, pending_review, receipt_missing, usage_limit and task_waiting are handled automatically.
  return state === "needs_user" || state === "blocked" || state === "failed" || state === "interrupted"
    ? "owner_action_required" : "auto_processing";
}

/** A parked or externally waiting pipeline is handled outside the dock's "needs you" count. */
export function rolePipelineParked(todo: Pick<DockTodo, "supervision" | "view" | "wait">): boolean {
  if (todo.supervision?.state === "parked" || Boolean(todo.supervision?.parked)) return true;
  if (todo.view?.section === "can_wait") return true;
  return todo.wait != null && todo.supervision?.state !== "needs_user";
}

/** Whether this pipeline belongs in the owner's "needs you" count: visible in the dock, the server (or an older
 *  manager's state) says owner action is required, and it is not parked outside the owner's action. */
export function rolePipelineNeedsOwner(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  if (!summary || !rolePipelineVisibleInDock(todo)) return false;
  if (rolePipelineAttention(summary) !== "owner_action_required") return false;
  if (rolePipelineParked(todo)) return false;
  // Older managers did not fold a supervisor's own needs_user round into the task's phase; a dismissed or deferred
  // supervisor round is not the owner's action. Newer managers project the authoritative attention_state instead.
  if (!summary.attention_state && typeof summary.owner_action_required !== "boolean" &&
    rolePipelineEffectiveState(summary) === "needs_user" && todo.supervision?.state === "needs_user") {
    const dismissed = !!todo.decision_review?.dismissal_id &&
      todo.decision_review.review_at === (todo.supervision.reviews?.at(-1)?.at || todo.decision_review.review_at);
    const round = todo.ask?.asked_at ?? todo.decision_review?.review_at;
    const deferred = !todo.decision_review?.dismissal_id && !!todo.decision_later?.round_at && todo.decision_later.round_at === round;
    if (dismissed || deferred) return false;
  }
  return true;
}

/** Whether the pipeline is handled automatically (Persona, a stage Agent or the supervisor), not by the owner. */
export function rolePipelineAutoProcessing(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  return Boolean(summary) && rolePipelineVisibleInDock(todo) && rolePipelineAttention(summary) === "auto_processing";
}
