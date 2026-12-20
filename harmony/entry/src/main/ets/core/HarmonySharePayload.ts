/**
 * Pure-TS privacy-safe payload sanitizer for Harmony Share (`knockShare` / `gesturesShare`).
 * Never leaks tokens, passwords, private keys, credentialed URLs, private meetings, or demo-only data.
 * Self-contained (zero relative imports) for Node test isolation.
 */

export const MAX_HARMONY_SHARE_RECORDS: number = 8;
export const MAX_HARMONY_SHARE_URI_LEN: number = 2048;

export interface ShareTextPayload {
  title: string;
  text: string;
  url: string;
}

export interface ShareMessageLike {
  role: string;
  text: string;
}

export interface ShareFileCandidate {
  uri: string;
  utd: string;
  title?: string;
  description?: string;
}

export interface ShareBundleRecord {
  kind: 'text' | 'url' | 'file';
  utd: string;
  title: string;
  text: string;
  uri: string;
  description: string;
}

export interface ShareBundlePayload {
  title: string;
  records: ShareBundleRecord[];
  droppedCount: number;
  blockedReason: '' | 'demo' | 'private' | 'sensitive' | 'empty';
}

export interface SwarmShareSummaryInput {
  title: string;
  active: boolean;
  workingCount: number;
  workerCount: number;
  highlights?: readonly string[];
}

export interface MeetingShareSummaryInput {
  title: string;
  isPrivate: boolean;
  timeLabel?: string;
  provider?: string;
  notes?: string;
  joinUrl?: string;
}

const SENSITIVE_PATTERNS: readonly RegExp[] = [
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

const SHARE_AUTHORITY_AT_RE = /^[a-z][a-z0-9+.-]*:\/\/[^/?#\s]*@/i;
const SHARE_FORBIDDEN_SYS_PATH_RE = /(?:^|\/)(?:etc|proc|sys|dev|root|system|vendor)(?:\/|$)|\/data\/(?:local|system)(?:\/|$)/i;
const SHARE_UTD_RE = /^[a-z0-9][a-z0-9._-]{1,127}$/;

const MAX_SHARE_TITLE: number = 120;
const MAX_SHARE_TEXT: number = 4000;
const MAX_SHARE_HIGHLIGHTS: number = 4;
const MAX_SHARE_HIGHLIGHT_LEN: number = 240;

function stripControlCharsForScan(raw: string): string {
  return raw.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '');
}

function decodeUriRepeatedly(raw: string): string | undefined {
  let current = raw;
  for (let pass = 0; pass < 4; pass++) {
    let next = current;
    try {
      next = decodeURIComponent(current);
    } catch (_) {
      return undefined;
    }
    if (next === current) break;
    current = next;
  }
  return current;
}

/**
 * Evaluate raw and control-char-normalized forms BEFORE truncation so split or trailing
 * credentials can never slip into HarmonyShare IPC.
 */
export function containsSensitiveShareData(raw: string): boolean {
  if (!raw) return false;
  const stripped = stripControlCharsForScan(raw);
  const collapsed = stripped.replace(/\s+/g, ' ');
  for (let i = 0; i < SENSITIVE_PATTERNS.length; i++) {
    const re = SENSITIVE_PATTERNS[i];
    if (re.test(raw) || re.test(stripped) || re.test(collapsed)) return true;
  }
  return false;
}

export function sanitizeShareTitle(raw: string, fallback: string = 'Persona'): string {
  const source = raw || '';
  if (containsSensitiveShareData(source)) return fallback;
  const cleaned = source.replace(/[\u0000-\u001f\u007f]/g, ' ').replace(/\s+/g, ' ').trim();
  if (!cleaned) return fallback;
  return cleaned.length > MAX_SHARE_TITLE ? cleaned.slice(0, MAX_SHARE_TITLE - 1).trimEnd() + '…' : cleaned;
}

export function sanitizeShareText(raw: string): string {
  const source = raw || '';
  if (containsSensitiveShareData(source)) return '';
  const cleaned = source.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '').trim();
  if (!cleaned) return '';
  return cleaned.length > MAX_SHARE_TEXT ? cleaned.slice(0, MAX_SHARE_TEXT - 1).trimEnd() + '…' : cleaned;
}

export function sanitizeShareUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.length > 1024 || /[\u0000-\u001f\u007f\s]/.test(trimmed)) return '';
  if (SHARE_AUTHORITY_AT_RE.test(trimmed)) return '';
  if (containsSensitiveShareData(trimmed)) return '';
  const decoded = decodeUriRepeatedly(trimmed);
  if (decoded === undefined || containsSensitiveShareData(decoded)) return '';
  if (!/^(https?|persona):\/\/[^\s]+$/i.test(trimmed)) return '';
  return trimmed;
}

export function sanitizeShareUtd(raw: string, fallback: string = ''): string {
  const normalized = (raw || '').trim().toLowerCase();
  if (SHARE_UTD_RE.test(normalized)) return normalized;
  const fb = (fallback || '').trim().toLowerCase();
  return SHARE_UTD_RE.test(fb) ? fb : '';
}

export function isSafeHarmonyShareFileUri(raw: string): boolean {
  const uri = (raw || '').trim();
  if (!uri || uri.length > MAX_HARMONY_SHARE_URI_LEN) return false;
  if (/[\u0000-\u001f\u007f]/.test(uri)) return false;
  if (uri.includes('..') || uri.includes('\\')) return false;
  if (SHARE_AUTHORITY_AT_RE.test(uri)) return false;
  if (containsSensitiveShareData(uri)) return false;

  const decoded = decodeUriRepeatedly(uri);
  if (decoded === undefined) return false;
  if (decoded.includes('..') || decoded.includes('\\') || /[\u0000-\u001f\u007f]/.test(decoded)) return false;
  if (SHARE_AUTHORITY_AT_RE.test(decoded)) return false;
  if (containsSensitiveShareData(decoded)) return false;

  const lower = decoded.toLowerCase();
  if (/^(javascript|data|vbscript|about|blob|ftp|ftps|smb|ssh|tel|mailto|http|https):/i.test(lower)) return false;
  if (SHARE_FORBIDDEN_SYS_PATH_RE.test(lower)) return false;

  if (/^fd:\/\/\d+$/i.test(lower)) return true;
  if (lower.startsWith('file://media/')) return true;
  if (lower.startsWith('datashare:///media/')) return true;
  if (lower.startsWith('file://docs/')) return true;
  if (lower.startsWith('content://')) return true;
  if (/^file:\/\/\/data\/storage\/el[1-5](?:\/|$)/i.test(lower)) return true;
  if (/^file:\/\/[a-z0-9][a-z0-9._-]{1,127}\/data\/storage\/el[1-5](?:\/|$)/i.test(decoded)) return true;
  return false;
}

export function canonicalHarmonyShareUriKey(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';
  const decoded = decodeUriRepeatedly(trimmed);
  const basis = decoded !== undefined ? decoded : trimmed;
  const noQuery = basis.split(/[?#]/)[0];
  const sepIdx = noQuery.indexOf('://');
  if (sepIdx < 0) return noQuery;
  const scheme = noQuery.slice(0, sepIdx).toLowerCase();
  const rest = noQuery.slice(sepIdx + 3);
  if (scheme === 'file' || scheme === 'datashare') {
    const slashIdx = rest.indexOf('/');
    if (slashIdx >= 0) {
      return scheme + '://' + rest.slice(0, slashIdx).toLowerCase() + rest.slice(slashIdx);
    }
    return scheme + '://' + rest.toLowerCase();
  }
  return scheme + '://' + rest;
}

export function buildShareTextPayload(
  title: string,
  text: string,
  url: string = ''
): ShareTextPayload | undefined {
  const safeText = sanitizeShareText(text);
  const safeUrl = sanitizeShareUrl(url);
  if (!safeText && !safeUrl) return undefined;
  return {
    title: sanitizeShareTitle(title),
    text: safeText,
    url: safeUrl
  };
}

export function buildConversationSharePayload(
  demo: boolean,
  title: string,
  messages: readonly ShareMessageLike[]
): ShareTextPayload | undefined {
  if (demo) return undefined;
  for (let i = messages.length - 1; i >= 0; i--) {
    const msg = messages[i];
    if (!msg || (msg.role !== 'assistant' && msg.role !== 'user')) continue;
    const candidate = sanitizeShareText(msg.text);
    if (candidate) {
      return {
        title: sanitizeShareTitle(title),
        text: candidate,
        url: ''
      };
    }
  }
  return undefined;
}

export function buildSwarmSharePayload(
  demo: boolean,
  input: SwarmShareSummaryInput
): ShareTextPayload | undefined {
  if (demo || !input) return undefined;
  if (containsSensitiveShareData(input.title || '')) return undefined;
  const safeTitle = sanitizeShareTitle(input.title, 'Swarm');
  const rawWorking = Number.isFinite(input.workingCount) ? Math.max(0, Math.floor(input.workingCount)) : 0;
  const rawTotal = Number.isFinite(input.workerCount) ? Math.max(0, Math.floor(input.workerCount)) : 0;
  const total = Math.max(rawTotal, rawWorking);
  const working = Math.min(rawWorking, total);
  const statusLine = (input.active ? 'Active' : 'Idle') + ' · ' + String(working) + '/' + String(total) + ' workers';
  const lines: string[] = [safeTitle, statusLine];
  if (input.highlights && input.highlights.length > 0) {
    let added = 0;
    for (let i = 0; i < input.highlights.length && added < MAX_SHARE_HIGHLIGHTS; i++) {
      const cleaned = sanitizeShareText(input.highlights[i]);
      if (!cleaned) continue;
      const single = cleaned.replace(/\s+/g, ' ').trim();
      if (!single) continue;
      const clipped = single.length > MAX_SHARE_HIGHLIGHT_LEN
        ? single.slice(0, MAX_SHARE_HIGHLIGHT_LEN - 1).trimEnd() + '…'
        : single;
      lines.push('- ' + clipped);
      added++;
    }
  }
  const summary = sanitizeShareText(lines.join('\n'));
  if (!summary) return undefined;
  return {
    title: safeTitle,
    text: summary,
    url: ''
  };
}

export function buildMeetingSharePayload(
  demo: boolean,
  input: MeetingShareSummaryInput
): ShareTextPayload | undefined {
  if (demo || !input || input.isPrivate !== false) return undefined;
  if (containsSensitiveShareData(input.title || '')) return undefined;
  const safeTitle = sanitizeShareTitle(input.title, '');
  if (!safeTitle) return undefined;
  const lines: string[] = [safeTitle];
  const metaParts: string[] = [];
  if (input.timeLabel) {
    const safeTime = sanitizeShareText(input.timeLabel).replace(/\s+/g, ' ').trim();
    if (safeTime) metaParts.push(safeTime);
  }
  if (input.provider) {
    const safeProvider = sanitizeShareText(input.provider).replace(/\s+/g, ' ').trim();
    if (safeProvider) metaParts.push(safeProvider);
  }
  if (metaParts.length > 0) {
    lines.push(metaParts.join(' · '));
  }
  if (input.notes) {
    const safeNotes = sanitizeShareText(input.notes);
    if (safeNotes) lines.push(safeNotes);
  }
  const safeUrl = input.joinUrl ? sanitizeShareUrl(input.joinUrl) : '';
  const summary = sanitizeShareText(lines.join('\n'));
  if (!summary && !safeUrl) return undefined;
  return {
    title: safeTitle,
    text: summary,
    url: safeUrl
  };
}

export function buildMultiRecordShareBundle(
  demo: boolean,
  title: string,
  text: string = '',
  url: string = '',
  files: readonly ShareFileCandidate[] = []
): ShareBundlePayload {
  if (demo) {
    return { title: '', records: [], droppedCount: 0, blockedReason: 'demo' };
  }
  if (containsSensitiveShareData(title || '')) {
    return { title: '', records: [], droppedCount: 1 + files.length, blockedReason: 'sensitive' };
  }
  const safeTitle = sanitizeShareTitle(title);
  const records: ShareBundleRecord[] = [];
  let droppedCount = 0;
  let sawSensitive = false;

  if (text && text.trim().length > 0) {
    if (containsSensitiveShareData(text)) {
      droppedCount++;
      sawSensitive = true;
    } else {
      const safeText = sanitizeShareText(text);
      if (safeText) {
        records.push({
          kind: 'text',
          utd: 'general.plain-text',
          title: safeTitle,
          text: safeText,
          uri: '',
          description: ''
        });
      }
    }
  }

  if (url && url.trim().length > 0) {
    if (containsSensitiveShareData(url)) {
      droppedCount++;
      sawSensitive = true;
    } else {
      const safeUrl = sanitizeShareUrl(url);
      if (safeUrl && records.length < MAX_HARMONY_SHARE_RECORDS) {
        records.push({
          kind: 'url',
          utd: 'general.hyperlink',
          title: safeTitle,
          text: '',
          uri: safeUrl,
          description: ''
        });
      } else {
        droppedCount++;
      }
    }
  }

  const seenKeys = new Set<string>();
  for (let i = 0; i < files.length; i++) {
    const file = files[i];
    if (!file) {
      droppedCount++;
      continue;
    }
    const rawUri = (file.uri || '').trim();
    const rawFileTitle = file.title || '';
    const rawFileDesc = file.description || '';
    if (
      containsSensitiveShareData(rawUri) ||
      containsSensitiveShareData(rawFileTitle) ||
      containsSensitiveShareData(rawFileDesc)
    ) {
      droppedCount++;
      sawSensitive = true;
      continue;
    }
    const safeUtd = sanitizeShareUtd(file.utd);
    if (!safeUtd || !isSafeHarmonyShareFileUri(rawUri)) {
      droppedCount++;
      continue;
    }
    const dedupeKey = canonicalHarmonyShareUriKey(rawUri);
    if (!dedupeKey || seenKeys.has(dedupeKey)) {
      droppedCount++;
      continue;
    }
    seenKeys.add(dedupeKey);
    if (records.length >= MAX_HARMONY_SHARE_RECORDS) {
      droppedCount++;
      continue;
    }
    records.push({
      kind: 'file',
      utd: safeUtd,
      title: sanitizeShareTitle(rawFileTitle, safeTitle),
      text: '',
      uri: rawUri,
      description: rawFileDesc ? sanitizeShareText(rawFileDesc) : ''
    });
  }

  if (records.length === 0) {
    return {
      title: '',
      records: [],
      droppedCount: droppedCount,
      blockedReason: sawSensitive ? 'sensitive' : 'empty'
    };
  }
  return {
    title: safeTitle,
    records: records,
    droppedCount: droppedCount,
    blockedReason: ''
  };
}
