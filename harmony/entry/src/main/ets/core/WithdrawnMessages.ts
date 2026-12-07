import type { TranscriptItem } from './Domain';

export interface WithdrawnSendRecord {
  readonly id: string;
  readonly text: string;
  readonly imageCount: number;
  readonly images: string[];
  readonly context: string;
  readonly at: number;
}

export interface WithdrawnRestoreCandidate {
  readonly id: string;
  readonly text: string;
  readonly imageCount: number;
  readonly images: string[];
  readonly context: string;
}

export interface WithdrawnPendingRef {
  readonly id: string;
  readonly createdAt?: number;
}

const MAX_OWN_SENDS: number = 30;
const MAX_OWN_SEND_IMAGES: number = 4;
const MAX_HANDLED_WITHDRAWN: number = 200;

function itemRecord(item: TranscriptItem): Record<string, Object> {
  return item as Object as Record<string, Object>;
}

function itemTextField(item: TranscriptItem, key: string): string {
  const value = itemRecord(item)[key];
  return typeof value === 'string' ? value.trim() : '';
}

function isInjectedUserItem(item: TranscriptItem, isExternalInjected?: (item: TranscriptItem) => boolean): boolean {
  const raw = itemRecord(item);
  if (raw['injected'] === true) return true;
  if (typeof raw['injected'] === 'string' && (raw['injected'] as string).trim().length > 0) return true;
  if (typeof raw['injected_kind'] === 'string' && (raw['injected_kind'] as string).trim().length > 0) return true;
  return isExternalInjected ? isExternalInjected(item) : false;
}

/** True when Claude Code took the turn back before answering (`item.withdrawn === true`, #24231). */
export function isWithdrawnItem(item: TranscriptItem): boolean {
  return itemRecord(item)['withdrawn'] === true;
}

/** Drops withdrawn transcript items without disturbing unaffected arrays. */
export function filterWithdrawnItems(items: readonly TranscriptItem[]): TranscriptItem[] {
  if (!items.some((item: TranscriptItem): boolean => isWithdrawnItem(item))) {
    return items.slice();
  }
  return items.filter((item: TranscriptItem): boolean => !isWithdrawnItem(item));
}

/** Collects `client_msg_id` values carried by withdrawn user items (for outbox/feedback settling). */
export function withdrawnClientMsgIds(items: readonly TranscriptItem[]): string[] {
  const seen = new Set<string>();
  const ids: string[] = [];
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (item.role !== 'user' || !isWithdrawnItem(item)) continue;
    const rawId = itemTextField(item, 'client_msg_id');
    if (!rawId) continue;
    const norm = rawId.toLowerCase();
    if (seen.has(norm)) continue;
    seen.add(norm);
    ids.push(rawId);
  }
  return ids;
}

/** Lowercase `client_msg_id` set of withdrawn user items in `items`. */
export function withdrawnClientMsgIdSet(items: readonly TranscriptItem[]): Set<string> {
  const set = new Set<string>();
  const ids = withdrawnClientMsgIds(items);
  for (let i = 0; i < ids.length; i++) {
    set.add(ids[i].toLowerCase());
  }
  return set;
}

/** Excludes withdrawn and injected items from edit-last-message eligibility (#24231). */
export function isEditableLastUserItem(item: TranscriptItem): boolean {
  if (item.role !== 'user' || item.kind !== 'text') return false;
  if (isWithdrawnItem(item)) return false;
  if (isInjectedUserItem(item)) return false;
  return itemTextField(item, 'from').length === 0;
}

export function filterEditableLastMessages(items: readonly TranscriptItem[]): TranscriptItem[] {
  return items.filter((item: TranscriptItem): boolean => isEditableLastUserItem(item));
}

/**
 * True when `clientMsgId` is a withdrawn message that is still the newest owner message in its chat:
 * - No later non-withdrawn owner user input exists after its last item;
 * - No non-matching pending outbox item on this device was created at or after `sentAt`.
 */
export function isNewestWithdrawnMessage(
  items: readonly TranscriptItem[],
  clientMsgId: string,
  pending: readonly WithdrawnPendingRef[] = [],
  sentAt?: number,
  isExternalInjected?: (item: TranscriptItem) => boolean
): boolean {
  const needle = clientMsgId.trim().toLowerCase();
  if (!needle) return false;
  let lastIdx = -1;
  for (let i = items.length - 1; i >= 0; i--) {
    const itemId = itemTextField(items[i], 'client_msg_id').toLowerCase();
    if (itemId && itemId === needle) {
      lastIdx = i;
      break;
    }
  }
  if (lastIdx < 0 || !isWithdrawnItem(items[lastIdx])) return false;

  for (let i = lastIdx + 1; i < items.length; i++) {
    const it = items[i];
    if (isWithdrawnItem(it)) continue;
    const itMsgId = itemTextField(it, 'client_msg_id').toLowerCase();
    if (itMsgId && itMsgId === needle) continue;
    if (it.role === 'user' && it.kind !== 'event' && itemTextField(it, 'from').length === 0 && !isInjectedUserItem(it, isExternalInjected)) {
      return false;
    }
  }

  const refSentAt = typeof sentAt === 'number' && Number.isFinite(sentAt) ? sentAt : 0;
  for (let i = 0; i < pending.length; i++) {
    const entry = pending[i];
    if (entry.id.trim().toLowerCase() === needle) continue;
    const entryAt = typeof entry.createdAt === 'number' && Number.isFinite(entry.createdAt)
      ? entry.createdAt
      : Number.MAX_SAFE_INTEGER;
    if (entryAt >= refSentAt) return false;
  }
  return true;
}

interface StoredOwnSend {
  target: string;
  id: string;
  text: string;
  imageCount: number;
  context: string;
  at: number;
}

interface PersistedOwnSends {
  entries?: StoredOwnSend[];
  handled?: string[];
}

/** Per-device recent-send book so only the sending device restores withdrawn messages into its composer, once. */
export class OwnSendsBook {
  private sends: StoredOwnSend[] = [];
  private memoryImages: Map<string, string[]> = new Map<string, string[]>();
  private handledOrder: string[] = [];
  private handledSet: Set<string> = new Set<string>();

  private keyFor(target: string, id: string): string {
    return target + '\n' + id.trim().toLowerCase();
  }

  noteSend(
    target: string,
    id: string,
    text: string,
    imageCount: number = 0,
    images: readonly string[] = [],
    context: string = '',
    at: number = Date.now()
  ): void {
    const cleanId = id.trim();
    if (!target || !cleanId) return;
    const normKey = this.keyFor(target, cleanId);
    if (this.handledSet.has(normKey)) return;
    const nextEntry: StoredOwnSend = {
      target,
      id: cleanId,
      text,
      imageCount: Math.max(imageCount, images.length),
      context,
      at
    };
    this.sends = this.sends
      .filter((entry: StoredOwnSend): boolean => this.keyFor(entry.target, entry.id) !== normKey)
      .concat([nextEntry]);
    if (this.sends.length > MAX_OWN_SENDS) {
      this.sends = this.sends.slice(this.sends.length - MAX_OWN_SENDS);
    }
    this.memoryImages.delete(normKey);
    if (images.length > 0) {
      this.memoryImages.set(normKey, images.slice());
      while (this.memoryImages.size > MAX_OWN_SEND_IMAGES) {
        const oldest = this.memoryImages.keys().next().value;
        if (oldest === undefined) break;
        this.memoryImages.delete(oldest);
      }
    }
  }

  hasHandled(target: string, id: string): boolean {
    if (!target || !id) return false;
    return this.handledSet.has(this.keyFor(target, id));
  }

  markHandled(target: string, id: string): void {
    const key = this.keyFor(target, id);
    if (this.handledSet.has(key)) return;
    this.handledSet.add(key);
    this.handledOrder.push(key);
    while (this.handledOrder.length > MAX_HANDLED_WITHDRAWN) {
      const removed = this.handledOrder.shift();
      if (removed !== undefined) {
        this.handledSet.delete(removed);
      }
    }
    this.sends = this.sends.filter((entry: StoredOwnSend): boolean => this.keyFor(entry.target, entry.id) !== key);
    this.memoryImages.delete(key);
  }

  takeSend(target: string, id: string): WithdrawnSendRecord | undefined {
    const key = this.keyFor(target, id);
    if (this.handledSet.has(key)) return undefined;
    const found = this.sends.find((entry: StoredOwnSend): boolean => this.keyFor(entry.target, entry.id) === key);
    if (!found) return undefined;
    const pics = this.memoryImages.get(key) || [];
    this.markHandled(target, id);
    return {
      id: found.id,
      text: found.text,
      imageCount: found.imageCount,
      images: pics.slice(),
      context: found.context,
      at: found.at
    };
  }

  peekNewestRestore(
    target: string,
    items: readonly TranscriptItem[],
    withdrawnIds: readonly string[],
    pending: readonly WithdrawnPendingRef[] = [],
    isExternalInjected?: (item: TranscriptItem) => boolean
  ): { candidate?: WithdrawnRestoreCandidate; handledIds: string[] } {
    let chosen: WithdrawnRestoreCandidate | undefined = undefined;
    const handledIds: string[] = [];
    for (let i = 0; i < withdrawnIds.length; i++) {
      const id = withdrawnIds[i];
      const key = this.keyFor(target, id);
      if (this.handledSet.has(key)) continue;
      const found = this.sends.find((e: StoredOwnSend): boolean => this.keyFor(e.target, e.id) === key);
      if (!found) continue;
      const pics = (this.memoryImages.get(key) || []).slice();
      handledIds.push(found.id);
      if (!isNewestWithdrawnMessage(items, id, pending, found.at, isExternalInjected)) continue;
      if (!found.text.trim() && !found.context.trim() && pics.length === 0) continue;
      chosen = {
        id: found.id,
        text: found.text,
        imageCount: found.imageCount,
        images: pics,
        context: found.context
      };
    }
    return { candidate: chosen, handledIds };
  }

  commitRestoreClaim(target: string, ids: readonly string[]): void {
    for (let i = 0; i < ids.length; i++) {
      this.markHandled(target, ids[i]);
    }
  }

  claimNewestRestore(
    target: string,
    items: readonly TranscriptItem[],
    withdrawnIds: readonly string[],
    pending: readonly WithdrawnPendingRef[] = [],
    isExternalInjected?: (item: TranscriptItem) => boolean
  ): WithdrawnRestoreCandidate | undefined {
    const plan = this.peekNewestRestore(target, items, withdrawnIds, pending, isExternalInjected);
    this.commitRestoreClaim(target, plan.handledIds);
    return plan.candidate;
  }

  exportJson(): string {
    return JSON.stringify({
      entries: this.sends,
      handled: this.handledOrder
    });
  }

  adoptJson(raw: string): void {
    if (!raw || raw.length > 262144) return;
    try {
      const parsed = JSON.parse(raw) as PersistedOwnSends;
      if (!parsed || typeof parsed !== 'object') return;
      if (Array.isArray(parsed.handled)) {
        for (let i = 0; i < parsed.handled.length; i++) {
          const item = parsed.handled[i];
          if (typeof item !== 'string' || !item.includes('\n') || this.handledSet.has(item)) continue;
          this.handledSet.add(item);
          this.handledOrder.push(item);
        }
        while (this.handledOrder.length > MAX_HANDLED_WITHDRAWN) {
          const removed = this.handledOrder.shift();
          if (removed !== undefined) this.handledSet.delete(removed);
        }
      }
      if (Array.isArray(parsed.entries)) {
        const merged: StoredOwnSend[] = [];
        const seen = new Set<string>();
        const all = parsed.entries.concat(this.sends);
        for (let i = 0; i < all.length; i++) {
          const entry = all[i];
          if (!entry || typeof entry.target !== 'string' || typeof entry.id !== 'string' || typeof entry.text !== 'string') continue;
          const key = this.keyFor(entry.target, entry.id);
          if (this.handledSet.has(key) || seen.has(key)) continue;
          seen.add(key);
          merged.push({
            target: entry.target,
            id: entry.id,
            text: entry.text,
            imageCount: typeof entry.imageCount === 'number' && Number.isFinite(entry.imageCount) ? Math.max(0, Math.floor(entry.imageCount)) : 0,
            context: typeof entry.context === 'string' ? entry.context : '',
            at: typeof entry.at === 'number' && Number.isFinite(entry.at) ? entry.at : 0
          });
        }
        this.sends = merged.length > MAX_OWN_SENDS ? merged.slice(merged.length - MAX_OWN_SENDS) : merged;
      }
    } catch (_) {
      // Ignore corrupt local cache entries cleanly.
    }
  }
}
