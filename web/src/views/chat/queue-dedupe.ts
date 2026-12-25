// Cross-source dedupe while an interjection is mid-turn: the transcript already holds the
// absorbed input as a `queued` item (drawn under its bubble), while the hub's Session.queued
// projection can still list the same words. The two sources arrive independently, so the queue
// hides the row its bubble corresponds to.
//
// Identity rules (the failure mode is hiding a message that is still queued, which is worse than
// briefly showing it twice):
// - a bubble claims at most one row, and only a row identity it actually saw; once that row leaves
//   the queue the bubble is exhausted and never claims a different row, even with identical words;
// - a claim needs ordering evidence: the bubble and the row must not first appear in the same
//   snapshot/render (a page opened with both already present cannot tell them apart, so it shows
//   both until one of them changes);
// - queue rows keep the hub's own-queue index for edit/delete/reorder/send-now; hiding is display only.
import type { ChatLine, UserMessage } from "../../lib/turns";
import { isOwnMessage } from "../../lib/turns";
import { parseQueued } from "../../lib/queue-parse";

const CUT_NOTE = /\n…（已截断[\s\S]*$/;
const ELLIPSIS_END = /(?:\.{3}|…)\s*$/;
const MIN_PREFIX_CHARS = 8;

function normText(s: string): string {
  return s.replace(CUT_NOTE, "").replace(/\s+/g, " ").trim();
}

function hasCutNote(s: string): boolean {
  return CUT_NOTE.test(s);
}

function hasEllipsisPreview(s: string): boolean {
  return ELLIPSIS_END.test(s.trimEnd());
}

/** Full equality unless one side visibly carries a truncation marker (hub cut note or a runtime
 *  ellipsis preview); only then may the shorter side be a prefix of the longer one. Without a
 *  marker, "帮我看看这个日志" and "帮我看看这个日志，有的话修掉" are different messages. */
export function sameWords(a: string, b: string): boolean {
  const x = normText(a);
  const y = normText(b);
  if (!x || !y) return false;
  if (x === y) return true;
  const xClipped = hasCutNote(a) || hasEllipsisPreview(a);
  const yClipped = hasCutNote(b) || hasEllipsisPreview(b);
  if (!xClipped && !yClipped) return false;
  const [short, long] = x.length <= y.length ? [x, y] : [y, x];
  if ([...short].length < MIN_PREFIX_CHARS) return false;
  return long.startsWith(short.replace(ELLIPSIS_END, ""));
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
  const delivered: UserMessage[] = [];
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
      delivered.push(user);
    }
  }
  return delivered;
}

export interface ClaimRow {
  /** Stable identity kept by useQueueEntries across queue pushes. */
  id: string;
  raw: string;
}

export interface DeliveredBubble {
  key: string;
  message: UserMessage;
}

export interface ClaimState {
  /** bubble key -> the row id it claimed; an entry stays while that row exists. */
  claims: Record<string, string>;
  /** Bubbles whose claimed row left the queue: they never claim another row. */
  exhausted: Set<string>;
  /** Bubbles that first appeared in the same snapshot as a matching row: identity is unknowable,
   *  so they never claim (the page was opened with both already present). */
  ambiguous: Set<string>;
  /** Keys/ids present in the previous snapshot, used to detect first appearance. */
  seenBubbles: Set<string>;
  seenRows: Set<string>;
}

export function createClaimState(): ClaimState {
  return { claims: {}, exhausted: new Set(), ambiguous: new Set(), seenBubbles: new Set(), seenRows: new Set() };
}

/**
 * Advance the claim state from one snapshot to the next. A bubble and row that both appear for the
 * first time in the same snapshot have no ordering evidence and are treated as ambiguous forever
 * (until the bubble disappears), so a page opened with both already present shows both. The
 * function is idempotent for a repeated render of the same snapshot (React StrictMode).
 * Returns the row ids currently hidden.
 */
export function reconcileQueueClaims(
  state: ClaimState,
  bubbles: readonly DeliveredBubble[],
  rows: readonly ClaimRow[],
): Set<string> {
  const currentBubbleKeys = new Set(bubbles.map((b) => b.key));
  const currentRowIds = new Set(rows.map((r) => r.id));

  // A bubble disappears when its delivered note is no longer shown: forget everything about it.
  for (const key of [...state.seenBubbles]) {
    if (!currentBubbleKeys.has(key)) {
      delete state.claims[key];
      state.exhausted.delete(key);
      state.ambiguous.delete(key);
      state.seenBubbles.delete(key);
    }
  }
  for (const id of [...state.seenRows]) {
    if (!currentRowIds.has(id)) state.seenRows.delete(id);
  }

  // A claimed row that left the queue exhausts its bubble: it must not bind a same-content row.
  for (const [key, rowId] of Object.entries(state.claims)) {
    if (!currentRowIds.has(rowId)) {
      delete state.claims[key];
      state.exhausted.add(key);
    }
  }

  const claimedRowIds = new Set(Object.values(state.claims));

  for (const { key, message } of bubbles) {
    if (state.claims[key] || state.exhausted.has(key) || state.ambiguous.has(key)) continue;
    const bubbleIsNew = !state.seenBubbles.has(key);
    const matches = rows.filter((row) => !claimedRowIds.has(row.id) && queuedRowMatchesMessage(row.raw, message));
    // Both sides first appeared in this snapshot: identity is unknowable, stay visible.
    if (bubbleIsNew && matches.some((row) => !state.seenRows.has(row.id))) {
      state.ambiguous.add(key);
      continue;
    }
    // Otherwise claim the first matching row in queue order. If the row is new while the bubble
    // already existed, the bubble was waiting for it; if the bubble is new and the row already
    // existed, the queue projection was waiting for the transcript echo.
    const hit = matches[0];
    if (!hit) continue;
    state.claims[key] = hit.id;
    claimedRowIds.add(hit.id);
  }

  for (const { key } of bubbles) state.seenBubbles.add(key);
  for (const row of rows) state.seenRows.add(row.id);

  return new Set(Object.values(state.claims));
}

/**
 * Build the full hub `keep` order after moving a rendered row by its *display* position.
 * `order` is the current hub-index order (including hidden and folded rows); `participating` is the
 * subset actually rendered and draggable, in display order. Every other index (claimed-hidden rows
 * and rows past the fold) keeps its exact slot; participants reorder among their slots. This is
 * required once a claimed row is filtered out: display position no longer equals hub index, and
 * the old `movedTo(own, row.i, …)` would address the wrong row.
 */
export function keepAfterVisibleMove(
  order: readonly number[],
  participating: readonly number[],
  fromDisplay: number,
  toDisplay: number,
): number[] | null {
  if (
    fromDisplay === toDisplay ||
    fromDisplay < 0 ||
    toDisplay < 0 ||
    fromDisplay >= participating.length ||
    toDisplay >= participating.length
  ) {
    return null;
  }
  const next = participating.slice();
  const [moved] = next.splice(fromDisplay, 1);
  next.splice(toDisplay, 0, moved);
  const slots = new Set(participating);
  let pi = 0;
  return order.map((i) => (slots.has(i) ? next[pi++] : i));
}
