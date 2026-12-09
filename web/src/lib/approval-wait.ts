// Whether a tool step is still blocked on an approval card, and whether a finished result was an approval denial.
// The step row uses these to show a waiting/denied state instead of a completed "Ran" check.
import type { Interaction, Item } from "./types";

interface CallRef {
  machineId?: string;
  sessionId: string;
  /** The runtime transcript call id (Claude Code's tool_use id), when the step has one. */
  toolUseId?: string;
  /** The normalized command for older cards that do not carry a tool_use id. */
  command?: string;
}

function cardCommand(ix: Interaction): string {
  const input = ix.tool_input ?? {};
  const value = input.command ?? input.cmd;
  if (Array.isArray(value)) return value.map((v) => String(v)).join(" ").trim();
  return typeof value === "string" ? value.trim() : "";
}

/** True when a pending permission card is the one that raised this tool call. A card stays in the pending store
 *  until it is answered or withdrawn, so its presence means the call has not run yet. */
export function interactionAwaitsCall(ix: Interaction, ref: CallRef): boolean {
  if (ix.kind !== "permission" || ix.session_id !== ref.sessionId) return false;
  if (ref.machineId && ix.machine_id !== ref.machineId) return false;
  if (ref.toolUseId) return ix.tool_use_id === ref.toolUseId;
  const command = ref.command?.trim();
  return Boolean(command) && cardCommand(ix) === command;
}

// Approval denials name the person who refused, unlike an operating-system "Permission denied" on a failing command.
// Match Persona's own localized deny receipt and the common runtime refusal phrasings, in the web's three languages.
const DENIED_APPROVAL = /(?:user|owner)\s+(?:has\s+)?(?:denied|declined|rejected)|denied\s+by\s+(?:the\s+)?(?:user|owner)|permission\s+to\s+use[^\n]{0,80}denied|用户[^。\n]{0,6}拒绝|ユーザー[^。\n]{0,10}拒否/i;

/** True when a tool result is an approval denial rather than an ordinary command error. Only call this on an
 *  is_error result; an OS "Permission denied" from the command itself does not match because it names no user. */
export function resultIsApprovalDenied(result: Item | undefined): boolean {
  if (!result?.is_error) return false;
  return DENIED_APPROVAL.test(result.text ?? "");
}
