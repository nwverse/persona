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

/** A delayed session push still carrying the queue shape just edited. It is ignored for a short window unless a
 *  fresh local send explains the extra occurrence. The window bounds hiding genuine same-text sends from another
 *  device; a local resend always carries its own candidate and passes through immediately. */
interface EditFence {
  before: string[][];
  kept: string[][];
  until: number;
}

const FENCE_MS = 10_000;

export interface QueueSnapshot {
  source?: string[];
  /** Queue strings QueuePanel should render, including relayed rows. A held stale copy replaces the own slice with
   *  the kept rows, so the panel never draws the placeholder the stale snapshot would produce. */
  viewQueued?: string[];
  unconfirmed?: number[];
  pending?: QueueCandidate[];
  own: number;
  rows: QueueEntry[];
  next: number;
  accepted: string[];
  edit?: QueueEdit;
  fence?: EditFence;
  /** The current push repeats a confirmed edit's pre-edit shape and was held: rows keep their identities. */
  held?: boolean;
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
  // When our edit is reflected in the push, prefer the exact retained occurrences over the wire's identical strings.
  const unchanged = edit && matchesRows(rawRows, edit.before);
  const applied = edit && !unchanged && matchesRows(rawRows, edit.kept);
  // A delayed copy of the pre-edit queue must not turn the surviving row into a server placeholder. A fresh local
  // send is the one legitimate reason for the extra occurrence, and its candidate claims it in the normal pass.
  const staleShape = fence?.before.some((shape) => sameStrings(rawRows, shape)) ?? false;
  const unexplained = staleShape && !candidates.some((p) =>
    rawRows.some((raw, index) => {
      const occurrence = rawRows.slice(0, index + 1).filter((text) => text === raw).length;
      return occurrence > p.before!.filter((text) => text === raw).length && (p.raw === raw || matches(raw, p));
    }));
  if (staleShape && unexplained) {
    // After finish the edit object is gone; use the last confirmed kept shape recorded on the fence.
    const keptRaw = edit?.kept.map((r) => r.raw) ?? fence?.kept.at(-1) ?? [];
    const keptRows = edit?.kept ?? keptRaw.map((raw, i) => previous.rows[i] ?? { id: `server:${i}`, raw });
    const relayed = (source ?? []).slice(own);
    const viewQueued = [...keptRaw, ...relayed];
    return {
      // Keep the wire source/own so the unchanged push does not reconcile again; only the rendered view is held.
      source, own, rows: keptRows.slice(0, keptRaw.length), next: previous.next, accepted: [],
      viewQueued, edit: edit ? { ...edit } : undefined, fence, held: true,
    };
  }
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
    const eligible = (p: QueueCandidate) => occurrence > p.before!.filter((text) => text === raw).length;
    const match = candidates.findIndex((p) => eligible(p) && p.raw === raw && (raw || p.images?.length));
    const i = match !== -1 ? match : candidates.findIndex((p) => eligible(p) && matches(raw, p));
    if (i === -1) return retained ?? { id: `server:${next++}`, raw };
    const [local] = candidates.splice(i, 1);
    accepted.push(local.id);
    return { id: local.id, raw, images: local.images };
  });
  // A genuine candidate for a shape that also matched the fence proves the queue really grew: stop holding it.
  const nextFence = staleShape && accepted.length ? undefined : fence;
  return {
    source, own, rows, next, accepted,
    viewQueued: source,
    edit: unchanged ? edit : applied ? edit : undefined,
    fence: nextFence,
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

  // A local edit tells us exactly which occurrence survived, even if equal strings changed places. The fence keeps
  // the pre-edit shape so its late push cannot relabel the surviving rows as server placeholders.
  const planEdit = (keep: number[]) => {
    const edit = { before: rows, kept: keep.map((i) => rows[i]) };
    const shape = (entries: QueueEntry[]) => entries.map((r) => r.raw);
    const beforeShape = shape(edit.before);
    setPrevious((s) => {
      const fence = fenceLive(s.fence, Date.now()) ? s.fence : { before: [], kept: [], until: 0 };
      const before = fence.before.some((shape) => sameStrings(beforeShape, shape))
        ? fence.before
        : [...fence.before, beforeShape];
      const keptShape = shape(edit.kept);
      const kept = fence.kept.some((shape) => sameStrings(keptShape, shape))
        ? fence.kept
        : [...fence.kept, keptShape];
      return {
        ...s,
        edit,
        held: false,
        fence: { before, kept, until: Date.now() + FENCE_MS },
      };
    });
    // `failed` means the request was refused/errored: the server queue is unchanged, so drop the fence. A successful
    // response is authoritative: its queue shape releases the matching pre-edit fence (a mock/legacy response can
    // still name the old queue), while a mismatched response leaves the fence for the late confirming push.
    return (ok: boolean, failed = false, confirmedQueue?: string[]) => setPrevious((s) => {
      if (s.edit !== edit) return s;
      if (failed) return { ...s, edit: undefined, fence: undefined, held: false };
      let fence = fenceLive(s.fence, Date.now()) ? s.fence : undefined;
      if (confirmedQueue && fence) {
        const before = fence.before.filter((shape) => !sameStrings(shape, confirmedQueue));
        fence = before.length ? { ...fence, before } : undefined;
      }
      if (!ok) return { ...s, fence }; // the successful edit's push is still on the way
      if (matchesRows(s.rows.map((r) => r.raw), edit.kept)) {
        return { ...s, rows: edit.kept, viewQueued: shape(edit.kept), edit: undefined, fence, held: false };
      }
      return { ...s, fence };
    });
  };
  return { rows, accepted, planEdit, viewQueued: snapshot.viewQueued };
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
