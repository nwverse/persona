import { useRef, useState } from "react";
import { t } from "../../i18n";
import { checkOutbox, heldOnComputer, type OutboxCheck, type OutboxEntry } from "../../lib/outbox";
import { resendOutbox } from "../../lib/outbox-receipts";
import { parseUserText } from "../../lib/turns";
import { copyText, toast } from "../../ui/atoms";

export function OutboxReadActions({ mid, sid, entry, canCheck, canResend }: {
  mid: string;
  sid: string;
  entry: OutboxEntry;
  canCheck: boolean;
  canResend: boolean;
}) {
  const lock = useRef(false);
  const [checking, setChecking] = useState(false);
  const notify = (result: OutboxCheck) => {
    if (result === "unavailable") toast(t("lib-outbox.delivery_check_failed"), "error");
    else if (result === "unread") toast(t("lib-outbox.delivered_unread"), "info");
    else if (result === "unknown") toast(t(heldOnComputer(entry) ? "lib-outbox.still_held" : "lib-outbox.still_unknown"), "info");
  };
  const run = async (resend: boolean) => {
    if (lock.current) return;
    lock.current = true;
    setChecking(true);
    try {
      if (resend) await resendOutbox(mid, sid, entry.id, notify);
      else notify(await checkOutbox(mid, sid, entry.id));
    } finally {
      lock.current = false;
      setChecking(false);
    }
  };
  const text = parseUserText(entry.text).text;
  const button = "whitespace-nowrap font-medium text-accent-ink hover:underline";
  return (
    <>
      {canCheck && (
        <button type="button" disabled={checking} aria-busy={checking} onClick={() => void run(false)} className={button}>
          {t(checking ? "chat-outboxbubbles.checking" : "chat-outboxbubbles.check")}
        </button>
      )}
      {text.trim() && (
        <button type="button" data-testid="outbox-copy" onClick={() => void copyText(text).then((ok) => {
          if (ok) toast(t("chat-outboxbubbles.copied"), "ok");
        })} className="whitespace-nowrap font-medium text-ink-2 hover:underline">
          {t("chat-outboxbubbles.copy")}
        </button>
      )}
      {canResend && (
        <button type="button" disabled={checking} aria-busy={checking} data-testid="outbox-resend" onClick={() => void run(true)} className={button}>
          {t(checking ? "chat-outboxbubbles.checking" : "chat-outboxbubbles.resend")}
        </button>
      )}
    </>
  );
}
