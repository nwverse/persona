// Pure outbox queue-deduplication helpers needed by ChatView on the first screen without pulling OutboxBubbles' UI
// or its 13 startup i18n strings onto the first screen.
import { findContextBlocks } from "../../lib/compatibility";
import { contextBody } from "../../lib/context-body";
import type { OutboxEntry } from "../../lib/outbox";
import { tagAttrs } from "../../lib/turns";
import { matchesQueuedEntry } from "./queue-match";

export function matchesInboxHandoff(raw: string, entry: Pick<OutboxEntry, "inboxItemId" | "text">): boolean {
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
    const i = remaining.findIndex((raw) => matchesInboxHandoff(raw, entry) || matchesQueuedEntry(raw, { raw: entry.text, images: entry.images, imageCount: entry.imageCount }));
    if (i === -1) return true;
    remaining.splice(i, 1);
    return false;
  });
}

export function canRepresentQueued(entry: OutboxEntry): boolean {
  return entry.state !== "failed" || Boolean(entry.unconfirmedEcho && !entry.cancelled && (entry.delivered || entry.acceptedAt !== undefined));
}
