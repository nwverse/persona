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

/** The switch each chat is followed to: a later one of the same chat ends the follow before it. */
const following = new Map<string, string>();

/** Follows switch `operationId` to `name` and tells `notify` its end; true when it was undone. The new connection takes
 *  messages from "active" on, but the hub still undoes the switch when that connection refuses the first one, so the
 *  follow goes on until the switch is settled. A read that fails is tried again: it says nothing about the switch. The
 *  hub's reason is not shown here: it writes its own notice into the chat. */
export async function followConversationSwitch(session: Pick<Session, "machine_id" | "session_id" | "title">, operationId: string, name: string, notify: Notify): Promise<boolean> {
  const path = `${conversationAPIPath(session)}/switch/${encodeURIComponent(operationId)}?machine_id=${encodeURIComponent(session.machine_id)}`;
  const chat = `${session.machine_id}/${session.session_id}`;
  const began = Date.now();
  let told = false;
  following.set(chat, operationId);
  try {
    for (;;) {
      await new Promise((resolve) => setTimeout(resolve, !told && Date.now() - began < QUICK_MS ? 1_000 : 5_000));
      let phase = "";
      try {
        phase = (await api<ConversationSwitchOperationStatus>(path, { dedupe: false })).phase;
      } catch (e) {
        if (e instanceof ApiError && [400, 401, 403, 404].includes(e.status)) return false; // it can't be followed from here
      }
      // A page that slept, or another switch since, makes this answer old news.
      if (following.get(chat) !== operationId || Date.now() - began > FOLLOW_MS) return false;
      if (phase === "rejected") {
        notify(t("chat-modelpanel.switch_failed", { chat: session.title || t("chat-modelpanel.pin_this_chat") }), "error");
        return true;
      }
      if (!told && (phase === "active" || phase === "accepted")) notify(t("chat-modelpanel.switch_done", { name }), "ok");
      told ||= phase === "active" || phase === "accepted";
      if (phase === "accepted") return false;
    }
  } finally {
    if (following.get(chat) === operationId) following.delete(chat);
  }
}
