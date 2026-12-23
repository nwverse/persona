// Says how a switch the hub accepted ends. The hub answers at once and moves the conversation behind it, so the page
// that asked follows the operation until the new connection takes messages or the switch is undone.
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { conversationAPIPath, type ConversationSwitchOperationStatus } from "./conversation-switch";
import type { Session } from "./types";

/** The hub undoes a switch that is not ready five minutes after it began; one poll past that sees it. */
const FOLLOW_MS = 330_000;
const QUICK_MS = 20_000;

type Notify = (text: string, tone?: "info" | "ok" | "error") => void;

/** Follows switch `operationId` to `name` and tells `notify` its end. A read that fails is tried again: it says nothing
 *  about the switch. The hub's reason is not shown here: it writes its own notice into the chat. */
export async function followConversationSwitch(session: Pick<Session, "machine_id" | "session_id">, operationId: string, name: string, notify: Notify): Promise<void> {
  const path = `${conversationAPIPath(session)}/switch/${encodeURIComponent(operationId)}?machine_id=${encodeURIComponent(session.machine_id)}`;
  const began = Date.now();
  while (Date.now() - began < FOLLOW_MS) {
    await new Promise((resolve) => setTimeout(resolve, Date.now() - began < QUICK_MS ? 1_000 : 5_000));
    let phase = "";
    try {
      phase = (await api<ConversationSwitchOperationStatus>(path, { dedupe: false })).phase;
    } catch (e) {
      if (e instanceof ApiError && [400, 401, 403, 404].includes(e.status)) return; // it can't be followed from here
    }
    if (phase === "active" || phase === "accepted") return notify(t("chat-modelpanel.switch_done", { name }), "ok");
    if (phase === "rejected") return notify(t("chat-modelpanel.switch_failed"), "error");
  }
}
