import { messageCustody } from './TransportPolicy.ts';
import type { MessageReceiptTarget } from './TransportPolicy.ts';
import { utf8Bytes } from './TranscriptCache.ts';

export interface XiaoYiTranscriptEntry {
  seq: number;
  kind: string;
  role: string;
  text: string;
  id?: string;
  clientMsgId?: string;
  withdrawn?: boolean;
  truncated?: boolean;
}

/** Transport success can also acknowledge custody. Only the manager owns retries. */
export type XiaoYiDelivery = 'submitted' | 'waiting' | 'failed' | 'pending' | 'unknown';

export function xiaoYiDelivery(reply: Record<string, Object>, operation: string,
  target: MessageReceiptTarget = 'agent'): XiaoYiDelivery {
  const state = reply['state'], delivered = reply['delivered'];
  if (state === 'unknown' || delivered === 'unknown' || reply['error'] !== undefined) return 'unknown';
  if (state === 'pending' || delivered === 'pending') return 'pending';
  if (delivered === 'later') {
    if (messageCustody(reply, operation, target) !== 'held') return 'unknown';
    const held = reply['undelivered'] as Record<string, Object>;
    return held['state'] === 'waiting' ? 'waiting' : 'failed';
  }
  if (reply['ok'] === false || state === 'failed' || delivered === 'none') return 'failed';
  // Older 200 responses have no delivery field. A new, unrecognized outcome is never success.
  if (delivered !== undefined && delivered !== 'yes') return 'unknown';
  if (state !== undefined && state !== 'done' && state !== 'delivered') return 'unknown';
  return 'submitted';
}

export function xiaoYiIntentStatus(delivery: XiaoYiDelivery): string {
  if (delivery === 'waiting') return 'queued';
  if (delivery === 'failed') return 'needs_screen';
  return delivery === 'submitted' ? 'ok' : delivery;
}

const MAX_ANSWER_BYTES: number = 128 * 1024;
const MAX_ANSWER_SEGMENTS: number = 512;

/**
 * One submitted question owns the interval from its exact echo to the next owner input.
 * The cursor covers lines, including lines with no visible item. Same-sequence updates
 * inside the owned interval reconcile in place (including streaming partial -> final
 * replacements, multi-block updates, and withdrawals), while pre-echo and post-close
 * lines stay isolated. Never combine history generations, skip a missing page, regress
 * the high-water cursor, or emit an earlier answer while waiting for the echo.
 */
export class XiaoYiReplyWindow {
  cursor: number;
  closed: boolean = false;
  private readonly operation: string;
  private readonly prompt: string;
  private readonly baseline: number;
  private history: string;
  private matched: boolean = false;
  private matchedLegacy: boolean = false;
  private echoSeq: number = -1;
  private closeSeq: number = -1;
  private legacy: boolean;
  private replyBySeq: Map<number, string[]> = new Map<number, string[]>();
  private cachedAnswer: string = '';
  private reconciling: boolean = false;
  private reconcileCursorPos: number = -1;

  constructor(operation: string, prompt: string, baseline: number, history: string, legacy: boolean) {
    this.operation = operation;
    this.prompt = prompt.trim();
    this.baseline = baseline;
    this.cursor = baseline;
    this.history = history;
    this.legacy = legacy;
  }

  /** Start an authoritative tail re-read from immediately before our matched owner echo. */
  beginReconcile(): boolean {
    if (!this.matched || this.echoSeq <= 0) return false;
    this.reconciling = true;
    this.reconcileCursorPos = Math.max(this.baseline, this.echoSeq - 1);
    return true;
  }

  /** Abort an unfinished reconciliation pass without mutating committed reply state. */
  cancelReconcile(): void {
    this.reconciling = false;
    this.reconcileCursorPos = -1;
  }

  isReconciling(): boolean {
    return this.reconciling;
  }

  /** Sequence cursor to request as `after_seq` on the next poll or reconciliation page. */
  pollCursor(): number {
    return this.reconciling ? this.reconcileCursorPos : this.cursor;
  }

  /** Sequence number of the matched owner echo, or -1 before matching. */
  matchedSeq(): number {
    return this.echoSeq;
  }

  /** True when at least one sequence line has been covered after the matched owner echo. */
  hasTailAfterEcho(): boolean {
    return this.matched && this.echoSeq > 0 && this.cursor > this.echoSeq;
  }

  private resolveSeqGroup(items: readonly XiaoYiTranscriptEntry[], start: number, end: number): XiaoYiTranscriptEntry[] {
    const resolved: XiaoYiTranscriptEntry[] = [];
    const byId = new Map<string, number>();
    for (let k = start; k < end; k++) {
      const entry = items[k];
      const id = entry.id ? entry.id : '';
      if (id) {
        const existingIndex = byId.get(id);
        if (existingIndex !== undefined) {
          resolved[existingIndex] = entry;
        } else {
          byId.set(id, resolved.length);
          resolved.push(entry);
        }
      } else {
        resolved.push(entry);
      }
    }
    return resolved;
  }

  advance(items: readonly XiaoYiTranscriptEntry[], from: number, to: number, history: string, more: boolean): boolean {
    if (history && this.history && history !== this.history) return false;
    if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < -1 || to < -1) return false;
    if (from >= 0 && to >= 0 && to < from) return false;

    const expectedCursor = this.reconciling ? this.reconcileCursorPos : this.cursor;
    if (from > expectedCursor) return false;
    if (!this.reconciling && to >= 0 && to < this.cursor) return false;
    if (this.reconciling && !more && to >= 0 && to < this.cursor) return false;

    const nextHistory = history ? history : this.history;
    const nextLegacy = (to >= 0 || from >= 0 || history !== '' || more) ? false : this.legacy;

    let prevSeq = 0;
    let maxSeq = 0;
    for (let i = 0; i < items.length; i++) {
      const seq = items[i].seq;
      if (!Number.isSafeInteger(seq) || seq <= 0 || (to >= 0 && seq > to)) return false;
      if (seq < prevSeq) return false;
      prevSeq = seq;
      if (seq > maxSeq) maxSeq = seq;
    }

    const nextCursorTarget = to < 0 ? Math.max(expectedCursor, maxSeq) : to;
    if (more && nextCursorTarget <= expectedCursor) return false;

    let nextMatched = this.matched;
    let nextMatchedLegacy = this.matchedLegacy;
    let nextEchoSeq = this.echoSeq;
    let nextClosed = this.closed;
    let nextCloseSeq = this.closeSeq;
    const nextReplyBySeq = new Map<number, string[]>();
    this.replyBySeq.forEach((value: string[], key: number): void => {
      nextReplyBySeq.set(key, value.slice());
    });
    const seenSeqs = new Set<number>();

    let i = 0;
    while (i < items.length) {
      const seq = items[i].seq;
      let j = i + 1;
      while (j < items.length && items[j].seq === seq) j++;
      seenSeqs.add(seq);

      if (seq > this.baseline) {
        const group = this.resolveSeqGroup(items, i, j);
        let hasUser = false;
        let hasOwnUser = false;
        let hasOwnWithdrawn = false;
        let hasAnyWithdrawnUser = false;
        let hasNonWithdrawnUser = false;
        let hasNonWithdrawnNonOwnUser = false;
        let hasLegacyPromptMatch = false;

        for (let k = 0; k < group.length; k++) {
          const item = group[k];
          if (item.role !== 'user') continue;
          hasUser = true;
          const own = this.operation !== '' && item.clientMsgId === this.operation;
          if (own) hasOwnUser = true;
          if (item.withdrawn) {
            hasAnyWithdrawnUser = true;
            if (own) hasOwnWithdrawn = true;
            continue;
          }
          hasNonWithdrawnUser = true;
          if (!own) hasNonWithdrawnNonOwnUser = true;
          if (!item.clientMsgId && (item.text || '').trim() === this.prompt) {
            hasLegacyPromptMatch = true;
          }
        }

        if (hasOwnWithdrawn) return false;

        if (!nextMatched) {
          if (hasUser && hasNonWithdrawnUser) {
            const matchedNow = hasOwnUser || (nextLegacy && hasLegacyPromptMatch);
            if (matchedNow) {
              nextMatched = true;
              nextMatchedLegacy = !hasOwnUser;
              nextEchoSeq = seq;
              nextReplyBySeq.clear();
            }
          }
        } else if (seq < nextEchoSeq) {
          // Pre-echo lines belong to an earlier turn and must never leak into this reply.
        } else if (seq === nextEchoSeq) {
          if (!hasUser || hasAnyWithdrawnUser || !hasNonWithdrawnUser) return false;
          const stillOwn = hasOwnUser || (nextMatchedLegacy && hasLegacyPromptMatch);
          if (!stillOwn) return false;
        } else if (hasUser) {
          nextReplyBySeq.delete(seq);
          if (hasNonWithdrawnNonOwnUser) {
            nextClosed = true;
            if (nextCloseSeq < 0 || seq < nextCloseSeq) {
              nextCloseSeq = seq;
            }
            for (const existingSeq of Array.from(nextReplyBySeq.keys())) {
              if (existingSeq >= nextCloseSeq) {
                nextReplyBySeq.delete(existingSeq);
              }
            }
          }
        } else if (!nextClosed || seq < nextCloseSeq) {
          const groupSegments: string[] = [];
          for (let k = 0; k < group.length; k++) {
            const item = group[k];
            if (item.role !== 'assistant' || item.kind !== 'text' || item.withdrawn) continue;
            if (item.truncated) return false;
            const clean = (item.text || '').trim();
            if (!clean) continue;
            if (groupSegments.length >= MAX_ANSWER_SEGMENTS || clean.length > MAX_ANSWER_BYTES) return false;
            groupSegments.push(clean);
          }
          if (groupSegments.length > 0) {
            nextReplyBySeq.set(seq, groupSegments);
          } else {
            nextReplyBySeq.delete(seq);
          }
        }
      }

      i = j;
    }

    // When the server attests an authoritative (from, to] span, prune superseded seqs that
    // disappeared inside it (e.g. folded or retracted lines) and fail closed if our echo vanished.
    if (from >= 0 && to >= 0) {
      if (nextMatched && nextEchoSeq > from && nextEchoSeq <= to && !seenSeqs.has(nextEchoSeq)) {
        return false;
      }
      for (const existingSeq of Array.from(nextReplyBySeq.keys())) {
        if (existingSeq > from && existingSeq <= to && !seenSeqs.has(existingSeq)) {
          nextReplyBySeq.delete(existingSeq);
        }
      }
    }

    const orderedSeqs = Array.from(nextReplyBySeq.keys()).sort((a: number, b: number): number => a - b);
    const flatSegments: string[] = [];
    let totalBytes = 0;
    for (let s = 0; s < orderedSeqs.length; s++) {
      const parts = nextReplyBySeq.get(orderedSeqs[s]);
      if (!parts) continue;
      for (let p = 0; p < parts.length; p++) {
        const part = parts[p];
        if (flatSegments.length >= MAX_ANSWER_SEGMENTS || part.length > MAX_ANSWER_BYTES) return false;
        totalBytes += utf8Bytes(part) + (flatSegments.length > 0 ? 2 : 0);
        if (totalBytes > MAX_ANSWER_BYTES) return false;
        flatSegments.push(part);
      }
    }

    this.history = nextHistory;
    this.legacy = nextLegacy;
    this.matched = nextMatched;
    this.matchedLegacy = nextMatchedLegacy;
    this.echoSeq = nextEchoSeq;
    this.closed = nextClosed;
    this.closeSeq = nextCloseSeq;
    this.replyBySeq = nextReplyBySeq;
    this.cachedAnswer = nextMatched ? flatSegments.join('\n\n') : '';
    if (this.reconciling) {
      if (more) {
        this.reconcileCursorPos = nextCursorTarget;
        this.cursor = Math.max(this.cursor, nextCursorTarget);
      } else {
        this.cursor = Math.max(this.cursor, nextCursorTarget);
        this.reconciling = false;
        this.reconcileCursorPos = -1;
      }
    } else {
      this.cursor = Math.max(this.cursor, nextCursorTarget);
    }
    return true;
  }

  acceptsQuestion(): boolean { return !this.closed && this.matched; }
  answer(): string { return this.matched ? this.cachedAnswer : ''; }
}
