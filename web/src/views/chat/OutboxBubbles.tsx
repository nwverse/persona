// Messages another page sent for this conversation (lib/outbox.ts): sending ones like the composer's own bubbles,
// sent ones as plain bubbles until the transcript has them, failed ones with why and "Retry" / "Delete" ("Clear and send" when the
// computer's input box holds text it can clear), uncertain ones with their reason (waiting for approval on the computer, when
// the computer said so) and a read-only "Check" if automatic reconciliation is inconclusive.
import { useRef, useState } from "react";
import { findContextBlocks } from "../../lib/compatibility";
import { contextBody } from "../../lib/context-body";
import { checkOutbox, discardOutbox, entryReason, heldOnComputer, outboxMessage, retryOutbox, waitsForCompaction, type OutboxCheck, type OutboxEntry } from "../../lib/outbox";
import { navigate } from "../../lib/router";
import { parseUserText, tagAttrs } from "../../lib/turns";
import { copyText, toast } from "../../ui/atoms";
import { UserBubble } from "./SegmentView";
import { useChatActions } from "./chat-actions";
import { matchesQueuedEntry } from "./queue-match";
import { t } from "../../i18n";

function matchesInboxHandoff(raw: string, entry: OutboxEntry): boolean {
  if (!entry.inboxItemId) return false;
  const payload = entry.text.trim();
  const queued = raw.trim();
  if (!payload || !queued.endsWith(payload)) return false;

  // inbox/handoff.md prepends one context with the same write-back item argument in every language.
  // Compare the entire submitted payload so two instructions with different source contexts stay distinct.
  const prefix = queued.slice(0, queued.length - payload.length).trimEnd();
  const [wrapper] = findContextBlocks(prefix);
  return wrapper?.start === 0 && wrapper.end === prefix.length && tagAttrs(wrapper.attrs).kind === "context" && wrapper.body.includes("inbox_suggest")
    && wrapper.body.includes(`item: "${contextBody(entry.inboxItemId)}"`);
}

/** The matching QueuePanel row owns the display while the runtime reports the message is queued (#14871). */
export function dedupeQueuedOutbox(entries: OutboxEntry[], queued?: string[]): OutboxEntry[] {
  if (!entries.length || !queued?.length) return entries;
  const remaining = queued.slice();
  return entries.filter((entry) => {
    if (!canRepresentQueued(entry)) return true;
    const i = remaining.findIndex((raw) => matchesInboxHandoff(raw, entry) || matchesQueuedEntry(raw, { raw: entry.text, images: entry.images }));
    if (i === -1) return true;
    remaining.splice(i, 1);
    return false;
  });
}

export function canRepresentQueued(entry: OutboxEntry): boolean {
  return entry.state !== "failed" || Boolean(entry.unconfirmedEcho && !entry.cancelled && (entry.delivered || entry.acceptedAt !== undefined));
}

/** Delete on a failed message (the row under it, its message menu): it was only on this device, so it goes at once and
 *  nothing is sent; Undo in the toast puts it back (#4626, as the apps do). */
export function deleteFailed(mid: string, sid: string, id: string) {
  const undo = discardOutbox(mid, sid, id);
  if (undo) toast(t("chat-outboxbubbles.deleted"), "ok", { label: t("chat-outboxbubbles.undo"), run: undo });
}

export function OutboxBubbles({ mid, sid, entries, queued, canRetry = true, settledAt = Infinity, hasCurrentTerminal, online = true }: { mid: string; sid: string; entries: OutboxEntry[]; queued?: string[]; canRetry?: boolean; settledAt?: number; hasCurrentTerminal?: boolean; online?: boolean }) {
  const retrySendLabel = useChatActions()?.retrySendLabel;
  const [checking, setChecking] = useState<string>();
  const checkLock = useRef(false);
  const run = async (e: OutboxEntry, resend: boolean) => {
    if (checkLock.current) return;
    checkLock.current = true;
    setChecking(e.id);
    const notify = (result: OutboxCheck) => {
      if (result === "unavailable") toast(t("lib-outbox.delivery_check_failed"), "error");
      else if (result === "unread") toast(t("lib-outbox.delivered_unread"), "info");
      else if (result === "unknown") toast(t(heldOnComputer(e) ? "lib-outbox.still_held" : "lib-outbox.still_unknown"), "info");
    };
    try {
      if (resend) {
        const receipts = await import("../../lib/outbox-receipts").catch(() => undefined);
        if (receipts) await receipts.resendOutbox(mid, sid, e.id, notify);
        else notify("unavailable");
      } else notify(await checkOutbox(mid, sid, e.id));
    } finally {
      checkLock.current = false;
      setChecking(undefined);
    }
  };
  const check = (e: OutboxEntry) => run(e, false);
  const handleRetry = (e: OutboxEntry) => run(e, true);
  const retry = (e: OutboxEntry, clearDraft?: string) => void retryOutbox(mid, sid, e.id, clearDraft);
  const handleCopyMessage = (e: OutboxEntry) => {
    void copyText(parseUserText(e.text).text).then((ok) => {
      if (ok) toast(t("chat-outboxbubbles.copied"), "ok");
    });
  };
  const visible = dedupeQueuedOutbox(entries, queued);
  if (!visible.length) return null;
  return (
    <>
      {visible.map((e) => {
        const waiting = e.unconfirmedEcho && !e.cancelled && settledAt < (Date.parse(e.takenAt ?? "") || e.at);
        const canResend = Boolean(e.unconfirmedEcho && !waiting && canRetry && !e.lostImages);
        const canUseCurrent = hasCurrentTerminal && (!e.dialogMachine || e.dialogMachine === mid) && (!e.dialogSession || e.dialogSession === sid);
        const target = e.dialogMachine && e.dialogSession
          ? { mid: e.dialogMachine, sid: e.dialogSession }
          : canUseCurrent ? { mid, sid } : undefined;
        const dimmed = (e.state === "failed" && !waitsForCompaction(e)) || (e.state === "sending" && !online);
        const gutterState = waiting || waitsForCompaction(e) ? "waiting" : e.state === "failed"
          ? (e.inDoubt ? "inDoubt" : "failed")
          : e.state === "sending"
            ? (online ? "sending" : "waiting")
            : undefined;
        return (
          <div key={e.id} data-outbox={e.id} className="flex flex-col gap-1.5">
            <UserBubble msg={outboxMessage(e)} mid={mid} sid={sid} pending={e.state === "sending"} sendState={e.state}
              dimmed={dimmed} gutterState={gutterState}
              onDelete={e.state === "failed" ? () => deleteFailed(mid, sid, e.id) : undefined} />
            {waitsForCompaction(e) && (
              // refused only because the conversation was compacting: it goes again by itself when compaction ends (#25317)
              <div role="status" data-waits-compaction="" className="flex flex-wrap items-center justify-end gap-x-2 gap-y-1 pl-[12%] text-submeta">
                <span className="min-w-0 break-words text-ink-3">{t("chat-outboxbubbles.waiting_compaction")}</span>
                <button type="button" onClick={() => deleteFailed(mid, sid, e.id)} className="whitespace-nowrap text-ink-3 hover:text-ink-2">
                  {t("chat-outboxbubbles.delete")}
                </button>
              </div>
            )}
            {e.state === "failed" && !waitsForCompaction(e) && (
              // An uncertain one is no failure: its reason alone, in the caution color ("not sent: not sure it arrived"
              // contradicted itself); a definite one says it did not go, in red
              <div role={e.inDoubt ? "status" : "alert"} data-in-doubt={e.inDoubt ? (heldOnComputer(e) ? "held" : "unknown") : undefined} className="flex flex-wrap items-center justify-end gap-x-2 gap-y-1 pl-[12%] text-submeta">
                <span className={`min-w-0 break-words ${e.delivered && !e.cancelled ? "text-right max-sm:basis-full " : ""}${e.inDoubt ? (waiting || (e.unconfirmedEcho && (e.delivered || !e.checkFailed)) ? "text-ink-3" : "text-orange") : "text-red"}`}>{waiting && !e.lostImages ? t("lib-outbox.delivered_waiting_echo") : e.inDoubt ? entryReason(e) : t("chat-outboxbubbles.failed", { error: entryReason(e) })}
                  {e.delivered && !e.cancelled && canResend ? ` · ${t("chat-outboxbubbles.may_repeat")}` : ""}</span>
                {!e.inDoubt && e.code === "dialog_open" && target && (
                  <button type="button" onClick={() => navigate({ name: "session", ...target, view: "term", standalone: true })} className="touch-hit whitespace-nowrap font-medium text-accent-ink hover:underline">
                    {t("chat-outboxbubbles.open_terminal")}
                  </button>
                )}
                {canRetry && !e.inDoubt && e.clearable !== undefined && !e.lostImages && (
                  <button type="button" onClick={() => retry(e, e.clearable)} className="whitespace-nowrap font-medium text-accent-ink hover:underline">
                    {t("chat-outboxbubbles.clear_and_send")}
                  </button>
                )}
                {e.inDoubt && e.checkFailed && !waiting && (
                  <button type="button" disabled={checking === e.id} aria-busy={checking === e.id} onClick={() => void check(e)} className="whitespace-nowrap font-medium text-accent-ink hover:underline">
                    {t(checking === e.id ? "chat-outboxbubbles.checking" : "chat-outboxbubbles.check")}
                  </button>
                )}
                {e.inDoubt && Boolean(parseUserText(e.text).text.trim()) && (
                  <button type="button" data-testid="outbox-copy" onClick={() => handleCopyMessage(e)} className="whitespace-nowrap font-medium text-ink-2 hover:underline">
                    {t("chat-outboxbubbles.copy")}
                  </button>
                )}
                {e.inDoubt && canResend && (
                  <button type="button" disabled={checking === e.id} aria-busy={checking === e.id} data-testid="outbox-resend" onClick={() => void handleRetry(e)} className="whitespace-nowrap font-medium text-accent-ink hover:underline">
                    {t(checking === e.id ? "chat-outboxbubbles.checking" : "chat-outboxbubbles.resend")}
                  </button>
                )}
                {!e.inDoubt && canRetry && !e.lostImages && (
                  <button type="button" onClick={() => retry(e)} className="whitespace-nowrap font-medium text-accent-ink hover:underline">
                    {e.afterRewind && retrySendLabel ? retrySendLabel : t("chat-outboxbubbles.retry")}
                  </button>
                )}
                <button type="button" onClick={() => deleteFailed(mid, sid, e.id)} className="whitespace-nowrap text-ink-3 hover:text-ink-2">
                  {t("chat-outboxbubbles.delete")}
                </button>
              </div>
            )}
          </div>
        );
      })}
    </>
  );
}
