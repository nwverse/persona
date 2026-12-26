// The pipeline-state reads the task tray, the dock and the task lists need on the first screen. The rest of
// role-pipeline-status.ts (words, tones, stopped stages, summaries) and the recovery UI load with the pipeline
// views that draw them.
import type { RolePipelineEffectiveState, RolePipelineState, RolePipelineSummary } from "../../lib/task-core-wire";

export type EffectiveSource = RolePipelineState | Pick<RolePipelineSummary, "state" | "effective_state"> | undefined;

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
export function rolePipelineEffectiveState(source: EffectiveSource): RolePipelineEffectiveState | undefined {
  if (!source) return undefined;
  return typeof source === "string" ? source : source.effective_state ?? source.state;
}

/** True while the pipeline is an open collaboration run for conversation/dock/tray filters: everything except the
 *  settled states (completed, cancelled, task_waiting, closed). */
export function isOpenPipelineState(state: RolePipelineEffectiveState | RolePipelineState | undefined): boolean {
  return state !== undefined && state !== "completed" && state !== "cancelled" && state !== "task_waiting" && state !== "closed";
}

export type AttentionSource = Pick<RolePipelineSummary, "state" | "effective_state" | "attention_state" | "owner_action_required">;
export type DockTodo = {
  id: string;
  done_at?: string | null;
  cancelled_at?: string | null;
  phase?: string;
  failed_start_superseded?: boolean;
  origin?: string;
  effective_direction_id?: string;
  direction_id?: string;
  ask?: { asked_at?: string } | null;
  ask_pending?: boolean;
  decision_review?: { review_at?: string; dismissal_id?: string } | null;
  decision_later?: { round_at?: string } | null;
  supervision?: { supervisor?: string; state?: string; parked?: unknown; reviews?: { at?: string }[] } | null;
  view?: { section?: string } | null;
  wait?: unknown;
  role_pipeline?: RolePipelineSummary;
};

/** Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
 *  superseded and completed tasks never show. An older manager falls back to its effective state and the task's own
 *  closure clocks, keeping only a real failed start that closed on launch. */
export function rolePipelineVisibleInDock(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  if (!summary) return false;
  if (todo.cancelled_at || todo.failed_start_superseded === true || todo.phase === "done" || todo.phase === "cancelled") return false;
  const state = rolePipelineEffectiveState(summary);
  // A closed task never lingers, even if a stale summary still says it is visible; only a real failed start that
  // closed on launch (the manager set done_at alone) stays visible.
  if (todo.done_at && state !== "failed") return false;
  if (typeof summary.visible_in_dock === "boolean") return summary.visible_in_dock;
  return isOpenPipelineState(state);
}

/** The conversation-task membership shared by the tray, the dock and the task lists: the server attribution fields
 *  first (origin, supervisor, direction), then the conversation's own plans, task cards and feed for an older Hub.
 *  The main conversation watches every task. */
export function rolePipelineInConversation(
  todo: Pick<DockTodo, "id" | "origin" | "effective_direction_id" | "direction_id" | "supervision">,
  conversation: string,
  isMain: boolean,
  handedOut?: ReadonlySet<string>,
): boolean {
  if (isMain) return true;
  if (!conversation) return false;
  // A task handed to another supervisor belongs to that supervisor, not to its origin or direction (#34324).
  const supervisor = todo.supervision?.supervisor?.trim();
  if (supervisor) return supervisor === conversation || Boolean(handedOut?.has(todo.id));
  return todo.origin === conversation ||
    todo.effective_direction_id === conversation ||
    todo.direction_id === conversation ||
    Boolean(handedOut?.has(todo.id));
}
