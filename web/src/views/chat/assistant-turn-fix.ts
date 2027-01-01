import { safeguardsError } from "../../lib/api-errors";
import { TURN_FIX_CODES, turnErrorFix, type TurnFix } from "../../lib/readiness";
import { getSession, hubHas, useStore } from "../../lib/store";
import { isBackgroundSupervisor } from "../../lib/background-supervisor";
import { requestModelPicker } from "../../lib/model-switch";
import { assistantPickerKey } from "../../lib/model-catalog-scope";
import type { AssistantInfo, Session } from "../../lib/types";
import { t } from "../../i18n";
import { turnErrorHelp } from "../after-paint";

const ASSISTANT_MODEL_PICK_FEATURE = "assistant_model_pick";

function followsDefaultOf(assistant: AssistantInfo | null, session: Session): boolean {
  return assistant?.main === session.session_id || isBackgroundSupervisor(assistant, session.session_id) ||
    Boolean(assistant?.leaders?.includes(session.session_id)) || session.origin === "task";
}

function turnFixAction(label: string, run: () => void): { label: string; run: () => void } {
  const action = {} as { label: string; run: () => void };
  action.label = label;
  action.run = run;
  return action;
}

export function useAssistantTurnFix(session: Session | undefined, on: boolean): TurnFix | null {
  const assistant = useStore((s) => s.assistant);
  const kept = useStore((s) => hubHas(s.features, ASSISTANT_MODEL_PICK_FEATURE));
  const code = on && !session?.unlisted ? (safeguardsError(session?.turn_error) ? "safeguards" : session?.turn_error_code) : undefined;
  const help = turnErrorHelp.useModule(TURN_FIX_CODES.has(code ?? ""));
  const fix = turnErrorFix(code, session?.launcher, help);
  if (!fix || !session || fix.action !== "pick_model") return fix;
  const { machine_id: mid, session_id: sid } = session;
  fix.onPickModel = () => requestModelPicker(assistantPickerKey(mid, sid));
  if (fix.retry) return fix;
  if (kept) {
    fix.restore = turnFixAction(
      t("chat-modelpill.restore_last_good"),
      () => void import("../../lib/execution-restore").then((m) => m.restoreLastGood(getSession(mid, sid) ?? session, assistantPickerKey(mid, sid))),
    );
  }
  if (kept && session.model_pick) {
    fix.back = turnFixAction(
      t(followsDefaultOf(assistant, session) ? "chat-modelpill.follow_default" : "chat-modelpill.undo_pick"),
      () => void import("../../lib/assistant-pick").then((m) => m.dropConversationPick(getSession(mid, sid) ?? session)),
    );
  }
  return fix;
}
