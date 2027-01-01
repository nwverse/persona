import { receiptOf } from "../../lib/main-chat-fold";
import { readPersonaToolCall } from "../../lib/persona-tool-call";
import type { ChatLine } from "../../lib/turns";

function isBlockingSupervisionTool(name: string | undefined): boolean {
  return name === "task_review"
    || name === "ask_user"
    || name === "ask_escalate"
    || name === "urgent_call"
    || name === "notify_user"
    || name === "persona_call"
    || name === "persona_tool_call";
}

/** Whether a completed supervision round is a routine non-blocking check eligible for quiet consecutive folding.
 *  Kept separate from background-round-summary.ts so Handoff grouping does not pull summary/system-event parsing onto
 *  app-first. */
export function isRoutineSupervisionRound(line: ChatLine): line is Extract<ChatLine, { kind: "supervision" }> {
  if (line.kind !== "supervision" || line.live) return false;
  if (line.foldCategory !== undefined && line.foldCategory !== "supervision") return false;
  if (line.source?.kind !== undefined && line.source.kind !== "supervision") return false;
  for (const child of line.lines) {
    if (child.kind === "apiError") return false;
    if (child.kind === "notice") {
      if (!child.item.wake || child.item.supervision_user || child.item.supervisionUser || child.item.ownerAlertAttempt || child.item.model_refusal) return false;
      continue;
    }
    if (child.kind !== "segment") continue;
    const { seg } = child;
    if (seg.cut || seg.emptyResponse || seg.answer?.is_error || seg.answer?.model_refusal) return false;
    if (seg.answer?.supervision_user || seg.answer?.supervisionUser || seg.answer?.ownerAlertAttempt) return false;
    if (seg.user?.rawInput?.some((it) => Boolean(it.supervision_user || it.supervisionUser || it.ownerAlertAttempt))) return false;
    for (const step of seg.steps) {
      if (step.kind !== "tool") continue;
      if (!step.result || step.result.is_error || step.use.ownerAlertAttempt || step.use.supervision_user || step.use.supervisionUser) return false;
      const { bareName, input } = readPersonaToolCall(step.use);
      if (isBlockingSupervisionTool(bareName)) return false;
      if (bareName === "supervision_finish") {
        const rec = receiptOf(step.result);
        if (rec?.visibility === "user" || input?.visibility === "user") return false;
      }
    }
  }
  return true;
}
