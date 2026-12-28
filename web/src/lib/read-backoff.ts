// Jittered retry delays and per-endpoint exponential backoff for high-frequency list reads.
// Breaks positive-feedback 499 timeout / 503 retry storms while preserving immediate post-write refreshes.
import { ApiError, HubTimeoutError, isAbort, isTransient, jitteredDelay } from "./api";

export { jitteredDelay };

const DEFAULT_BASE_MS = 2_000;
const DEFAULT_MAX_MS = 30_000;
const MAX_EXPONENT = 10;
const RESTART_GAP_BASE_MS = 1_000;
const RESTART_GAP_MAX_MS = 10_000;
const RESTART_GAP_MAX_ATTEMPTS = 5;

/** Coded refusals that mean the hub restarted and its index epoch or manager capability is not ready yet: the held
 *  list is still valid and the read should retry, rather than be treated as a business answer that clears it. */
const RESTART_GAP_CODES = new Set([
  "tasks_contracts_unavailable",
  "revision_expired",
  "cursor_expired",
  "assistant_offline",
]);

/** True for transient transport/server overload failures and read timeouts that warrant backoff. */
export function isBackoffFailure(error: unknown): boolean {
  if (isAbort(error)) return false;
  if (error instanceof HubTimeoutError) return true;
  if (isTransient(error)) return true;
  return error instanceof ApiError && error.status === 429;
}

/** Whether a failed list read is the hub-restart gap (epoch/capability gone while a new slot comes up): the held
 *  baseline stays valid and the read retries automatically. Ordinary overload/network errors keep their own error
 *  state and the existing push-loop backoff, so there is no second retry timer. */
export function isRestartGapError(error: unknown): boolean {
  return error instanceof ApiError && RESTART_GAP_CODES.has(error.code ?? "");
}

export interface ListBackoffOptions {
  baseMs?: number;
  maxMs?: number;
  now?: () => number;
  random?: () => number;
}

interface BackoffState {
  failures: number;
  until: number;
  lastError: unknown;
}

/** Tracks consecutive timeout/transient failures per endpoint key with capped exponential jittered backoff. */
export class ListBackoff {
  private readonly baseMs: number;
  private readonly maxMs: number;
  private readonly now: () => number;
  private readonly random: () => number;
  private readonly entries = new Map<string, BackoffState>();

  constructor(options: ListBackoffOptions = {}) {
    this.baseMs = options.baseMs ?? DEFAULT_BASE_MS;
    this.maxMs = options.maxMs ?? DEFAULT_MAX_MS;
    this.now = options.now ?? (() => Date.now());
    this.random = options.random ?? (() => Math.random());
  }

  /** Records a failed read. Non-transient errors and aborts return 0 without penalizing the key. */
  recordFailure(key: string, error: unknown): number {
    if (!isBackoffFailure(error)) return 0;
    const failures = (this.entries.get(key)?.failures ?? 0) + 1;
    const raw = Math.min(this.maxMs, this.baseMs * (2 ** Math.min(failures - 1, MAX_EXPONENT)));
    let delay = jitteredDelay(raw, this.random);
    if (error instanceof ApiError && typeof error.retryAfter === "number" && error.retryAfter > 0) {
      delay = Math.max(delay, Math.min(this.maxMs, error.retryAfter * 1_000));
    }
    this.entries.set(key, { failures, until: this.now() + delay, lastError: error });
    return delay;
  }

  /** Clears backoff state for key after a successful read. */
  recordSuccess(key: string): void {
    this.entries.delete(key);
  }

  /** Remaining backoff cooldown in milliseconds for key (0 when ready). */
  remainingMs(key: string): number {
    const entry = this.entries.get(key);
    if (!entry) return 0;
    return Math.max(0, entry.until - this.now());
  }

  /** Most recent backoff-triggering error recorded for key, if still in backoff. */
  lastError(key: string): unknown {
    return this.entries.get(key)?.lastError;
  }

  /** Current consecutive failure count for key. */
  failureCount(key: string): number {
    return this.entries.get(key)?.failures ?? 0;
  }

  /** Clears one key or all keys (used on explicit user refresh, writes, manager switches, and sign-out). */
  reset(key?: string): void {
    if (key === undefined) this.entries.clear();
    else this.entries.delete(key);
  }
}

/** One pending list read, not a poll. A later success or a scope change cancels the retry. */
export class ListReadRetry {
  private readonly backoff = new ListBackoff();
  private timer?: ReturnType<typeof setTimeout>;
  private restartAttempts = 0;

  get waiting() { return this.timer !== undefined; }

  /** Schedules one bounded retry. Returns false when the failure is not backoff-worthy or the cap is reached, so the
   *  caller can stop showing a recovering state and present the error with a manual retry. */
  failed(error: unknown, retry: () => void): boolean {
    // A hub-restart gap keeps the last list and retries a few times even though the coded 409 is not a transient
    // transport failure; cap it separately so a long outage still falls back to manual retry.
    if (isRestartGapError(error)) {
      if (this.restartAttempts >= RESTART_GAP_MAX_ATTEMPTS) {
        this.reset();
        return false;
      }
      this.restartAttempts += 1;
      const delay = jitteredDelay(Math.min(RESTART_GAP_MAX_MS, RESTART_GAP_BASE_MS * 2 ** (this.restartAttempts - 1)));
      clearTimeout(this.timer);
      this.timer = setTimeout(() => {
        this.timer = undefined;
        retry();
      }, delay);
      return true;
    }
    const delay = this.backoff.recordFailure("list", error);
    if (!delay || this.backoff.failureCount("list") > 3) {
      this.reset();
      return false;
    }
    clearTimeout(this.timer);
    this.timer = setTimeout(() => {
      this.timer = undefined;
      retry();
    }, delay);
    return true;
  }

  reset(): void {
    clearTimeout(this.timer);
    this.timer = undefined;
    this.restartAttempts = 0;
    this.backoff.reset();
  }
}
