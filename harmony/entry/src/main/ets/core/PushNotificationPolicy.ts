/**
 * Pure-TS security, classification, link validation, and deduplication policy for PushKit
 * remote notifications and silent invalidations (Wave 76).
 * Self-contained (zero relative or `@kit.` imports) so child-process extensions and host Node
 * tests can load it without bundler or mock-hook coupling.
 */

export type PushActionKind = 'fleet' | 'silent_invalidate' | 'meeting_guard' | 'session_open' | 'alert';
export type PushInvalidationScope = '' | 'all' | 'meetings' | 'swarm' | 'inbox' | 'todos' | 'sessions';

export interface PushClassificationInput {
  channel: string;
  kind: string;
  hasFleet: boolean;
  category?: string;
  hasSessionRoute: boolean;
  silentFlag?: boolean;
}

export interface PushIntentClassification {
  action: PushActionKind;
  silent: boolean;
  invalidationScope: PushInvalidationScope;
}

export interface PushDedupeKeyInput {
  channel: string;
  action: PushActionKind;
  messageId?: string;
  relatedKey?: string;
  profile?: string;
  invalidationScope?: PushInvalidationScope;
}

const INVISIBLE_BIDI_RE: RegExp = /[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g;
const CONTROL_CHARS_RE: RegExp = /[\u0000-\u001f\u007f-\u009f]/g;
const ROUTE_FORBIDDEN_RE: RegExp = /[\u0000-\u001f\u007f-\u009f\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;
const SENSITIVE_QUERY_RE: RegExp = /[?&][A-Za-z0-9_-]*(?:token|key|secret|sig|signature|auth|passwd|password|passcode|pwd|cookie|session_token|bearer)=[^&\s]+/i;

const PUSH_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\b(?:(?:sk|pk)[-_]|(?:ghp|gho|ghu|ghs|ghr)_|glpat-|xox[baprs]-|AKIA|AIza)[A-Za-z0-9_-]{8,}/,
  /\bbearer\s+[A-Za-z0-9._\-+/=]{8,}/i,
  /-----BEGIN(?:\s+[A-Z0-9]+){0,4}\s+PRIVATE\s+KEY-----/i,
  /(?:^|[^A-Za-z0-9])(?:[A-Za-z0-9_-]*?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password|passwd|passcode|pwd|cookie))["']?\s*[:=]\s*\S+/i,
  /[a-z][a-z0-9+.-]*:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /\b(?:ssh-rsa|ssh-ed25519|ecdsa-sha2-nistp\d+)\s+[A-Za-z0-9+/=]{16,}/i,
  /\bid_(?:rsa|ed25519|ecdsa|dsa)\b/i,
  /\bsecret_handoff\b|\bsecret_run\b/i,
  SENSITIVE_QUERY_RE
];

const EMBEDDED_WS_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bB[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*a[\t\r\n\v\f\ufeff]*r[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*r[\s\ufeff]+[A-Za-z0-9._\-+/=]{8,}/i,
  /-----[\t\r\n\v\f\ufeff]*B[\t\r\n\v\f\ufeff]*E[\t\r\n\v\f\ufeff]*G[\t\r\n\v\f\ufeff]*I[\t\r\n\v\f\ufeff]*N[\s\ufeff]+(?:[A-Z0-9]+[\s\ufeff]+){0,4}P[\t\r\n\v\f\ufeff]*R[\t\r\n\v\f\ufeff]*I[\t\r\n\v\f\ufeff]*V[\t\r\n\v\f\ufeff]*A[\t\r\n\v\f\ufeff]*T[\t\r\n\v\f\ufeff]*E[\s\ufeff]+K[\t\r\n\v\f\ufeff]*E[\t\r\n\v\f\ufeff]*Y-----/i
];

function decodePercentBounded(input: string, maxPasses: number = 4): string {
  let current = input;
  for (let i = 0; i < maxPasses; i++) {
    if (!current.includes('%')) break;
    try {
      const next = decodeURIComponent(current);
      if (next === current) break;
      current = next;
    } catch (_) {
      break;
    }
  }
  return current;
}

function testPatterns(candidate: string): boolean {
  if (!candidate) return false;
  for (let i = 0; i < PUSH_SENSITIVE_PATTERNS.length; i++) {
    if (PUSH_SENSITIVE_PATTERNS[i].test(candidate)) return true;
  }
  for (let i = 0; i < EMBEDDED_WS_SENSITIVE_PATTERNS.length; i++) {
    if (EMBEDDED_WS_SENSITIVE_PATTERNS[i].test(candidate)) return true;
  }
  return false;
}

/**
 * Multi-form credential scanner covering raw, NFKC, control/bidi-stripped, whitespace-collapsed,
 * and bounded 4-pass percent-decoded variants.
 */
export function containsSensitivePushSecret(raw: string | undefined | null): boolean {
  if (typeof raw !== 'string' || !raw) return false;
  const nfkc = typeof raw.normalize === 'function' ? raw.normalize('NFKC') : raw;
  const decoded = decodePercentBounded(nfkc, 4);
  const strippedRaw = nfkc.replace(CONTROL_CHARS_RE, '').replace(INVISIBLE_BIDI_RE, '');
  const strippedDecoded = decoded.replace(CONTROL_CHARS_RE, '').replace(INVISIBLE_BIDI_RE, '');
  const collapsedRaw = nfkc.replace(CONTROL_CHARS_RE, ' ').replace(INVISIBLE_BIDI_RE, '').replace(/\s+/g, ' ').trim();
  const collapsedDecoded = decoded.replace(CONTROL_CHARS_RE, ' ').replace(INVISIBLE_BIDI_RE, '').replace(/\s+/g, ' ').trim();
  return testPatterns(nfkc) ||
    testPatterns(decoded) ||
    testPatterns(strippedRaw) ||
    testPatterns(strippedDecoded) ||
    testPatterns(collapsedRaw) ||
    testPatterns(collapsedDecoded);
}

export function clipPushText(text: string, maxChars: number): string {
  const chars = Array.from(text || '');
  if (chars.length <= maxChars) return text || '';
  return chars.slice(0, Math.max(1, maxChars - 1)).join('') + '…';
}

export function sanitizePushDisplayText(
  raw: string | undefined | null,
  fallback: string,
  maxChars: number
): string {
  if (typeof raw !== 'string') return fallback;
  const nfkc = typeof raw.normalize === 'function' ? raw.normalize('NFKC') : raw;
  const cleaned = nfkc
    .replace(CONTROL_CHARS_RE, ' ')
    .replace(INVISIBLE_BIDI_RE, '')
    .replace(/\s+/g, ' ')
    .trim();
  if (!cleaned) return fallback;
  if (containsSensitivePushSecret(raw) || containsSensitivePushSecret(cleaned)) {
    return fallback;
  }
  return clipPushText(cleaned, maxChars);
}

export const ALLOWED_PUSH_PATHS: readonly string[] = [
  '/meetings',
  '/inbox',
  '/todos',
  '/sessions',
  '/swarms',
  '/agents',
  '/overview',
  '/health'
];

const ALLOWED_PUSH_PATH_SET: Set<string> = new Set<string>(ALLOWED_PUSH_PATHS);
const ALLOWED_OPEN_TABS: Set<string> = new Set<string>([
  'meetings',
  'inbox',
  'todos',
  'sessions',
  'swarms',
  'agents',
  'overview',
  'health'
]);
const PUSH_ROUTE_ID_RE: RegExp = /^[A-Za-z0-9._:-]+$/;

export function utf8ByteLength(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff) {
      bytes += 4;
      i++;
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

export function sanitizePushRouteField(raw: string | undefined | null, maxLen: number = 128): string {
  if (typeof raw !== 'string') return '';
  if (!raw || raw.length > maxLen) return '';
  if (raw !== raw.trim()) return '';
  if (ROUTE_FORBIDDEN_RE.test(raw)) return '';
  if (raw.includes('..') || raw.includes('\\')) return '';
  if (!PUSH_ROUTE_ID_RE.test(raw)) return '';
  if (containsSensitivePushSecret(raw)) return '';
  return raw;
}

/**
 * Validates push deep links strictly against an explicit allowlist of app routes
 * (`/meetings`, `/inbox`, `/todos`, `/sessions`, `/swarms`, `/agents`, `/overview`, `/health`)
 * or `persona://open` with an allowlisted `tab`/`dest`, rejecting `javascript:`, `data:`, `file:`,
 * `http:`, `https:`, protocol-relative `//`, traversal `..`, backslashes, and secrets.
 */
export function sanitizePushLink(raw: string | undefined | null): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 512) return '';
  if (ROUTE_FORBIDDEN_RE.test(trimmed)) return '';
  if (trimmed.includes('\\') || trimmed.includes('..')) return '';
  const decoded = decodePercentBounded(trimmed, 4);
  if (ROUTE_FORBIDDEN_RE.test(decoded) || decoded.includes('..') || decoded.includes('\\')) {
    return '';
  }
  if (containsSensitivePushSecret(trimmed) || containsSensitivePushSecret(decoded)) {
    return '';
  }
  if (trimmed.startsWith('/')) {
    if (trimmed.startsWith('//')) return '';
    if (SENSITIVE_QUERY_RE.test(trimmed) || SENSITIVE_QUERY_RE.test(decoded)) return '';
    const qIdx = trimmed.indexOf('?');
    const hIdx = trimmed.indexOf('#');
    let pathEnd = trimmed.length;
    if (qIdx >= 0 && qIdx < pathEnd) pathEnd = qIdx;
    if (hIdx >= 0 && hIdx < pathEnd) pathEnd = hIdx;
    const rawPath = trimmed.slice(0, pathEnd);
    const decodedPath = decodePercentBounded(rawPath, 4);
    if (!ALLOWED_PUSH_PATH_SET.has(rawPath) || !ALLOWED_PUSH_PATH_SET.has(decodedPath)) {
      return '';
    }
    return trimmed;
  }
  const openMatch = /^persona:\/\/open(?:(\/[^?#]*)?(\?[^#]*)?)?$/i.exec(trimmed);
  if (openMatch) {
    if (SENSITIVE_QUERY_RE.test(trimmed) || SENSITIVE_QUERY_RE.test(decoded)) return '';
    const pathPart = openMatch[1] || '';
    if (pathPart && pathPart !== '/') {
      const decPath = decodePercentBounded(pathPart, 4);
      if (!ALLOWED_PUSH_PATH_SET.has(pathPart) || !ALLOWED_PUSH_PATH_SET.has(decPath)) {
        return '';
      }
    }
    const queryPart = openMatch[2] || '';
    if (queryPart.length > 1) {
      const pairs = queryPart.slice(1).split('&');
      for (let i = 0; i < pairs.length; i++) {
        const pair = pairs[i];
        if (!pair) continue;
        const eq = pair.indexOf('=');
        if (eq < 0) return '';
        const k = decodePercentBounded(pair.slice(0, eq), 2).toLowerCase();
        const v = decodePercentBounded(pair.slice(eq + 1), 2);
        if (k === 'tab' || k === 'dest') {
          if (!ALLOWED_OPEN_TABS.has(v.toLowerCase())) return '';
        } else if (k === 'id' || k === 'session' || k === 'machine' || k === 'profile' || k === 'manager' || k === 'recording_id') {
          if (!sanitizePushRouteField(v, 128)) return '';
        } else {
          return '';
        }
      }
    }
    return trimmed;
  }
  return '';
}

export function normalizePushBadgeNumber(raw: Object | number | string | undefined | null): number | undefined {
  let num: number = NaN;
  if (typeof raw === 'number') {
    num = raw;
  } else if (typeof raw === 'string' && /^\s*\d{1,4}\s*$/.test(raw)) {
    num = Number(raw.trim());
  }
  if (!Number.isFinite(num)) return undefined;
  const intVal = Math.floor(num);
  if (intVal < 0 || intVal > 999 || intVal !== num) return undefined;
  return intVal;
}

export function resolveInvalidationScope(kindRaw: string): PushInvalidationScope {
  const k = (kindRaw || '').trim().toLowerCase();
  if (!k) return '';
  if (k === 'invalidate' || k === 'sync' || k === 'refresh' || k === 'background_sync' || k === 'data_sync') {
    return 'all';
  }
  if (k === 'meetings_updated' || k === 'meeting_updated' || k === 'meetings_invalidate' || k === 'calendar_updated') {
    return 'meetings';
  }
  if (k === 'swarm_updated' || k === 'swarms_updated' || k === 'swarm_invalidate') {
    return 'swarm';
  }
  if (k === 'inbox_updated' || k === 'inbox_invalidate') {
    return 'inbox';
  }
  if (k === 'todos_updated' || k === 'todo_updated' || k === 'todos_invalidate') {
    return 'todos';
  }
  if (k === 'sessions_updated' || k === 'session_updated' || k === 'agents_updated') {
    return 'sessions';
  }
  return '';
}

export function classifyPushIntent(input: PushClassificationInput): PushIntentClassification {
  if (input.hasFleet) {
    return { action: 'fleet', silent: input.channel === 'BACKGROUND', invalidationScope: '' };
  }
  const scope = resolveInvalidationScope(input.kind);
  const isSilent = input.channel === 'BACKGROUND' || input.silentFlag === true || scope !== '';
  if (scope !== '' || input.channel === 'BACKGROUND' || input.silentFlag === true) {
    return {
      action: 'silent_invalidate',
      silent: true,
      invalidationScope: scope || 'all'
    };
  }
  if (input.category === 'MEETING_GUARD') {
    return { action: 'meeting_guard', silent: false, invalidationScope: '' };
  }
  if (input.hasSessionRoute) {
    return { action: 'session_open', silent: false, invalidationScope: '' };
  }
  return { action: 'alert', silent: isSilent, invalidationScope: '' };
}

/**
 * Returns a deterministic deduplication key ONLY when the push carries an explicit `messageId`,
 * or when a `silent_invalidate` push carries an explicit `relatedKey`.
 */
export function computePushDedupeKey(input: PushDedupeKeyInput): string {
  const msgId = sanitizePushRouteField(input.messageId || '', 128);
  if (msgId) {
    return `msg:${input.channel}:${input.profile || ''}:${msgId}`;
  }
  if (input.action === 'silent_invalidate') {
    const rel = sanitizePushRouteField(input.relatedKey || '', 160);
    if (rel) {
      return `inv:${input.profile || ''}:${input.invalidationScope || 'all'}:${rel}`;
    }
  }
  return '';
}

export const PUSH_DEDUPE_MAX_ENTRIES: number = 128;
export const PUSH_DEDUPE_DEFAULT_TTL_MS: number = 30_000;
export const PUSH_SILENT_INV_TTL_MS: number = 5_000;

export class PushDedupeCache {
  private readonly entries: Map<string, number> = new Map<string, number>();
  private readonly maxEntries: number;

  constructor(maxEntries: number = PUSH_DEDUPE_MAX_ENTRIES) {
    this.maxEntries = Math.max(8, Math.floor(maxEntries));
  }

  /**
   * Returns `true` when `key` was already recorded within `ttlMs`.
   * Clock-skew safe: if `nowMs < seenAt`, treats the old record as stale and refreshes it.
   */
  isDuplicateAndRecord(key: string, nowMs: number = Date.now(), ttlMs: number = PUSH_DEDUPE_DEFAULT_TTL_MS): boolean {
    if (!key) return false;
    const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now();
    const safeTtl = Math.max(0, Math.floor(ttlMs));
    const prev = this.entries.get(key);
    if (prev !== undefined && safeNow >= prev && (safeNow - prev) < safeTtl) {
      return true;
    }
    this.entries.delete(key);
    this.entries.set(key, safeNow);
    while (this.entries.size > this.maxEntries) {
      const oldest = this.entries.keys().next();
      if (oldest.done) break;
      this.entries.delete(oldest.value);
    }
    return false;
  }

  clear(): void {
    this.entries.clear();
  }
}

export const PUSH_INVALIDATION_THROTTLE_MS: number = 3_000;

export interface PushInvalidationHost {
  isActive(): boolean;
  isReady(): boolean;
  runRefresh(scope: PushInvalidationScope): Promise<boolean>;
  nowMs?: () => number;
  scheduleTimer?: (cb: () => void, delayMs: number) => number;
  cancelTimer?: (handle: number) => void;
}

/**
 * Coalescing silent-invalidation coordinator (Astra P1-06):
 * - Records pending invalidation BEFORE attempting execution.
 * - Survives disconnected/initializing state, foreground throttling, and failed refreshes.
 * - Schedules a trailing timer inside the throttle window.
 * - Clears `pending` ONLY after `runRefresh()` resolves `true`.
 */
export class PushInvalidationCoordinator {
  private pending: boolean = false;
  private pendingScope: PushInvalidationScope = '';
  private inFlight: boolean = false;
  private dirtyDuringFlight: boolean = false;
  private lastStartedAtMs: number = 0;
  private timerHandle: number = -1;
  private readonly throttleMs: number;

  constructor(throttleMs: number = PUSH_INVALIDATION_THROTTLE_MS) {
    this.throttleMs = Math.max(0, Math.floor(throttleMs));
  }

  get hasPending(): boolean {
    return this.pending;
  }

  get currentScope(): PushInvalidationScope {
    return this.pendingScope;
  }

  private mergeScope(next: PushInvalidationScope): void {
    if (!this.pendingScope || next === 'all' || !next) {
      this.pendingScope = next || 'all';
    } else if (this.pendingScope !== next) {
      this.pendingScope = 'all';
    }
  }

  private now(host: PushInvalidationHost): number {
    return host.nowMs ? host.nowMs() : Date.now();
  }

  private clearTrailing(host: PushInvalidationHost): void {
    if (this.timerHandle !== -1) {
      if (host.cancelTimer) {
        host.cancelTimer(this.timerHandle);
      } else {
        clearTimeout(this.timerHandle);
      }
      this.timerHandle = -1;
    }
  }

  enqueue(scope: PushInvalidationScope, host: PushInvalidationHost): void {
    this.pending = true;
    this.mergeScope(scope);
    if (this.inFlight) {
      this.dirtyDuringFlight = true;
      return;
    }
    this.flush(host);
  }

  flush(host: PushInvalidationHost): void {
    if (!this.pending || this.inFlight) return;
    if (!host.isActive() || !host.isReady()) return;
    const nowMs = this.now(host);
    if (this.lastStartedAtMs > 0 && nowMs >= this.lastStartedAtMs) {
      const elapsed = nowMs - this.lastStartedAtMs;
      if (elapsed < this.throttleMs) {
        if (this.timerHandle === -1) {
          const delay = Math.max(1, this.throttleMs - elapsed);
          const cb = (): void => {
            this.timerHandle = -1;
            this.flush(host);
          };
          this.timerHandle = host.scheduleTimer
            ? host.scheduleTimer(cb, delay)
            : (setTimeout(cb, delay) as Object as number);
        }
        return;
      }
    }
    this.clearTrailing(host);
    this.inFlight = true;
    this.dirtyDuringFlight = false;
    this.lastStartedAtMs = nowMs;
    const runScope = this.pendingScope || 'all';
    Promise.resolve()
      .then((): Promise<boolean> => host.runRefresh(runScope))
      .then(
        (ok: boolean): void => {
          this.inFlight = false;
          if (ok && !this.dirtyDuringFlight) {
            this.pending = false;
            this.pendingScope = '';
          } else if (this.dirtyDuringFlight) {
            this.flush(host);
          }
        },
        (): void => {
          this.inFlight = false;
        }
      );
  }

  dispose(host: PushInvalidationHost): void {
    this.clearTrailing(host);
    this.pending = false;
    this.pendingScope = '';
    this.dirtyDuringFlight = false;
  }
}
