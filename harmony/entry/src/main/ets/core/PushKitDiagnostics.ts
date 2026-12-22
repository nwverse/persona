export type PushKitDiagnosticsStatus = 'idle' | 'token_ready' | 'registered' | 'unavailable';

export interface PushKitDiagnosticsInput {
  status?: string;
  registered: boolean;
  token: string;
  lastCheckedAtMs?: number;
  messageCount?: number;
}

export interface PushKitDiagnosticsSnapshot {
  status: PushKitDiagnosticsStatus;
  registered: boolean;
  hasToken: boolean;
  maskedToken: string;
  tokenLength: number;
  tokenFingerprint: string;
  lastCheckedAtMs: number;
  messageCount: number;
}

// No token format can distinguish every account name from an SDK token. Even
// plausible device tokens get a constant label, never a prefix or suffix.
function canFingerprintToken(value: string): boolean {
  return value.length >= 12 && value.length <= 4096 && /^[A-Za-z0-9-]+$/.test(value) &&
    /[A-Za-z]/.test(value) && /[0-9]/.test(value) && !/[0-9]{10,}/.test(value);
}

export function maskPushKitToken(token: string): string {
  const trimmed = typeof token === 'string' ? token.trim() : '';
  return trimmed && trimmed !== '[redacted]' ? '[redacted]' : '';
}

/** Local comparison only. A short FNV checksum is not a security or identity boundary. */
export function computePushKitTokenFingerprint(token: string): string {
  const trimmed = typeof token === 'string' ? token.trim() : '';
  if (!trimmed) return '';
  let hash = 0x811c9dc5;
  for (let i = 0; i < trimmed.length; i++) {
    const code = trimmed.charCodeAt(i);
    if (code < 0x80) {
      hash ^= code;
      hash = Math.imul(hash, 0x01000193);
    } else if (code < 0x800) {
      hash ^= 0xc0 | (code >> 6);
      hash = Math.imul(hash, 0x01000193);
      hash ^= 0x80 | (code & 0x3f);
      hash = Math.imul(hash, 0x01000193);
    } else {
      hash ^= 0xe0 | (code >> 12);
      hash = Math.imul(hash, 0x01000193);
      hash ^= 0x80 | ((code >> 6) & 0x3f);
      hash = Math.imul(hash, 0x01000193);
      hash ^= 0x80 | (code & 0x3f);
      hash = Math.imul(hash, 0x01000193);
    }
  }
  return (hash >>> 0).toString(16).padStart(8, '0');
}

export function normalizePushKitStatus(
  status: string | undefined,
  registered: boolean,
  hasToken: boolean
): PushKitDiagnosticsStatus {
  if (hasToken && registered) return 'registered';
  if (hasToken) return 'token_ready';
  if (status === 'unavailable') return 'unavailable';
  return 'idle';
}

export function buildPushKitDiagnosticsSnapshot(input: PushKitDiagnosticsInput): PushKitDiagnosticsSnapshot {
  const trimmed = typeof input.token === 'string' ? input.token.trim() : '';
  const hasToken = trimmed.length > 0;
  const registered = input.registered === true && hasToken;
  const fingerprintable = canFingerprintToken(trimmed);
  const status = normalizePushKitStatus(input.status, registered, hasToken);
  const lastCheckedAtMs =
    typeof input.lastCheckedAtMs === 'number' && Number.isFinite(input.lastCheckedAtMs) && input.lastCheckedAtMs > 0
      ? Math.trunc(input.lastCheckedAtMs)
      : 0;
  const messageCount =
    typeof input.messageCount === 'number' && Number.isFinite(input.messageCount) && input.messageCount >= 0
      ? Math.trunc(input.messageCount)
      : 0;
  return {
    status,
    registered,
    hasToken,
    maskedToken: fingerprintable ? maskPushKitToken(trimmed) : '',
    tokenLength: trimmed.length,
    tokenFingerprint: fingerprintable ? computePushKitTokenFingerprint(trimmed) : '',
    lastCheckedAtMs,
    messageCount
  };
}
