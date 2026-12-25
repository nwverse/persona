// Cross-source dedupe while an interjection is mid-turn: the transcript already holds the
// absorbed input as a `queued` item (drawn under its bubble), while the hub's Session.queued
// projection can still list the same words. The two sources arrive independently, so the queue
// claims the matching rows itself, one occurrence per delivered bubble (FIFO), and only hides
// them from display: the row keeps its original hub index for edit/delete/reorder/send-now.
import type { ChatLine, UserMessage } from "../../lib/turns";
import { isOwnMessage } from "../../lib/turns";
import { parseQueued } from "../../lib/queue-parse";

const CUT_NOTE = /\n…（已截断[\s\S]*$/;
const ELLIPSIS_END = /(?:\.{3}|…)\s*$/;

function normText(s: string): string {
  return s.replace(CUT_NOTE, "").replace(/\s+/g, " ").trim();
}

/** Equal, or one side is a long-enough prefix of the other: the transcript clip note or a
 *  runtime's ellipsis preview can shorten the same message. */
function sameWords(a: string, b: string): boolean {
  const x = normText(a);
  const y = normText(b);
  if (!x || !y) return false;
  if (x === y) return true;
  const [short, long] = x.length <= y.length ? [x, y] : [y, x];
  if ([...short].length < 8) return false;
  // The runtime's preview ends in an ellipsis on the shortened (queue) side.
  if (ELLIPSIS_END.test(short) && long.startsWith(short.replace(ELLIPSIS_END, ""))) return true;
  // The hub cut note was already stripped; the transcript side can still be a prefix of the queue text.
  return long.startsWith(short);
}

interface AttachmentFingerprint {
  photos: number;
  files: string[];
}

function messageAttachments(msg: UserMessage): AttachmentFingerprint {
  return {
    photos: (msg.photos?.length ?? 0) + msg.images.length,
    files: (msg.files ?? []).map((f) => `${f.kind}:${f.path}`).sort(),
  };
}

function queueParts(raw: string, photosBeside = 0): { text: string; attachments: AttachmentFingerprint } {
  // parseQueued strips context/attachment tags and blanks the "see the image" stand-in once the
  // message carries photos, on both the hub queue string and the transcript bubble text.
  const parsed = parseQueued(raw, photosBeside);
  return {
    text: parsed.text,
    attachments: {
      photos: parsed.photos.length + photosBeside,
      files: parsed.files.map((f) => `${f.kind}:${f.path}`).sort(),
    },
  };
}

function sameAttachments(a: AttachmentFingerprint, b: AttachmentFingerprint): boolean {
  if (a.photos !== b.photos) return false;
  if (a.files.length !== b.files.length) return false;
  return a.files.every((f, i) => f === b.files[i]);
}

/** Whether one queued queue string is the input of a delivered transcript bubble. */
export function queuedRowMatchesMessage(raw: string, msg: UserMessage): boolean {
  const messagePhotos = msg.photos?.length ?? 0;
  const message = queueParts(msg.text, messagePhotos + msg.images.length);
  const queue = queueParts(raw);
  if (message.text || queue.text) {
    if (!sameWords(queue.text, message.text)) return false;
  } else if (messageAttachments(msg).photos === 0 && queue.attachments.photos === 0) {
    // Neither words nor pictures: nothing to match (a bare system notice is not an owner bubble).
    return false;
  }
  return sameAttachments(messageAttachments(msg), queue.attachments);
}

/** Own messages whose bubble is currently drawing the "Delivered, waiting for this step" note,
 *  in transcript order. The condition mirrors SegmentView's turnLive prop and UserBubble's waiting. */
export function deliveredQueuedMessages(lines: readonly ChatLine[]): UserMessage[] {
  const out: UserMessage[] = [];
  for (const line of lines) {
    if (line.kind !== "segment") continue;
    const seg = line.seg;
    const user = seg.user;
    if (!user) continue;
    const turnLive = line.live || seg.turnWaiting === true;
    if (
      turnLive &&
      seg.steps.length === 0 &&
      !seg.answer &&
      user.queued &&
      !user.parts &&
      isOwnMessage(user)
    ) {
      out.push(user);
    }
  }
  return out;
}

/**
 * FIFO one-to-one claim of queue positions by delivered bubbles. Each bubble claims at most one
 * row and each row at most one bubble, so two identical sends keep the newer row until its own
 * transcript copy arrives. `rawRows` must be the owner's slice of Session.queued; returned indices
 * index that slice (the same indices QueuePanel uses for hub edits).
 */
export function claimDeliveredQueueRows(messages: readonly UserMessage[], rawRows: readonly string[]): Set<number> {
  const claimed = new Set<number>();
  const remaining = rawRows.map((raw, i) => ({ raw, i }));
  for (const msg of messages) {
    const hit = remaining.findIndex(({ raw, i }) => !claimed.has(i) && queuedRowMatchesMessage(raw, msg));
    if (hit === -1) continue;
    claimed.add(remaining[hit].i);
    remaining.splice(hit, 1);
  }
  return claimed;
}
