import type { SyncCommand, SyncEffect, SyncFrameMeta, SyncInput, SyncPhase, SyncReply, SyncTimer } from './rustcore/WireTypes';

/** The main event socket only. Pairing probes and private streams have their own handshake. */
export const HUB_SOCKET_FEATURES = 'sessions_list,counts_view,features_changed';

export interface SyncCoreClient {
  open(): void;
  sync(command: SyncCommand): Promise<SyncReply>;
  close(): void;
  now(): number;
}

export type SyncCoreFactory = () => SyncCoreClient;
let registered: SyncCoreFactory | null = null;

export function registerSyncCoreFactory(factory: SyncCoreFactory | null): void {
  registered = factory;
}

export function hasSyncCoreFactory(): boolean { return registered !== null; }

export interface SyncOpen {
  readonly generation: number;
  readonly query: string[][];
}

export interface SyncDriverHost {
  retry(open: SyncOpen): void;
  phase(phase: SyncPhase): void;
  fallback(): void;
}

/** Extract only metadata from an already admitted frame. A resumed hello's high watermark is not a replay event. */
export function syncFrameMeta(frame: Record<string, Object>): SyncFrameMeta {
  const type = frame['type'];
  const seq = frame['event_seq'];
  const stream = frame['event_stream'];
  // Bound the command and escaped upgrade path. Refetch rather than resume with a rounded watermark.
  const validSeq = typeof seq === 'number' && Number.isSafeInteger(seq);
  const validStream = type === 'hello' && typeof stream === 'string' && stream.length <= 512 &&
    (seq === undefined || seq === null || validSeq);
  return {
    kind: { kind: type === 'hello' ? 'hello' : type === 'hub_restarting' ? 'restarting' :
      type === 'extension_ui_stream' ? 'private_extension' : 'broadcast' },
    seq: validSeq ? seq as number : null,
    stream: validStream ? stream as string : null,
    resumed: type === 'hello' && frame['resumed'] === true
  };
}

export function socketOpening(effects: SyncEffect[]): SyncOpen | undefined {
  for (const effect of effects) if (effect.kind === 'open_socket') return effect;
  return undefined;
}

interface BroadcastBatch {
  generation: number;
  meta: SyncFrameMeta;
}

interface Scheduled {
  ticket: SyncTimer;
  handle: number;
}

function sameTimer(a: SyncTimer, b: SyncTimer): boolean {
  return a.kind.kind === b.kind.kind && a.id === b.id && a.at === b.at;
}

/**
 * One runtime per logical event subscription. The registry call waits for Rust on a background executor;
 * only this FIFO submits work to it. Closing retires the client before releasing any native resource.
 * A failed step discards the entire cursor rather than letting a partially applied stream resume.
 */
export class CoreSyncDriver {
  private client: SyncCoreClient | null;
  private readonly host: SyncDriverHost;
  private pending: Promise<void> = Promise.resolve();
  private readonly timers: Scheduled[] = [];
  private latest: number = 0;
  private started: boolean = false;
  private failed: boolean = false;
  private queued: number = 0;
  private broadcast?: BroadcastBatch;
  private displayed: SyncPhase = { kind: 'online' };

  private constructor(client: SyncCoreClient, host: SyncDriverHost) {
    this.client = client;
    this.host = host;
  }

  static open(host: SyncDriverHost, factory: SyncCoreFactory | null = registered): CoreSyncDriver | null {
    if (!factory) return null;
    let client: SyncCoreClient | undefined;
    try {
      client = factory();
      client.open();
      return new CoreSyncDriver(client, host);
    } catch (_) {
      if (client) CoreSyncDriver.release(client);
      return null;
    }
  }

  get shown(): SyncPhase { return this.displayed; }
  get active(): boolean { return this.client !== null; }
  get fellBack(): boolean { return this.failed; }

  private static release(client: SyncCoreClient): void {
    try { client.close(); } catch (_) {
      // The handle has already been detached. Never retry a close against another runtime.
      return;
    }
  }

  close(): void {
    const client = this.client;
    if (!client) return;
    this.client = null;
    this.broadcast = undefined;
    for (const entry of this.timers) clearTimeout(entry.handle);
    this.timers.length = 0;
    CoreSyncDriver.release(client);
  }

  private fail(): void {
    if (!this.client) return;
    this.failed = true;
    this.close();
    this.host.fallback();
  }

  /** Only adjacent broadcast maxima commute. Never fold a hello, restart, health change or failure into a burst. */
  note(generation: number, meta: SyncFrameMeta): void {
    if (!this.client || meta.kind.kind === 'private_extension' || (meta.kind.kind === 'broadcast' && meta.seq === null)) return;
    if (meta.kind.kind !== 'broadcast') { void this.step({ kind: 'frame', generation, meta }); return; }
    const last = this.broadcast;
    if (last && last.generation === generation) {
      if (meta.seq !== null && (last.meta.seq === null || meta.seq > last.meta.seq)) last.meta = meta;
      return;
    }
    const batch: BroadcastBatch = { generation, meta };
    this.broadcast = batch;
    void this.enqueue((): SyncInput => {
      if (this.broadcast === batch) this.broadcast = undefined;
      return { kind: 'frame', generation, meta: batch.meta };
    });
  }

  step(input: SyncInput): Promise<SyncEffect[]> {
    this.broadcast = undefined;
    return this.enqueue((): SyncInput => input);
  }

  private enqueue(read: () => SyncInput): Promise<SyncEffect[]> {
    const client = this.client;
    if (!client) return Promise.resolve([]);
    if (this.queued >= 256) { this.fail(); return Promise.resolve([]); }
    let now: number;
    try { now = Math.max(this.latest, client.now()); } catch (_) { this.fail(); return Promise.resolve([]); }
    this.latest = now;
    this.queued++;
    const result = this.pending.then(async (): Promise<SyncEffect[]> => {
      if (!this.client) return [];
      const input = read();
      if (!this.started) {
        const start = await client.sync({ kind: 'start', features: HUB_SOCKET_FEATURES });
        if (!this.client) return [];
        if (!start.state || start.actions.length) throw new Error('invalid sync start');
        this.started = true;
      }
      const reply = await client.sync({ kind: 'step', now, input, inspect: false });
      if (!this.client) return [];
      for (const effect of reply.actions) {
        if (effect.kind === 'schedule') this.schedule(effect.timer);
        else if (effect.kind === 'cancel_timer') this.cancel(effect.timer);
        else if (effect.kind === 'show_phase') {
          this.displayed = effect.phase;
          this.host.phase(effect.phase);
        }
      }
      return reply.actions;
    }).catch((): SyncEffect[] => { this.fail(); return []; });
    this.pending = result.then((): void => { this.queued--; });
    return result;
  }

  private cancel(ticket: SyncTimer): void {
    const index = this.timers.findIndex((entry: Scheduled): boolean => sameTimer(entry.ticket, ticket));
    if (index >= 0) clearTimeout(this.timers.splice(index, 1)[0].handle);
  }

  private schedule(ticket: SyncTimer): void {
    const client = this.client;
    if (!client) return;
    const entry: Scheduled = { ticket, handle: -1 };
    const fire = (): void => {
      const index = this.timers.indexOf(entry);
      if (!this.client || index < 0) return;
      this.timers.splice(index, 1);
      try {
        if (client.now() < ticket.at) { this.schedule(ticket); return; }
      } catch (_) { this.fail(); return; }
      void this.step({ kind: 'tick', timer: ticket }).then((effects: SyncEffect[]): void => {
        const open = socketOpening(effects);
        if (this.client && open) this.host.retry(open);
      });
    };
    entry.handle = setTimeout(fire, Math.max(0, ticket.at - client.now()));
    this.timers.push(entry);
  }
}
