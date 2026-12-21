// The task's collaboration pipeline status is projected by the server (role_pipeline.effective_state) from the stored
// document, the task's waiting/closed state and the bound stage session's live state. Every pipeline surface reads that
// authoritative projection here. Only an older manager that omits effective_state falls back to the task's own status
// from the same store the task's row and header use (#33033), so they cannot disagree.
import { t } from "../../i18n";
import type { TaskPlan } from "../../lib/feed";
import { useFeed } from "../../lib/feed";
import { sameManager } from "../../lib/manager-choice";
import { rolePipelineStop, type RolePipeline, type RolePipelineEffectiveState, type RolePipelineState, type RolePipelineStop } from "../../lib/role-pipeline";
import { taskSessionLookup, useStore, type State } from "../../lib/store";
import type { RolePipelineSummary } from "../../lib/task-core-wire";
import { TODO_STATUS_INFO, type Todo } from "../../lib/todos";
import { answeredLookup } from "./answered-lookup";
import { statusOf } from "./Tasks";

/** A stage whose session stopped without a receipt, or stopped abnormally: its word and whether its tone is red
 *  (Interrupted, Didn't start) rather than orange (Usage limit, Stopped without a receipt). */
export interface StoppedStage {
  stop: RolePipelineStop;
  label: string;
  red: boolean;
}

type EffectiveSource = RolePipelineState | Pick<RolePipelineSummary, "state" | "effective_state"> | undefined;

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

/** The subtitle/status word for an effective pipeline state, using the stopped descriptor's word when present. */
export function rolePipelineStateWord(state: RolePipelineEffectiveState | RolePipelineState | undefined, stopped?: StoppedStage): string {
  if (stopped) return stopped.label;
  switch (state) {
    case "ready": return t("role-pipeline.state_ready");
    case "running": return t("role-pipeline.state_running");
    case "rework": return t("role-pipeline.state_rework");
    case "pending_review": return t("role-pipeline.state_pending_review");
    case "needs_user": return t("role-pipeline.state_needs_user");
    case "completed": return t("role-pipeline.state_completed");
    case "cancelled": return t("role-pipeline.state_cancelled");
    case "receipt_missing": return t("role-pipeline.state_receipt_missing");
    case "interrupted": return TODO_STATUS_INFO.interrupted.label;
    case "usage_limit": return TODO_STATUS_INFO.usage_limit.label;
    case "failed": return TODO_STATUS_INFO.failed.label;
    case "task_waiting": return t("role-pipeline.state_task_waiting");
    case "closed": return t("role-pipeline.state_closed");
    default: return t("role-pipeline.stage_unknown");
  }
}

export type RolePipelineTone = "red" | "orange" | "green" | "accent" | "muted";

/** Shared semantic tone for an effective pipeline state. */
export function rolePipelineTone(state: RolePipelineEffectiveState | RolePipelineState | undefined, stopped?: StoppedStage): RolePipelineTone {
  if (stopped) return stopped.red ? "red" : "orange";
  switch (state) {
    case "interrupted":
    case "failed":
      return "red";
    case "receipt_missing":
    case "usage_limit":
    case "rework":
    case "needs_user":
    case "task_waiting":
      return "orange";
    case "pending_review":
    case "completed":
      return "green";
    case "running":
      return "accent";
    default:
      return "muted";
  }
}

/** The stored pipeline summary matches this document snapshot when every bounded field agrees. */
export function matchingRolePipelineSummary(pipeline: RolePipeline | null | undefined, summary: RolePipelineSummary | null | undefined): RolePipelineSummary | undefined {
  if (!pipeline || !summary) return undefined;
  return summary.updated_at === pipeline.updated_at && summary.state === pipeline.state &&
    summary.current === pipeline.current && summary.rework_rounds === pipeline.rework_rounds &&
    summary.total === pipeline.stages.length && summary.stages?.length === summary.total &&
    summary.stages.every((s, i) => {
      const stage = pipeline.stages[i];
      return s.id === stage.id && s.role === stage.role && s.kind === stage.kind &&
        (!s.verify_seats || (s.verify_seats.length === stage.verify_seats?.length &&
          s.verify_seats.every((seat, j) => seat.role === stage.verify_seats?.[j].role && seat.state === stage.verify_seats[j].state)));
    }) ? summary : undefined;
}

function stoppedForStop(stop: RolePipelineStop): StoppedStage {
  if (stop === "receipt_missing") return { stop, label: t("role-pipeline.state_receipt_missing"), red: false };
  return { stop, label: TODO_STATUS_INFO[stop].label, red: TODO_STATUS_INFO[stop].tone === "red" };
}

function stoppedStage(state: RolePipelineState | undefined, status: string | undefined): StoppedStage | undefined {
  const stop = rolePipelineStop(state, status);
  return stop ? stoppedForStop(stop) : undefined;
}

function effectiveStopped(state: RolePipelineEffectiveState | undefined): StoppedStage | undefined {
  const stop = rolePipelineStop(state, undefined);
  return stop ? stoppedForStop(stop) : undefined;
}

/** The task's status as its row says it, read as useTaskNow reads it (views/assistant/Tasks.tsx taskNowIn). */
function taskStatusIn(s: State, todo: Todo, plans: Record<string, TaskPlan>): string {
  return statusOf(todo, answeredLookup(taskSessionLookup(s), s.interactions, s.answered), plans);
}

const findTodo = (s: State, id: string, manager?: string) => s.todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager)));

function serverEffective(source: EffectiveSource): RolePipelineEffectiveState | undefined {
  return typeof source === "object" && source ? source.effective_state : undefined;
}

function rawState(source: EffectiveSource): RolePipelineState | undefined {
  return typeof source === "string" ? source : source?.state;
}

/** The stopped stage of the task's pipeline, or undefined. With a server effective_state it is authoritative and no
 *  client-side task-status guessing runs; only an older summary without effective_state falls back to the store. */
export function useStoppedStage(todoId: string | undefined, manager: string | undefined, source: EffectiveSource): StoppedStage | undefined {
  const effective = serverEffective(source);
  const raw = rawState(source);
  const plans = useFeed((s) => s.plans);
  const status = useStore((s) => {
    if (!todoId || effective || !activeState(raw)) return undefined;
    const todo = findTodo(s, todoId, manager);
    return todo ? taskStatusIn(s, todo, plans) : undefined;
  });
  return effective ? effectiveStopped(effective) : stoppedStage(raw, status);
}

/** useStoppedStage for each of several tasks (the direction strip's cards), in their order, with one selector. */
export function useStoppedStages(todos: readonly Todo[]): (StoppedStage | undefined)[] {
  const plans = useFeed((s) => s.plans);
  const statuses = useStore((s) => todos.map((todo) =>
    todo.role_pipeline?.effective_state || !activeState(todo.role_pipeline?.state) ? undefined : taskStatusIn(s, todo, plans)));
  return todos.map((todo, i) => {
    const effective = todo.role_pipeline?.effective_state;
    return effective ? effectiveStopped(effective) : stoppedStage(todo.role_pipeline?.state, statuses[i]);
  });
}

/** The raw states the legacy fallback derives a stopped descriptor from. */
const activeState = (state: RolePipelineState | undefined) => state === "ready" || state === "running" || state === "rework";
