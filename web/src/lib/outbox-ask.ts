// Sends that later pages and dialogs hand to the outbox: a question for Persona, a handoff, a start. The outbox itself is outbox.ts.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { ApiError, credentialOwner, isEdgeAuthError, sessionPath } from "./api";
import { pickedLauncher, pickedModel } from "./assistant-chat";
import { showLauncherNote } from "./assistant-start";
import { conversationDeleted } from "./conversation-deleted";
import type { Seen } from "./echo";
import { sessionCan, uuid } from "./format";
import { chosenManager, noteConversation, otherManager } from "./manager-choice";
import { beginMessageSend, unknownWriteError } from "./message-send";
import { apiOp } from "./ops";
import {
  bindSender, checkOutbox, clearFailure, doubtInChat, failedWith, failureText, forgetOutgoing, homes, inSendOrder, keepFailed, lastUsers, list, noteWritten,
  outboxEntry, outboxKey, outboxSession, queueEvidenceScope, recoverEdgeAuthToDraft, relayNotice, update, wentInIds, write,
  type DeliveryReply, type OutboxImage, type OutboxEntry,
} from "./outbox";
import { canResumeOnSend, resumeMessageBody } from "./stopped-resume";
import { getState } from "./store";
import { answeredBeside, assertDelivered, isKept, showKept, type KeptReply } from "./undelivered";

/** Both message routes use the ID and credentials captured before the write was queued. */
function postEntry<T>(
  mid: string,
  sid: string,
  id: string,
  request: ReturnType<typeof beginMessageSend>["request"],
  json: unknown,
  resume = false,
  beforeRetry?: (lastError: unknown) => unknown | Promise<unknown>,
) {
  return apiOp<T>(resume ? "/sessions" : `${sessionPath(mid, sid)}/messages`, { ...request, method: "POST", opId: id, beforeRetry, json });
}

/** Resolves the launcher/model a retried outbox entry should send: on a hub that keeps conversation picks
 *  (`assistant_model_pick`), assistant chats let the hub's current `model_pick` / defaults apply instead of replaying
 *  a stale launcher frozen when the send failed; on older hubs, a current page-local pick overrides the failed one,
 *  and a launcher-missing refusal drops the stale launcher when the page returned to defaults. */
function retrySelection(mid: string, sid: string, e: Pick<OutboxEntry, "launcher" | "model" | "code">): { launcher?: string; model?: string } {
  const st = getState();
  const key = outboxKey(mid, sid);
  const row = outboxSession(mid, sid);
  const isAssistant = Boolean(row?.assistant || (st.assistant?.main && st.assistant.main === sid && st.assistant.machine_id === mid));
  if (st.features?.includes("assistant_model_pick") && isAssistant) {
    return { launcher: undefined, model: undefined };
  }
  const currentLauncher = pickedLauncher(key);
  const currentModel = pickedModel(key);
  if (currentLauncher || currentModel) {
    return { launcher: currentLauncher, model: currentModel };
  }
  if (e.code === "launcher_missing" || e.code === "launcher_out_of_scope" || e.code === "launcher_own_service") {
    return { launcher: undefined, model: undefined };
  }
  return { launcher: e.launcher, model: e.model };
}

/** Send under the original operation ID once the conversation's earlier writes have settled. */
export async function sendEntry(mid: string, sid: string, e: OutboxEntry, flight: ReturnType<typeof beginMessageSend>, previous?: OutboxEntry, clearDraft?: string): Promise<boolean | "check"> {
  const key = outboxKey(mid, sid);
  const selection = previous && e.id !== previous.id ? retrySelection(mid, sid, previous) : { launcher: e.launcher, model: e.model };
  if (selection.launcher !== e.launcher || selection.model !== e.model) {
    update(key, e.id, selection);
    e = list(key).find((x) => x.id === e.id) ?? { ...e, ...selection };
  }
  const beforeRetry = (lastError: unknown) => {
    const cur = list(key).find((x) => x.id === e.id);
    return flight.recheckRetry(lastError, outboxSession(mid, sid), Boolean(cur && cur.state === "sending" && !cur.autoRetryBlocked));
  };
  try {
    if (!flight.current()) {
      if (list(key).includes(e)) keepFailed(mid, sid, e, new ApiError(502, "", { delivered: "unknown" }));
      else doubtInChat(mid, sid, e.id);
      return true;
    }
    if (flight.settled() || flight.queued() || flight.hasReceipt() || conversationDeleted(mid, sid)) {
      throw new DOMException("Stopped before post", "AbortError");
    }
    const st = getState();
    const row = st.sessions?.[mid]?.find((s) => s.session_id === sid);
    const machine = st.machines?.find((m) => m.id === mid);
    const resume = row && !e.frontLaneBack && !sessionCan(row, "send") && canResumeOnSend(row, { assistant: Boolean(row.assistant), machine });
    const json = resume ? resumeMessageBody(mid, sid, row, { text: e.text, images: e.images, id: e.id, model: e.model }) : {
      text: e.text,
      images: e.images.length ? e.images : undefined,
      client_msg_id: e.id,
      launcher: e.launcher || undefined,
      model: e.model || undefined,
      clear_draft: clearDraft,
      edit_group_id: e.editGroupId || undefined,
      reuse_images_from_item_id: e.reuseImagesFromItemId || undefined,
      front_lane_back: e.frontLaneBack,
      front_lane_back_part: e.frontLaneBackPart,
    };
    const r = await postEntry<({ queued?: boolean; launcher_note?: string; waits_on_computer?: boolean } & DeliveryReply & KeptReply) | undefined>(
      mid, sid, e.id, flight.request, json, resume, beforeRetry);
    if (answeredBeside(r)) {
      if (e.frontLaneBack) toast(t("lib-outbox.front_lane_kept"), "info");
      // answered beside the busy conversation (#52083): the feed has the message and its answer, and no line comes for it
      flight.finish("failed");
      forgetOutgoing(key, e.id);
      write(key, list(key).filter((x) => x.id !== e.id));
      return true;
    }
    assertDelivered(r); // a bare operation receipt is no delivery (#10194)
    if (!flight.current()) {
      if (list(key).includes(e)) keepFailed(mid, sid, e, new ApiError(502, "", { delivered: "unknown" }));
      else doubtInChat(mid, sid, e.id);
      return true;
    }
    if (isKept(r)) {
      // the assistant keeps it and sends it by itself: the row's bubble shows it on every device from now on
      flight.finish("failed");
      write(key, list(key).filter((x) => x.id !== e.id));
      showKept(mid, sid, r?.undelivered);
      return true;
    }
    const queued = r?.queued === true;
    flight.finish(queued ? "queued" : "delivered");
    update(key, e.id, {
      ...clearFailure,
      state: "sent",
      acceptedAt: Date.now(),
      clearable: undefined,
      ...(queued ? { queued: true as const, queuedScope: queueEvidenceScope(key) } : {}),
    });
    showLauncherNote(`${mid}/${sid}`, r?.launcher_note);
    // An outside-terminal Claude took it behind a question only the computer can answer (#5890).
    if (r?.waits_on_computer) toast(t("lib-outbox.waits_on_computer"), "info");
    const relayed = relayNotice(r);
    if (relayed) toast(relayed, "info");
    return true;
  } catch (err) {
    if (flight.current() && flight.settled()) {
      if (flight.snapshot().flight.withdrawn) {
        write(key, list(key).filter((x) => x.id !== e.id));
        forgetOutgoing(key, e.id);
      } else if (list(key).some((x) => x.id === e.id && x.state === "sending")) {
        wentInIds.add(e.id);
        write(key, list(key).filter((x) => x.id !== e.id));
      }
      return true;
    }
    if (flight.current() && flight.queued()) {
      flight.finish("queued");
      update(key, e.id, {
        ...clearFailure,
        state: "sent",
        acceptedAt: Date.now(),
        clearable: undefined,
        queued: true as const,
        queuedScope: queueEvidenceScope(key),
      });
      return true;
    }
    if (isEdgeAuthError(err)) {
      if (flight.current()) flight.finish("failed");
      if (previous) {
        // Retrying an existing failed bubble must never delete its text or retry state on edge sign-in expiry.
        const restored: OutboxEntry = { ...previous, id: e.id, newId: e.id === previous.id ? previous.newId : false };
        write(key, list(key).map((x) => (x.id === e.id ? restored : x)));
      } else if (recoverEdgeAuthToDraft(key, e)) {
        write(key, list(key).filter((x) => x.id !== e.id));
        forgetOutgoing(key, e.id);
      } else {
        // Structured handoff or attachment payload that a plain text draft would lose: keep it retryable across sign-in.
        update(key, e.id, { ...failedWith(err), newId: false });
      }
      toast(failureText(err), "error");
      return false;
    }
    if (!flight.current()) {
      const retired = err instanceof DOMException && err.name === "AbortError" ? unknownWriteError() : err;
      if (list(key).includes(e)) keepFailed(mid, sid, e, retired);
      else doubtInChat(mid, sid, e.id);
      return false;
    }
    if (flight.hasReceipt()) flight.finish();
    else flight.finish("failed");
    const outcome = err instanceof DOMException && err.name === "AbortError" ? unknownWriteError() : err;
    // The try before had no answer, and this refusal is no word on it (docs/web/web.md "Bots kept to Orca").
    if (previous && !previous.newId && !previous.code && outcome instanceof ApiError && outcome.code === "bot_blocked") outcome.body.delivered = "unknown";
    update(key, e.id, failedWith(outcome));
    // The chat has its words: whoever sent it hears that it failed, and may send it again, only when the hub says so.
    if (!flight.echoed() || outboxEntry(mid, sid, e.id)?.newId) return false;
    return "check";
  }
}

bindSender(sendEntry);

/** What the chat showed last of its user messages, for a receipt check (outbox-receipts.ts). */
export const usersShown = (mid: string, sid: string): Seen[] => lastUsers.get(outboxKey(mid, sid)) ?? [];

/** Shows the message in that conversation and sends it; false when it didn't go (the bubble says why). */
export function sendToSession(mid: string, sid: string, out: { text: string; images?: OutboxImage[] }, opts: { launcher?: string; model?: string } = {}): Promise<boolean> {
  return queueToSession(mid, sid, out, opts).sent;
}

/** sendToSession, also naming the entry it made: for a place that offers its own retry of it (the overview's Continue). */
export function queueToSession(mid: string, sid: string, out: { text: string; images?: OutboxImage[] }, opts: { launcher?: string; model?: string; frontLaneBack?: string; frontLaneBackPart?: number } = {}): { id: string; sent: Promise<boolean> } {
  const key = outboxKey(mid, sid);
  const e: OutboxEntry = { id: uuid(), text: out.text, images: out.images ?? [], at: Date.now(), state: "sending", launcher: opts.launcher, model: opts.model, frontLaneBack: opts.frontLaneBack, frontLaneBackPart: opts.frontLaneBackPart };
  const flight = beginMessageSend(mid, sid, e.id, e.text, { hasImages: e.images.length > 0, session: outboxSession(mid, sid) });
  noteWritten(e.id, e.at);
  write(key, [...list(key), e]);
  const sent = inSendOrder(key, () => sendEntry(mid, sid, e, flight))
    .then((outcome) => outcome === "check" ? checkOutbox(mid, sid, e.id).then((r) => r !== "not_applied") : outcome)
    .finally(() => flight.finish());
  return { id: e.id, sent };
}

/** Shows an accepted Inbox turn until its manager confirms delivery. */
export function notePendingHandoff(mid: string, sid: string, id: string, text: string, inboxItemId: string, images?: OutboxImage[]) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key), { id, text, images: images ?? [], inboxItemId, at: Date.now(), state: "sending" }]);
  return (sent: boolean) => {
    if (sent) update(key, id, { state: "sent", acceptedAt: Date.now() });
    else write(key, list(key).filter((entry) => entry.id !== id));
  };
}

/** A message that already went in another way (the prompt that started a conversation): its bubble until the transcript has it. */
export function noteSent(mid: string, sid: string, out: { text: string; images?: OutboxImage[]; inboxItemId?: string }) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key), {
    id: uuid(), wordsOnly: true, text: out.text, images: out.images ?? [], inboxItemId: out.inboxItemId, at: Date.now(), state: "sent",
  }]);
}

/** Ask Persona loads its manager/op-id orchestration only when the owner uses it. */
export function askPersona(text: string): Promise<void> {
  const context = { credential: credentialOwner(), manager: chosenManager() ?? undefined, opId: uuid() };
  return import("./ask-persona").then((m) => m.askPersona(text, context));
}

/** owner's conversation sid, on computer machine (owner none: the default's): its requests go to owner, and its page
 *  shows it on that computer, whichever assistant is current. */
export function adoptConversation(owner: string | undefined, sid: string, machine: string) {
  noteConversation(sid, otherManager(owner));
  if (sid && machine) homes.set(sid, { machine, manager: owner });
}
