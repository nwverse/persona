/**
 * Pure TypeScript state helpers for Decision Visual Evidence stability & transient retry
 * (#34543, #34591). Zero ArkUI dependencies so Node host tests can import directly.
 */

export const MAX_DECISION_EVIDENCE_AUTO_RETRIES: number = 4;
export const DECISION_EVIDENCE_BASE_BACKOFF_MS: number = 2000;

export type DecisionEvidenceLoadStatus =
  | 'idle'
  | 'loading'
  | 'loaded'
  | 'transient_failed'
  | 'permanent_failed';

export interface DecisionEvidenceShotIdentity {
  readonly imageUrl?: string;
  readonly unavailable?: boolean;
}

export interface DecisionEvidenceEntryState {
  status: DecisionEvidenceLoadStatus;
  attempts: number;
  nextRetryAtMs: number;
  lastStatus: number;
}

/**
 * Computes a stable identity key over up to 4 decision visual-evidence screenshots so
 * polling/WebSocket refreshes that allocate new array/object references with unchanged URLs
 * never revoke loaded images or re-fetch (#34543).
 */
export function decisionEvidenceShotsKey(shots: readonly DecisionEvidenceShotIdentity[]): string {
  const parts: string[][] = [];
  const count = Math.min(4, shots.length);
  for (let i = 0; i < count; i++) {
    const shot = shots[i];
    parts.push([shot && shot.unavailable === true ? '1' : '0', (shot && shot.imageUrl) ? shot.imageUrl.trim() : '']);
  }
  return JSON.stringify(parts);
}

/** True only for HTTP statuses that indicate a permanent refusal/absence (never transient). */
export function isPermanentDecisionEvidenceStatus(status: number): boolean {
  return status === 400 || status === 401 || status === 403 || status === 404 || status === 410;
}

/** Exponential backoff in ms for transient retry attempt `attempts` (1-indexed). */
export function decisionEvidenceBackoffMs(attempts: number): number {
  const exp = Math.max(0, Math.min(6, Math.floor(attempts) - 1));
  return DECISION_EVIDENCE_BASE_BACKOFF_MS * Math.pow(2, exp);
}

/**
 * Tracks per-`(scope, baseKey)` fetch lifecycle so transient failures retry on later polls
 * after exponential backoff (up to {@link MAX_DECISION_EVIDENCE_AUTO_RETRIES}) while
 * permanent errors stop auto-retrying until an explicit manual retry (#34591).
 */
export class DecisionEvidenceRetryTracker {
  private entries: Map<string, DecisionEvidenceEntryState> = new Map<string, DecisionEvidenceEntryState>();

  private key(scope: string, baseKey: string): string {
    return JSON.stringify([scope, baseKey]);
  }

  state(scope: string, baseKey: string): DecisionEvidenceEntryState | undefined {
    const found = this.entries.get(this.key(scope, baseKey));
    if (!found) return undefined;
    return {
      status: found.status,
      attempts: found.attempts,
      nextRetryAtMs: found.nextRetryAtMs,
      lastStatus: found.lastStatus
    };
  }

  shouldFetch(scope: string, baseKey: string, nowMs: number = Date.now()): boolean {
    const found = this.entries.get(this.key(scope, baseKey));
    if (!found || found.status === 'idle') return true;
    if (found.status === 'loading' || found.status === 'loaded' || found.status === 'permanent_failed') {
      return false;
    }
    return found.attempts < MAX_DECISION_EVIDENCE_AUTO_RETRIES && nowMs >= found.nextRetryAtMs;
  }

  markLoading(scope: string, baseKey: string): void {
    const k = this.key(scope, baseKey);
    const prev = this.entries.get(k);
    const attempts = prev ? prev.attempts : 0;
    this.entries.set(k, {
      status: 'loading',
      attempts,
      nextRetryAtMs: 0,
      lastStatus: prev ? prev.lastStatus : 0
    });
  }

  markLoaded(scope: string, baseKey: string): void {
    const k = this.key(scope, baseKey);
    const prev = this.entries.get(k);
    this.entries.set(k, {
      status: 'loaded',
      attempts: prev ? prev.attempts : 0,
      nextRetryAtMs: 0,
      lastStatus: 200
    });
  }

  markFailed(
    scope: string,
    baseKey: string,
    httpStatus: number,
    permanent: boolean = isPermanentDecisionEvidenceStatus(httpStatus),
    nowMs: number = Date.now()
  ): DecisionEvidenceEntryState {
    const k = this.key(scope, baseKey);
    const prev = this.entries.get(k);
    const attempts = (prev ? prev.attempts : 0) + 1;
    const isPerm = permanent || isPermanentDecisionEvidenceStatus(httpStatus);
    const exhausted = attempts >= MAX_DECISION_EVIDENCE_AUTO_RETRIES;
    const next: DecisionEvidenceEntryState = {
      status: isPerm ? 'permanent_failed' : 'transient_failed',
      attempts,
      nextRetryAtMs: isPerm || exhausted ? Number.MAX_SAFE_INTEGER : nowMs + decisionEvidenceBackoffMs(attempts),
      lastStatus: httpStatus
    };
    this.entries.set(k, next);
    return {
      status: next.status,
      attempts: next.attempts,
      nextRetryAtMs: next.nextRetryAtMs,
      lastStatus: next.lastStatus
    };
  }

  resetForManualRetry(scope: string, baseKey: string): void {
    this.entries.delete(this.key(scope, baseKey));
  }

  cancelLoading(scope: string, baseKey: string): void {
    const k = this.key(scope, baseKey);
    const prev = this.entries.get(k);
    if (!prev || prev.status !== 'loading') return;
    if (prev.attempts === 0) {
      this.entries.delete(k);
      return;
    }
    this.entries.set(k, {
      status: 'transient_failed',
      attempts: prev.attempts,
      nextRetryAtMs: 0,
      lastStatus: prev.lastStatus
    });
  }

  clearScope(scope?: string): void {
    if (scope === undefined) {
      this.entries.clear();
      return;
    }
    const prefix = JSON.stringify([scope]).slice(0, -1) + ',';
    const drop: string[] = [];
    this.entries.forEach((_val: DecisionEvidenceEntryState, k: string) => {
      if (k.startsWith(prefix)) drop.push(k);
    });
    for (let i = 0; i < drop.length; i++) {
      this.entries.delete(drop[i]);
    }
  }
}
