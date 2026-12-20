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

export function sanitizePushRouteField(raw: string | undefined | null, maxLen: number = 128): string {
  if (typeof raw !== 'string') return '';
  if (!raw || raw.length > maxLen) return '';
  if (raw !== raw.trim()) return '';
  if (ROUTE_FORBIDDEN_RE.test(raw)) return '';
  if (raw.includes('..') || raw.includes('\\')) return '';
  if (containsSensitivePushSecret(raw)) return '';
  return raw;
}

/**
 * Validates push deep links strictly: allows ONLY single-leading-slash relative app paths
 * (e.g. `/meetings`, `/inbox`) or `persona://open?...`, rejecting `javascript:`, `data:`,
 * `file:`, `http:`, `https:`, protocol-relative `//`, traversal `..`, backslashes, and secrets.
 */
export function sanitizePushLink(raw: string | undefined | null): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 512) return '';
  if (ROUTE_FORBIDDEN_RE.test(trimmed)) return '';
  if (trimmed.includes('\\') || trimmed.includes('..')) return '';
  const decodedOnce = decodePercentBounded(trimmed, 4);
  if (ROUTE_FORBIDDEN_RE.test(decodedOnce) || decodedOnce.includes('..') || decodedOnce.includes('\\')) {
    return '';
  }
  if (containsSensitivePushSecret(trimmed) || containsSensitivePushSecret(decodedOnce)) {
    return '';
  }
  if (trimmed.startsWith('/')) {
    if (trimmed.startsWith('//')) return '';
    if (SENSITIVE_QUERY_RE.test(trimmed) || SENSITIVE_QUERY_RE.test(decodedOnce)) return '';
    return trimmed;
  }
  if (/^persona:\/\/open(?:[/?#]|$)/i.test(trimmed)) {
    if (SENSITIVE_QUERY_RE.test(trimmed) || SENSITIVE_QUERY_RE.test(decodedOnce)) return '';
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
