import type { Todo } from "./todos";

/** Close-guard codes from the removed investigation gate. An older hub may still send them; clients ignore them instead
 *  of presenting a blocker the current server no longer owns. */
const LEGACY_CLOSE_GUARD_CODES = new Set([
  "investigation_review_required",
  "investigation_findings_open",
  "investigation_handoff_open",
]);

/** What the hub says must be settled before the task can be marked done. */
export function closeGuardOf(todo: Todo) {
  const guard = todo.close_guard ?? todo.view?.close_guard;
  if (guard && LEGACY_CLOSE_GUARD_CODES.has(guard.code)) return undefined;
  return guard;
}

export function closeGuardMessageKey(code: string): string {
  switch (code) {
    case "outside_decision_pending":
      return "assistant-taskpanel.close_guard_outside_decision";
    default:
      return "assistant-taskpanel.close_guard_generic";
  }
}
