/**
 * Pure-TS cross-device UI continuation state (`EntryAbility.onContinue` / `onWindowStageRestore`).
 * Strictly whitelists non-secret navigation state and drops any credentials, tokens, or URLs.
 * Self-contained (zero relative imports) for Node test isolation.
 */

export const CONTINUATION_STATE_VERSION: number = 2;
export const CONTINUATION_MAX_SECTION: number = 13;
export const CONTINUATION_MAX_ID_LEN: number = 128;
export const CONTINUATION_MAX_PROFILE_SCOPE_LEN: number = 80;
export const CONTINUATION_MAX_MANAGER_ID_LEN: number = 80;
export const CONTINUATION_MAX_DRAFT_PREVIEW_LEN: number = 2000;
export const CONTINUATION_MAX_WORKBENCH_TAB: number = 2;

export interface ContinuationState {
  version: number;
  section: number;
  routeKind: string;
  machineId: string;
  sessionId: string;
  draftPreview: string;
  workbenchTab: number;
  inspectorOpen: boolean;
  focusId: string;
  demoMode: boolean;
  profileScope: string;
  managerId: string;
}

export type ContinuationSnapshot = ContinuationState;

export interface ContinuationStateInput {
  version?: number;
  section?: number;
  routeKind?: string;
  machineId?: string;
  sessionId?: string;
  draftPreview?: string;
  workbenchTab?: number;
  inspectorOpen?: boolean;
  focusId?: string;
  demoMode?: boolean;
  profileScope?: string;
  managerId?: string;
}

const ALLOWED_ROUTE_KINDS: readonly string[] = [
  '',
  'conversation',
  'session',
  'todo',
  'knowledge',
  'health',
  'inbox',
  'settings',
  'projects',
  'agents',
  'devices',
  'recordings',
  'overview',
  'resources',
  'meetings',
  'swarm'
];

const CONTINUATION_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bBearer\s+\S{8,}/i,
  /\bAuthorization\s*[:=]\s*(?:Bearer|Basic|Digest|Token)\s+\S+/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:(?:ghp|gho|ghu|ghs|ghr)_|glpat-)[A-Za-z0-9_\-]{8,}/i,
  /\bgithub_pat_[A-Za-z0-9_]{12,}/i,
  /\bAIza[0-9A-Za-z_\-]{16,}/,
  /\bxox[baprs]-[A-Za-z0-9\-]{8,}/i,
  /\bAKIA[0-9A-Z]{16}\b/,
  /["']?(?:x[-_]?)?(?:api[-_]?key|access[-_]?token|refresh[-_]?token|auth[-_]?token|client[-_]?secret|session[-_]?token|private[-_]?key|token|password|passwd|pwd|passcode|secret|cookie|authorization)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|\S+)/i,
  /[?&](?:pwd|passcode|password|passwd|token|api[-_]?key|access[-_]?token|secret|auth|sig|signature|key)=[^&#\s]+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----/i
];

function stripControlCharsForScan(raw: string): string {
  return raw.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '');
}

/**
 * Check both raw text and control-char-stripped/whitespace-collapsed text BEFORE truncation
 * so credentials split by control bytes or placed past max length are rejected fail-closed.
 */
export function containsSensitiveContinuationText(raw: string): boolean {
  if (!raw) return false;
  const stripped = stripControlCharsForScan(raw);
  const collapsed = stripped.replace(/\s+/g, ' ');
  for (let i = 0; i < CONTINUATION_SENSITIVE_PATTERNS.length; i++) {
    const re = CONTINUATION_SENSITIVE_PATTERNS[i];
    if (re.test(raw) || re.test(stripped) || re.test(collapsed)) return true;
  }
  return false;
}

function sanitizeIdField(value: Object | string | undefined): string {
  if (typeof value !== 'string') return '';
  if (containsSensitiveContinuationText(value)) return '';
  let clean = '';
  for (let i = 0; i < value.length && clean.length < CONTINUATION_MAX_ID_LEN; i++) {
    const code = value.charCodeAt(i);
    if (code >= 0x20 && code !== 0x7f) {
      clean += value.charAt(i);
    }
  }
  return clean.trim();
}

function sanitizeDraftPreview(value: Object | string | undefined): string {
  if (typeof value !== 'string') return '';
  if (containsSensitiveContinuationText(value)) return '';
  let clean = '';
  for (let i = 0; i < value.length && clean.length < CONTINUATION_MAX_DRAFT_PREVIEW_LEN; i++) {
    const ch = value.charAt(i);
    const code = value.charCodeAt(i);
    if (ch === '\r') continue;
    if (ch === '\n' || ch === '\t' || (code >= 0x20 && code !== 0x7f)) {
      clean += ch;
    }
  }
  return clean;
}

function sanitizeScopeField(value: Object | string | undefined, maxLen: number): string {
  if (typeof value !== 'string') return '';
  const trimmed = value.trim();
  if (!trimmed) return '';
  if (/:\/\/|[@?=#\s]/.test(trimmed)) return '';
  if (/\b(?:bearer|token|password|passwd|pwd|passcode|secret|cookie|auth|apikey|api_key|api-key)\b/i.test(trimmed)) return '';
  if (containsSensitiveContinuationText(value)) return '';
  let clean = '';
  for (let i = 0; i < trimmed.length && clean.length < maxLen; i++) {
    const code = trimmed.charCodeAt(i);
    if (code >= 0x21 && code !== 0x7f) {
      clean += trimmed.charAt(i);
    }
  }
  return clean;
}

function sanitizeRouteKind(value: Object | string | undefined): string {
  if (typeof value !== 'string') return '';
  const trimmed = value.trim();
  return ALLOWED_ROUTE_KINDS.includes(trimmed) ? trimmed : '';
}

function clampInt(value: Object | number | undefined, min: number, max: number, fallback: number): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  const n = Math.floor(value);
  if (n < min) return min;
  if (n > max) return max;
  return n;
}

function hasRestorableContent(state: ContinuationState): boolean {
  return state.section > 0 ||
    state.routeKind.length > 0 ||
    state.machineId.length > 0 ||
    state.sessionId.length > 0 ||
    state.draftPreview.trim().length > 0 ||
    state.workbenchTab > 0 ||
    state.inspectorOpen ||
    state.focusId.length > 0 ||
    state.demoMode;
}

export function buildContinuationState(input: ContinuationStateInput | Record<string, Object>): ContinuationState | undefined {
  const rec = input as Record<string, Object>;
  const versionRaw = rec['version'];
  let version = CONTINUATION_STATE_VERSION;
  if (versionRaw !== undefined) {
    if (typeof versionRaw !== 'number' || !Number.isFinite(versionRaw)) {
      return undefined;
    }
    const parsedVersion = Math.floor(versionRaw);
    if (parsedVersion < 1 || parsedVersion > CONTINUATION_STATE_VERSION) {
      return undefined;
    }
    version = parsedVersion;
  }
  const demoMode = rec['demoMode'] === true;
  const rawScope = sanitizeScopeField(rec['profileScope'], CONTINUATION_MAX_PROFILE_SCOPE_LEN);
  const rawManager = sanitizeScopeField(rec['managerId'], CONTINUATION_MAX_MANAGER_ID_LEN);
  const state: ContinuationState = {
    version: version,
    section: clampInt(rec['section'], 0, CONTINUATION_MAX_SECTION, 0),
    routeKind: sanitizeRouteKind(rec['routeKind']),
    machineId: sanitizeIdField(rec['machineId']),
    sessionId: sanitizeIdField(rec['sessionId']),
    draftPreview: sanitizeDraftPreview(rec['draftPreview']),
    workbenchTab: clampInt(rec['workbenchTab'], 0, CONTINUATION_MAX_WORKBENCH_TAB, 0),
    inspectorOpen: rec['inspectorOpen'] === true,
    focusId: sanitizeIdField(rec['focusId']),
    demoMode: demoMode,
    profileScope: demoMode ? 'demo' : rawScope,
    managerId: demoMode ? '' : rawManager
  };
  return hasRestorableContent(state) ? state : undefined;
}

export function encodeContinuationState(input: ContinuationStateInput | Record<string, Object>): string {
  const clean = buildContinuationState(input);
  if (!clean) return '';
  return JSON.stringify(clean);
}

export function decodeContinuationState(raw: Object | string | undefined | null): ContinuationState | undefined {
  if (raw === undefined || raw === null) return undefined;
  let parsed: Object;
  if (typeof raw === 'string') {
    const trimmed = raw.trim();
    if (!trimmed) return undefined;
    try {
      parsed = JSON.parse(trimmed) as Object;
    } catch (_) {
      return undefined;
    }
  } else if (typeof raw === 'object' && !Array.isArray(raw)) {
    parsed = raw;
  } else {
    return undefined;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return undefined;
  }
  return buildContinuationState(parsed as Record<string, Object>);
}
