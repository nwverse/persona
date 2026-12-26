import { useLayoutEffect, useState, type RefObject } from "react";
import { matchesQueuedEntry } from "./queue-match";
import type { Session } from "../../lib/types";

export { matchesQueuedEntry };

export interface QueueEntry {
  id: string;
  raw: string;
  images?: { mime: string; data: string }[];
}

export interface QueueCandidate extends QueueEntry {
  /** Own queue at dispatch. Undefined while waiting behind another POST. */
  before?: string[];
}

function matches(raw: string, local: QueueCandidate): boolean {
  return matchesQueuedEntry(raw, local);
}

interface QueueEdit {
  before: QueueEntry[];
  kept: QueueEntry[];
}

/** A pre-edit queue shape observed after an edit. It stays eligible for local resend claims only for a bounded
 *  window. The confirmed kept identities are kept separately until the wire returns to that shape. */
interface EditFence {
  before: string[][];
  until: number;
}

/** Identity of the rows the last successful edit kept. When a stale pre-edit push is followed by the kept shape,
 *  reconcile gives these ids back by position; shape equality means a real dequeue (which changes the shape) never
 *  pins a delivered row's id onto a survivor. */
interface KeptIdentity {
  raw: string[];
  entries: QueueEntry[];
}

const FENCE_MS = 10_000;

export interface QueueSnapshot {
  source?: string[];
  unconfirmed?: number[];
  pending?: QueueCandidate[];
  own: number;
  rows: QueueEntry[];
  next: number;
  accepted: string[];
  edit?: QueueEdit;
  fence?: EditFence;
  keptIdentity?: KeptIdentity;
  /** The current push repeats a known pre-edit shape; a delayed copy may show a placeholder briefly. */
  staleShape?: boolean;
}

function matchesRows(raw: string[], rows: QueueEntry[]): boolean {
  return raw.length === rows.length && raw.every((text, i) => text === rows[i].raw);
}

function sameStrings(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((text, i) => text === b[i]);
}

function fenceLive(fence: EditFence | undefined, now: number): fence is EditFence {
  return Boolean(fence && now < fence.until);
}

/** The hub publishes strings, so existing occurrences get first claim on the new snapshot. Only a new occurrence
 *  can accept a local send, and it accepts at most one. Keep the local key and photos until that row leaves. */
function reconcile(previous: QueueSnapshot, source: string[] | undefined, own: number, pending: QueueCandidate[], now: number): QueueSnapshot {
  const rawRows = (source ?? []).slice(0, own);
  const owned = new Set(previous.rows.filter((r) => !r.id.startsWith("server:")).map((r) => r.id));
  const candidates = pending.filter((p) => p.before && !owned.has(p.id));
  const edit = previous.edit;
  const fence = fenceLive(previous.fence, now) ? previous.fence : undefined;
  const keptIdentity = previous.keptIdentity;
  // When our edit is reflected in the push, prefer the exact retained occurrences over the wire's identical strings.
  const unchanged = edit && matchesRows(rawRows, edit.before);
  const applied = edit && !unchanged && matchesRows(rawRows, edit.kept);
  // A dequeue consumes the oldest sendable occurrence, skipping inputs held for review.
  // Match counts independently of later appends so equal messages keep their own ids and photos.
  const removed = new Map<string, number>();
  for (const { raw } of previous.rows) removed.set(raw, (removed.get(raw) ?? 0) + 1);
  for (const raw of rawRows) removed.set(raw, (removed.get(raw) ?? 0) - 1);
  const available = applied ? edit!.kept.slice() : previous.rows.filter(({ raw }, i) => {
    const count = removed.get(raw)!;
    if (count <= 0 || previous.unconfirmed?.includes(i)) return true;
    removed.set(raw, count - 1);
    return false;
  });
  const accepted: string[] = [];
  let next = previous.next;
  const rows = rawRows.map((raw, index) => {
    const old = available.findIndex((r) => r.raw === raw);
    const retained = old !== -1 ? available.splice(old, 1)[0] : undefined;
    if (retained && !retained.id.startsWith("server:")) return retained;
    // A push may precede the POST callback that supplies `before`. Revisit server rows, but never claim an
    // occurrence already present at dispatch (including an older message with exactly the same quote cards).
    const occurrence = rawRows.slice(0, index + 1).filter((text) => text === raw).length;
    const beforeCount = (p: QueueCandidate) => p.before!.filter((text) => text === raw).length;
    // A resend made after the edit may snapshot the stale pre-edit queue. Its new occurrence is the one appended
    // past the confirmed kept shape, so accept a candidate whose `before` matches that pre-edit shape even though
    // its occurrence count equals the stale snapshot's.
    const fenceEligible = (p: QueueCandidate) =>
      Boolean(
        fence && p.before &&
        fence.before.some((shape) => sameStrings(p.before!, shape)) &&
        index >= (keptIdentity?.raw.length ?? 0),
      );
    const eligible = (p: QueueCandidate) => occurrence > beforeCount(p) || fenceEligible(p);
    const match = candidates.findIndex((p) => eligible(p) && p.raw === raw && (raw || p.images?.length));
    const i = match !== -1 ? match : candidates.findIndex((p) => eligible(p) && matches(raw, p));
    if (i === -1) return retained ?? { id: `server:${next++}`, raw };
    const [local] = candidates.splice(i, 1);
    accepted.push(local.id);
    return { id: local.id, raw, images: local.images };
  });
  // The wire returned to the confirmed kept shape after a stale predecessor. Occurrence counting may have paired
  // the surviving local rows with the placeholder from the stale copy; restore their real ids by position. A real
  // dequeue that changes the shape does not match here, so a delivered row's id is never pinned to a survivor.
  const returningKept = Boolean(keptIdentity && sameStrings(rawRows, keptIdentity.raw));
  if (returningKept && keptIdentity) {
    for (let i = 0; i < keptIdentity.entries.length && i < rows.length; i++) {
      const kept = keptIdentity.entries[i];
      if (kept && !kept.id.startsWith("server:")) rows[i] = { ...kept, raw: rawRows[i] };
    }
  }
  // Keep the identity while the wire repeats either the kept or the pre-edit shape. Any other shape is a real
  // change (dequeue or a new send), so the old ids no longer describe the queue.
  const staleShape = fence?.before.some((shape) => sameStrings(rawRows, shape)) ?? false;
  const nextIdentity = keptIdentity && (returningKept || staleShape) ? keptIdentity : undefined;
  return {
    source, own, rows, next, accepted,
    edit: unchanged ? edit : applied ? edit : undefined,
    fence,
    keptIdentity: nextIdentity,
    staleShape,
  };
}

function initial(pending: QueueCandidate[]): QueueSnapshot {
  const before = pending.find((p) => p.before)?.before;
  const rows = (before ?? []).map((raw, i) => ({ raw, id: `server:${i}` }));
  return { source: before, own: rows.length, rows, next: rows.length, accepted: [] };
}

export function useQueueEntries(session: Session, pending: QueueCandidate[], memory?: RefObject<QueueSnapshot | undefined>, onAccepted?: (ids: string[]) => void) {
  const [previous, setPrevious] = useState(() => memory?.current ?? initial(pending));
  const source = session.queued;
  const count = source?.length ?? 0;
  const own = count - Math.min(Math.max(session.queued_relayed ?? 0, 0), count);
  let snapshot = previous;
  if (source !== previous.source || session.queued_unconfirmed !== previous.unconfirmed || own !== previous.own || (pending !== previous.pending && (pending.length > 0 || (previous.pending?.length ?? 0) > 0))) {
    snapshot = { ...reconcile(previous, source, own, pending, Date.now()), pending, unconfirmed: session.queued_unconfirmed };
    setPrevious(snapshot);
  }
  const { rows, accepted } = snapshot;
  useLayoutEffect(() => {
    if (memory) memory.current = snapshot;
  }, [memory, snapshot]);
  useLayoutEffect(() => {
    if (accepted.length) onAccepted?.(accepted);
  }, [accepted, onAccepted]);

  // A local edit tells us exactly which occurrence survived, even if equal strings changed places. The identity
  // record lets a late pre-edit push (or its retreat) relabel rows without losing the real ids for the next delete.
  const planEdit = (keep: number[]) => {
    const edit = { before: rows, kept: keep.map((i) => rows[i]) };
    const shape = (entries: QueueEntry[]) => entries.map((r) => r.raw);
    const beforeShape = shape(edit.before);
    setPrevious((s) => {
      const fence = fenceLive(s.fence, Date.now()) ? s.fence : { before: [], until: 0 };
      const before = fence.before.some((shape) => sameStrings(beforeShape, shape))
        ? fence.before
        : [...fence.before, beforeShape];
      return {
        ...s,
        edit,
        fence: { before, until: Date.now() + FENCE_MS },
        keptIdentity: { raw: shape(edit.kept), entries: edit.kept.slice() },
      };
    });
    // `failed` means the request was refused/errored: the server queue is unchanged, so drop the edit fence. A
    // successful response leaves identity/fence for the late pushes; shape reconciliation handles both directions.
    return (ok: boolean, failed = false, _confirmedQueue?: string[]) => setPrevious((s) => {
      if (s.edit !== edit) return s;
      if (failed) return { ...s, edit: undefined, fence: undefined, keptIdentity: undefined };
      if (matchesRows(s.rows.map((r) => r.raw), edit.kept)) {
        return { ...s, rows: edit.kept, edit: undefined };
      }
      return s; // the successful edit's push is still on the way
    });
  };
  return { rows, accepted, planEdit, staleShape: Boolean(snapshot.staleShape) };
}

/** Keep local sends tied to the server's queue when the queue strip is hidden. */
export function QueueAcceptance({ session, pending, memory, onAccepted }: {
  session: Session;
  pending: QueueCandidate[];
  memory: RefObject<QueueSnapshot | undefined>;
  onAccepted: (ids: string[]) => void;
}) {
  useQueueEntries(session, pending, memory, onAccepted);
  return null;
}
