import { sha256Hex } from './DraftSha256.ts';

export const MAX_ACCEPTED_TASKS: number = 8192;
export const MAX_PENDING_REPLIES: number = 64;
export const REPLY_WINDOW_MS: number = 10 * 60 * 1000;
export const REPLAY_WINDOW_MS: number = 24 * 60 * 60 * 1000;

export interface A2AReplayStore {
  readReplay: (questions?: boolean) => Promise<string>;
  replaceReplay: (previous: string, next: string, questions?: boolean) => Promise<boolean>;
}

// A redelivery may have a newly allocated task ID. Distinct messages on a single
// task (including answers) must still get distinct, transport-safe operation IDs.
export function a2aOperationId(taskId: string, messageId?: string): string {
  // The health intake endpoint also uses this value as a UUID primary key.
  const hex = sha256Hex(messageId ? 'xiaoyi:message:' + messageId : 'xiaoyi:task:' + taskId);
  return hex.slice(0, 8) + '-' + hex.slice(8, 12) + '-8' + hex.slice(13, 16) + '-8' + hex.slice(17, 20) + '-' + hex.slice(20, 32);
}

// Reserve before dispatch: a crash between the Hub commit and its acknowledgement
// must not admit a second write. Only digests and timestamps enter the sandbox.
// At most 16,384 fixed-size entries fit below the relational store's 2 MiB read limit.
export async function reserveA2AMutation(store: A2AReplayStore, taskId: string, messageId: string | undefined,
  reply: boolean): Promise<boolean> {
  const task = sha256Hex('task:' + taskId);
  const message = messageId ? sha256Hex('message:' + messageId) : '';
  return updateLedger(store, false, (live: Record<string, number>, now: number): Record<string, number> | undefined => {
    const count = Object.keys(live).length;
    if ((!reply && live[task] !== undefined) || (message && live[message] !== undefined)) return undefined;
    if (count + (live[task] === undefined ? 1 : 0) + (message ? 1 : 0) > MAX_ACCEPTED_TASKS * 2) return undefined;
    live[task] = now;
    if (message) live[message] = now;
    return live;
  });
}

export function conversationKey(scope: string, machine: string, session: string): string {
  return sha256Hex(JSON.stringify([scope, machine, session]));
}

// Persist only the target digest and timestamp, not the question or a reusable
// reply capability. After a restart the old turn is fenced until its expiry.
export interface QuestionClaim {
  key: string;
  issuedAt: number;
}

// Fast rejection before resolving (possibly creating) a main conversation.
// The compare-and-swap below remains authoritative if another engine races us.
export async function hasQuestionCapacity(store: A2AReplayStore): Promise<boolean> {
  const live = liveEntries(await store.readReplay(true), Date.now(), REPLY_WINDOW_MS);
  return Object.keys(live).length < MAX_PENDING_REPLIES;
}

export async function reserveQuestion(store: A2AReplayStore, key: string,
  previous?: QuestionClaim): Promise<QuestionClaim> {
  const claim: QuestionClaim = { key: key, issuedAt: Date.now() };
  const reserved = await updateLedger(store, true, (live: Record<string, number>, now: number): Record<string, number> | undefined => {
    // Renew an owned slot in place. Never drop the fence between questions.
    if (previous && previous.key !== key) return undefined;
    if (live[key] !== previous?.issuedAt || (!previous && Object.keys(live).length >= MAX_PENDING_REPLIES)) return undefined;
    claim.issuedAt = now;
    live[key] = now;
    return live;
  });
  if (!reserved) throw new Error('xiaoyi_needs_screen');
  return claim;
}

export async function releaseQuestion(store: A2AReplayStore, claim: QuestionClaim): Promise<void> {
  const remove = (live: Record<string, number>): Record<string, number> | undefined => {
    if (live[claim.key] !== claim.issuedAt) return undefined;
    const remaining: Record<string, number> = {};
    for (const key of Object.keys(live)) {
      if (key !== claim.key) remaining[key] = live[key];
    }
    return remaining;
  };
  // Only retry the conditional cleanup, never turn a committed send into a
  // retryable failure. If storage stays down, the persisted fence expires.
  for (let attempt = 0; attempt < 2; attempt++) {
    try {
      await updateLedger(store, true, remove, MAX_PENDING_REPLIES + 1);
      return;
    } catch (_) {}
  }
}

function liveEntries(raw: string, now: number, ttl: number): Record<string, number> {
  const ledger: Record<string, number> = raw ? JSON.parse(raw) as Record<string, number> : {};
  if (!ledger || typeof ledger !== 'object' || Array.isArray(ledger)) throw new Error('xiaoyi_needs_screen');
  const live: Record<string, number> = {};
  for (const key of Object.keys(ledger)) {
    const at = ledger[key];
    if (!/^[a-f0-9]{64}$/.test(key) || !Number.isSafeInteger(at)) throw new Error('xiaoyi_needs_screen');
    if (now - at < ttl) live[key] = at;
  }
  return live;
}

async function updateLedger(store: A2AReplayStore, questions: boolean,
  change: (live: Record<string, number>, now: number) => Record<string, number> | undefined,
  attempts: number = 8): Promise<boolean> {
  for (let attempt = 0; attempt < attempts; attempt++) {
    const previous = await store.readReplay(questions);
    const now = Date.now();
    const live = liveEntries(previous, now, questions ? REPLY_WINDOW_MS : REPLAY_WINDOW_MS);
    const next = change(live, now);
    if (!next) return false;
    if (await store.replaceReplay(previous, JSON.stringify(next), questions)) return true;
  }
  return false;
}
