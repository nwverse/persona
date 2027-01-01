import { sha256Hex } from './DraftSha256.ts';
import type { Action, ChatPatch, LaunchPatch } from './rustcore/WireTypes';

/** Captured at the same verified publication as the bounded relational-store fallback. */
export interface StorageTail {
  readonly items: string;
  readonly history: string | null;
  readonly covered: number;
  readonly hasMore: boolean | null;
  readonly loadedOnce: boolean;
}

export interface StorageBatch {
  actions: Action[];
  launch?: string;
  chat?: string;
  foldMode?: string;
  tail?: StorageTail;
  committed?: number | null;
}

/** The production port is borrowed by a taskpool task; host replay uses the same ordered commands. */
export interface StoragePort {
  dispatch(action: Action): boolean | Promise<boolean>;
  flush(timeoutMillis: number): boolean | Promise<boolean>;
  drain(chat: string): ChatPatch | null | Promise<ChatPatch | null>;
  drainLaunch(scope: string): LaunchPatch | null | Promise<LaunchPatch | null>;
}

export interface StorageCoreClient {
  execute(batch: StorageBatch): Promise<string>;
  close(): void | Promise<void>;
}

type StorageFactory = () => StorageCoreClient;
type EraseDirectory = (path: string) => Promise<void>;
let factory: StorageFactory | null = null;
let eraseDirectory: EraseDirectory | null = null;

export function registerStorageCoreFactory(create: StorageFactory | null, erase: EraseDirectory | null): void {
  factory = create;
  eraseDirectory = erase;
}

export function storageDiagnostic(operation: string): void {
  // Never log a native error: it may include the sandbox path or a JSON fragment.
  console.warn('core_storage: ' + operation + '; using local cache');
}

/** Rebuild array delimiters only. Parsing an item and re-encoding it would drop repeated keys (#8227). */
function transcriptText(patch: ChatPatch, foldMode?: string): string {
  if (!patch.loaded_once || patch.verified || !patch.ops.length) return '';
  const items: string[] = [];
  for (const op of patch.ops) {
    if (op.kind !== 'insert' || op.index !== items.length) return '';
    items.push(op.json);
  }
  const meta = JSON.stringify({ covered: patch.covered, history: patch.history, hasMore: patch.has_more,
    loadedOnce: patch.loaded_once, foldMode: foldMode || undefined });
  return '{"items":[' + items.join(',') + '],' + meta.slice(1);
}

/** Only run on a background worker. No network requests, UI callbacks or shared continuity handles. */
export async function executeStorageBatch(port: StoragePort, batch: StorageBatch): Promise<string> {
  const chat = batch.chat;
  const tail = batch.tail;
  if (chat && tail) {
    // A committed cache publication is a replacement, not a delta over yesterday's files. Start clean on rewind.
    const items = tail.items;
    batch.actions.push({ kind: 'open_chat', chat, snapshot: {
      items_json: '[]', history: null, covered: 0, has_more: null, loaded_once: false } },
      { kind: 'chat', chat, event: { kind: 'latest', batch: {
        items_json: items, history: tail.history, from_seq: null, to_seq: tail.covered,
        committed_to_seq: batch.committed ?? null, backlog: true, has_more: tail.hasMore, more_after: false } } },
      { kind: 'close_chat', chat });
  }
  for (const action of batch.actions) {
    if (!await port.dispatch(action)) throw new Error('storage_dispatch');
  }
  if (!await port.flush(5000)) throw new Error('storage_timeout');
  if (batch.launch) {
    const patch = await port.drainLaunch(batch.launch);
    if (!patch || !patch.version) throw new Error('storage_wake');
    // Harmony keeps one mixed roster envelope, including conversations, held receipts and sanitized sidebar state.
    const rows = patch.snapshot?.sessions_json;
    return rows && rows.startsWith('[{') && rows.endsWith('}]') ? rows.slice(1, -1) : '';
  }
  if (chat && !tail) {
    try {
      const patch = await port.drain(chat);
      if (!patch || !patch.version) throw new Error('storage_wake');
      return transcriptText(patch, batch.foldMode);
    } finally {
      if (!await port.dispatch({ kind: 'close_chat', chat })) throw new Error('storage_close');
    }
  }
  return '';
}

interface Binding {
  scope: string;
  hub: string;
  chat?: string;
}

function binding(key: string): Binding | undefined {
  const isChat = key.startsWith('transcript:');
  if (!isChat && !key.startsWith('snapshot:')) return undefined;
  try {
    const raw = key.slice(key.indexOf(':') + 1);
    const target = isChat ? JSON.parse(raw) as string[] : [];
    if (isChat && (!Array.isArray(target) || target.length !== 4 || !target.every((s: string): boolean => typeof s === 'string') ||
      !target[3] || JSON.stringify(target) !== raw)) return undefined;
    const scope = isChat ? target[0] : raw;
    if (!scope.startsWith('[')) return undefined;
    const pair = JSON.parse(scope) as string[];
    if (!Array.isArray(pair) || pair.length !== 2 || typeof pair[0] !== 'string' || !pair[0].trim() ||
      typeof pair[1] !== 'string' || JSON.stringify(pair) !== scope) return undefined;
    // The target includes row kind. A conversation and an Agent session may share both machine and id.
    return { scope, hub: pair[0], chat: isChat ? scope + '|tail/' + sha256Hex(raw) : undefined };
  } catch (_) {
    storageDiagnostic('invalid owner');
    return undefined;
  }
}

/** One FIFO and native handle per open database session, shared by detached windows. */
export class CoreStorageDriver {
  private readonly root: string;
  private readonly create: StorageFactory | null;
  private readonly erase: EraseDirectory | null;
  private client?: StorageCoreClient;
  private scopes: Map<string, string> = new Map();
  private queue: Promise<void> = Promise.resolve();
  private closed: boolean = false;
  private disabled: boolean = false;
  private joining?: Promise<boolean>;
  private timer: number = -1;
  private due: Map<string, number> = new Map();
  private written: Map<string, number> = new Map();

  constructor(root: string, create: StorageFactory | null = factory, erase: EraseDirectory | null = eraseDirectory) {
    this.root = root;
    this.create = create;
    this.erase = erase;
  }

  get available(): boolean { return !!this.create && !this.closed && !this.disabled; }

  private directory(hub: string): string { return this.root + '/' + sha256Hex(JSON.stringify(hub)); }

  private release(): Promise<boolean> {
    if (this.joining) return this.joining;
    this.cancelTimer();
    this.due.clear();
    this.written.clear();
    this.scopes.clear();
    const client = this.client;
    if (!client) return Promise.resolve(true);
    this.joining = Promise.resolve().then(() => client.close()).then((): boolean => {
      this.client = undefined;
      return true;
    }, (): boolean => {
      storageDiagnostic('join failed');
      return false;
    }).finally((): void => { this.joining = undefined; });
    return this.joining;
  }

  private submit(work: () => Promise<string>): Promise<string> {
    if (this.closed || this.disabled) return Promise.resolve('');
    const result = this.queue.then(async (): Promise<string> => {
      if (this.disabled) return '';
      try { return await work(); } catch (_) {
        storageDiagnostic('native failure');
        this.disabled = true;
        // Let the caller use TS straight away even if the native worker timed out on disk IO.
        this.release();
        return '';
      }
    });
    this.queue = result.then((): void => {});
    return result;
  }

  private run(owner: Binding, batch: StorageBatch): Promise<string> {
    if (!this.client) {
      if (!this.create) throw new Error('storage_unavailable');
      this.client = this.create();
    }
    if (!this.scopes.has(owner.scope)) {
      this.scopes.set(owner.scope, owner.hub);
      batch.actions.unshift({ kind: 'add_scope', id: owner.scope, path: this.directory(owner.hub) + '/' + sha256Hex(owner.scope) });
    }
    return this.client.execute(batch);
  }

  async restore(key: string, foldMode: string | undefined, current: () => boolean): Promise<string> {
    const owner = binding(key);
    if (!owner || !current()) return '';
    const value = await this.submit(async (): Promise<string> => {
      if (!current()) return '';
      if (owner.chat) return this.run(owner, { actions: [{ kind: 'open_chat_stored', chat: owner.chat }], chat: owner.chat, foldMode });
      return this.run(owner, { actions: [{ kind: 'restore_launch', scope: owner.scope }], launch: owner.scope });
    });
    if (!current() || this.closed) return '';
    if (!value && !this.disabled) storageDiagnostic('miss or damaged file');
    return value;
  }

  /** LocalStore calls this only after its original row has committed and while that pairing epoch is live. */
  save(key: string, value: string, tail?: StorageTail, committed?: number | null): Promise<string> {
    const owner = binding(key);
    if (!owner) return Promise.resolve('');
    if (owner.chat) {
      if (!tail) return Promise.resolve('');
      return this.submit((): Promise<string> => this.run(owner, { actions: [], chat: owner.chat, tail, committed }));
    }
    return this.submit((): Promise<string> => {
      const now = this.now();
      const tick = this.tick(now);
      const scope = owner.scope;
      if (!this.due.has(scope)) this.due.set(scope, Math.max(now + 2, (this.written.get(scope) ?? 0) + 60));
      this.schedule();
      return this.run(owner, { actions: [tick, { kind: 'save_launch', scope, snapshot: {
        machines_json: '[]', sessions_json: '[' + value + ']', interactions_json: '[]', assistant_json: null,
        managers_json: null, default_manager: null, picked_json: null, picked_manager: null, saved_at_unix: now
      } }] });
    });
  }

  private now(): number { return Math.floor(Date.now() / 1000); }

  // Only schedule clock samples. The Rust worker decides whether a write is due and coalesces replacements.
  private tick(now: number, force: boolean = false): Action {
    this.due.forEach((at: number, scope: string): void => {
      if (force || at <= now) {
        this.written.set(scope, now);
        this.due.delete(scope);
      }
    });
    return { kind: 'tick', now_unix: now };
  }

  private cancelTimer(): void {
    if (this.timer !== -1) clearTimeout(this.timer);
    this.timer = -1;
  }

  private schedule(): void {
    this.cancelTimer();
    if (this.closed || !this.due.size) return;
    const tickTime = Math.min(...Array.from(this.due.values()));
    this.timer = setTimeout((): void => {
      this.timer = -1;
      this.submit(async (): Promise<string> => {
        if (!this.client) return '';
        const tick = this.tick(this.now());
        this.schedule();
        return this.client.execute({ actions: [tick] });
      });
    }, Math.max(1, Math.min(60000, tickTime * 1000 - Date.now())));
  }

  async flush(): Promise<void> {
    await this.submit(async (): Promise<string> => {
      this.cancelTimer();
      if (!this.client) return '';
      return this.client.execute({ actions: [this.tick(this.now(), true), { kind: 'flush_storage' }] });
    });
  }

  async invalidate(key: string): Promise<void> {
    if (key.startsWith('transcript:')) {
      await this.save(key, '', { items: '[]', history: null, covered: 0, hasMore: null, loadedOnce: false });
    } else if (key.startsWith('snapshot:')) {
      await this.save(key, '');
      await this.flush();
    }
  }

  /** RemoveScope cancels pending launches but does not delete anything. Erase even managers not opened this run. */
  async removeHub(hub: string): Promise<void> {
    await this.submit(async (): Promise<string> => {
      const actions: Action[] = [];
      this.scopes.forEach((group: string, id: string): void => {
        if (group !== hub) return;
        actions.push({ kind: 'remove_scope', id });
        this.scopes.delete(id);
        this.due.delete(id);
        this.written.delete(id);
      });
      this.schedule();
      return this.client && actions.length ? this.client.execute({ actions }) : '';
    });
    if (this.closed) await this.queue;
    if ((this.disabled || this.closed) && !await this.release()) throw new Error('storage_close');
    if (!this.erase) throw new Error('storage_erase');
    await this.erase(this.directory(hub));
  }

  async close(): Promise<void> {
    if (!this.closed) {
      const pending = this.flush();
      this.closed = true;
      this.cancelTimer();
      this.queue = pending;
    }
    await this.queue;
    if (!await this.release()) throw new Error('storage_close');
  }
}
