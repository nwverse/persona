import { BASE } from "./base";

// Persistent, bounded delivery for unauthenticated web diagnostics. Entries stay in browser storage until the hub
// returns a successful response; a failed request, a closed tab or a refresh therefore cannot silently drop them.

export const WEB_BOOT_ERROR_ENDPOINT = `${BASE}/api/v1/web-boot-errors`;
export const WEB_REPORT_QUEUE_STORAGE_KEY = "persona.web.boot-report-queue.v1";
export const WEB_REPORT_QUEUE_MAX_ENTRIES = 20;
export const WEB_REPORT_MAX_PAYLOAD_BYTES = 7 * 1024;

const RETRY_DELAY_MS = 15_000;

export type DiagnosticPayload = Record<string, unknown>;

export interface PendingDiagnostic {
  id: string;
  dedupeKey: string;
  queuedAt: number;
  payload: DiagnosticPayload;
}

interface storedQueue {
  version: 1;
  entries: PendingDiagnostic[];
}

export interface DiagnosticReportQueueOptions {
  storage?: Storage | null;
  fetchImpl?: typeof fetch;
  now?: () => number;
  retryDelayMs?: number;
  maxEntries?: number;
}

function browserStorage(): Storage | null {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

function browserFetch(): typeof fetch | undefined {
  try {
    return globalThis.fetch?.bind(globalThis);
  } catch {
    return undefined;
  }
}

function payloadBytes(json: string): number {
  try {
    return new TextEncoder().encode(json).byteLength;
  } catch {
    return json.length;
  }
}

export class DiagnosticReportQueue {
  private readonly storage: Storage | null;
  private readonly fetchImpl: typeof fetch | undefined;
  private readonly now: () => number;
  private readonly retryDelayMs: number;
  private readonly maxEntries: number;
  private pending: PendingDiagnostic[] = [];
  private inFlight: Promise<void> | null = null;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private nextID = 1;

  constructor(options: DiagnosticReportQueueOptions = {}) {
    this.storage = options.storage === undefined ? browserStorage() : options.storage;
    this.fetchImpl = options.fetchImpl === undefined ? browserFetch() : options.fetchImpl;
    this.now = options.now ?? (() => Date.now());
    this.retryDelayMs = options.retryDelayMs ?? RETRY_DELAY_MS;
    this.maxEntries = Math.max(1, options.maxEntries ?? WEB_REPORT_QUEUE_MAX_ENTRIES);
    this.pending = this.read();
  }

  get size(): number {
    return this.pending.length;
  }

  /** Adds one report unless the same dedupe key is already pending, then attempts delivery. */
  enqueue(payload: DiagnosticPayload, dedupeKey?: string): boolean {
    const json = JSON.stringify(payload);
    if (payloadBytes(json) > WEB_REPORT_MAX_PAYLOAD_BYTES) return false;
    const key = dedupeKey ?? json;
    if (this.pending.some((entry) => entry.dedupeKey === key)) return false;

    this.pending.push({
      id: `${this.now().toString(36)}-${this.nextID++}`,
      dedupeKey: key,
      queuedAt: this.now(),
      payload,
    });
    while (this.pending.length > this.maxEntries) this.pending.shift();
    this.persist();
    void this.flush();
    return true;
  }

  /** Sends entries in order. A non-2xx response or network failure leaves the current entry pending. */
  flush(): Promise<void> {
    if (this.inFlight) return this.inFlight;
    this.inFlight = this.sendAll().finally(() => {
      this.inFlight = null;
    });
    return this.inFlight;
  }

  dispose(): void {
    if (this.retryTimer !== null) {
      clearTimeout(this.retryTimer);
      this.retryTimer = null;
    }
  }

  private async sendAll(): Promise<void> {
    this.clearRetry();
    while (this.pending.length > 0) {
      const entry = this.pending[0];
      if (!entry) return;
      if (!this.fetchImpl) {
        this.scheduleRetry();
        return;
      }
      let acknowledged = false;
      try {
        const response = await this.fetchImpl(WEB_BOOT_ERROR_ENDPOINT, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(entry.payload),
          credentials: "same-origin",
          cache: "no-store",
          redirect: "error",
          keepalive: true,
        });
        acknowledged = response.ok;
      } catch {
        acknowledged = false;
      }
      if (!acknowledged) {
        this.scheduleRetry();
        return;
      }
      this.pending = this.pending.filter((candidate) => candidate.id !== entry.id);
      this.persist();
    }
  }

  private scheduleRetry(): void {
    if (this.retryTimer !== null || this.pending.length === 0) return;
    this.retryTimer = setTimeout(() => {
      this.retryTimer = null;
      void this.flush();
    }, this.retryDelayMs);
  }

  private clearRetry(): void {
    if (this.retryTimer !== null) {
      clearTimeout(this.retryTimer);
      this.retryTimer = null;
    }
  }

  private read(): PendingDiagnostic[] {
    if (!this.storage) return [];
    try {
      const raw = this.storage.getItem(WEB_REPORT_QUEUE_STORAGE_KEY);
      if (!raw) return [];
      const parsed = JSON.parse(raw) as Partial<storedQueue>;
      if (parsed?.version !== 1 || !Array.isArray(parsed.entries)) return [];
      return parsed.entries
        .filter((entry): entry is PendingDiagnostic => !!entry && typeof entry.id === "string" &&
          typeof entry.dedupeKey === "string" && !!entry.payload && typeof entry.payload === "object")
        .slice(-this.maxEntries);
    } catch {
      return [];
    }
  }

  private persist(): void {
    if (!this.storage) return;
    try {
      const value: storedQueue = { version: 1, entries: this.pending };
      this.storage.setItem(WEB_REPORT_QUEUE_STORAGE_KEY, JSON.stringify(value));
    } catch {
      // Storage can be unavailable or full. In-memory delivery still works for this page.
    }
  }
}

/** Flushes on startup, when the network returns and when the tab becomes visible again. */
export function startDiagnosticReportQueue(queue: DiagnosticReportQueue): () => void {  if (typeof window === "undefined") return () => {};
  const online = () => void queue.flush();
  const visible = () => {
    if (document.visibilityState === "visible") void queue.flush();
  };
  const pageHide = () => void queue.flush();
  window.addEventListener("online", online);
  document.addEventListener("visibilitychange", visible);
  window.addEventListener("pagehide", pageHide);
  void queue.flush();
  return () => {
    window.removeEventListener("online", online);
    document.removeEventListener("visibilitychange", visible);
    window.removeEventListener("pagehide", pageHide);
    queue.dispose();
  };
}

let sharedQueue: DiagnosticReportQueue | undefined;

/** The page-long queue shared by startup delivery and post-mount stall reports. */
export function sharedDiagnosticReportQueue(): DiagnosticReportQueue {
  return sharedQueue ??= new DiagnosticReportQueue();
}
