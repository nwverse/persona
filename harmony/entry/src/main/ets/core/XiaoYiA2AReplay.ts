import { sha256Hex } from './DraftSha256.ts';

export const MAX_ACCEPTED_TASKS: number = 8192;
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
  return updateLedger(store, false, (live: Record<string, number>, now: number): boolean => {
    const count = Object.keys(live).length;
    if ((!reply && live[task] !== undefined) || (message && live[message] !== undefined)) return false;
    if (count + (live[task] === undefined ? 1 : 0) + (message ? 1 : 0) > MAX_ACCEPTED_TASKS * 2) return false;
    live[task] = now;
    if (message) live[message] = now;
    return true;
  });
}

export function conversationKey(selection: string, machine: string, session: string): string {
  return sha256Hex(JSON.stringify([selection, machine, session]));
}

// Persist only the target digest and timestamp, not the question or a reusable
// reply capability. After a restart the old turn is fenced until its expiry.
export async function questionAvailable(store: A2AReplayStore, key: string, issuedAt?: number): Promise<boolean> {
  const live = liveEntries(await store.readReplay(true), Date.now(), REPLY_WINDOW_MS);
  return live[key] === issuedAt;
}

export async function setQuestion(store: A2AReplayStore, key: string, issuedAt: number, release: boolean): Promise<boolean> {
  return updateLedger(store, true, (live: Record<string, number>): boolean => {
    if (release) {
      if (live[key] !== issuedAt) return false;
      delete live[key];
    } else {
      if (live[key] !== undefined || Object.keys(live).length >= 64) return false;
      live[key] = issuedAt;
    }
    return true;
  });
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
  change: (live: Record<string, number>, now: number) => boolean): Promise<boolean> {
  for (let attempt = 0; attempt < 8; attempt++) {
    const previous = await store.readReplay(questions);
    const now = Date.now();
    const live = liveEntries(previous, now, questions ? REPLY_WINDOW_MS : REPLAY_WINDOW_MS);
    if (!change(live, now)) return false;
    if (await store.replaceReplay(previous, JSON.stringify(live), questions)) return true;
  }
  return false;
}
