/**
 * Pure-TS allowlist and manifest validation policy for HarmonyOS `BackupExtensionAbility` (Wave 76).
 * Self-contained (zero relative or `@kit.` imports). Ensures credentials, tokens, databases,
 * attachments, recordings, health caches, and path-traversal entries are NEVER exported or restored.
 */

export const BACKUP_MANIFEST_VERSION: number = 1;
export const BACKUP_MANIFEST_FILENAME: string = 'persona_backup_manifest.json';
export const BACKUP_MANIFEST_TMP_FILENAME: string = 'persona_backup_manifest.tmp';
export const BACKUP_MANIFEST_MAX_BYTES: number = 64 * 1024;
export const BACKUP_MAX_KEYS_PER_STORE: number = 32;
export const BACKUP_MAX_VALUE_LEN: number = 256;

export const BACKUP_SAFE_PREF_STORES: readonly string[] = [
  'persona_phone_text_size',
  'persona_live_screen',
  'persona_dictation',
  'persona_meeting_audio',
  'persona_hand_preference',
  'persona_inbox',
  'persona_phone_alarms',
  'persona_orchestration_notice'
];

export type BackupPrimitiveValue = string | number | boolean;

export interface BackupManifest {
  version: number;
  createdAtMs: number;
  appVersionCode: number;
  stores: Record<string, Record<string, BackupPrimitiveValue>>;
}

export interface BackupExportResult {
  manifest: BackupManifest;
  json: string;
  exportedStores: number;
  exportedKeys: number;
  skippedKeys: number;
}

export interface BackupRestoreValidationResult {
  ok: boolean;
  reason: string;
  entries: Record<string, Record<string, BackupPrimitiveValue>>;
  acceptedStores: number;
  acceptedKeys: number;
  rejectedKeys: number;
}

const SAFE_STORE_SET: Set<string> = new Set<string>(BACKUP_SAFE_PREF_STORES);
const FORBIDDEN_KEYS: Set<string> = new Set<string>(['__proto__', 'constructor', 'prototype']);
const CONTROL_OR_BIDI_RE: RegExp = /[\u0000-\u001f\u007f-\u009f\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;
const SENSITIVE_KEY_RE: RegExp = /(?:token|secret|password|passwd|passcode|pwd|credential|auth|cookie|bearer|private[_-]?key|api[_-]?key|ssh[_-]?key|session[_-]?key|pairing|device[_-]?token|push[_-]?token|cert|fingerprint|demo)/i;
const SENSITIVE_VALUE_RE: RegExp = /(?:\b(?:(?:sk|pk)[-_]|(?:ghp|gho|ghu|ghs|ghr)_|glpat-|xox[baprs]-|AKIA|AIza)[A-Za-z0-9_-]{8,}|\bbearer\s+[A-Za-z0-9._\-+/=]{8,}|-----BEGIN(?:\s+[A-Z0-9]+){0,4}\s+PRIVATE\s+KEY-----|[a-z][a-z0-9+.-]*:\/\/[^/\s:@]+:[^/\s@]+@|\b(?:ssh-rsa|ssh-ed25519|ecdsa-sha2-nistp\d+)\s+[A-Za-z0-9+/=]{16,}|(?:^|[^A-Za-z0-9])(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|token|secret|password|passwd|passcode|pwd|cookie)["']?\s*[:=]\s*\S+)/i;

function decodePercentBounded(input: string, maxPasses: number = 3): string {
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

export function isAllowlistedBackupStore(name: string | undefined | null): boolean {
  if (typeof name !== 'string') return false;
  return SAFE_STORE_SET.has(name);
}

export function isSafeBackupRelativePath(relPath: string | undefined | null): boolean {
  if (typeof relPath !== 'string') return false;
  if (!relPath || relPath.length > 160) return false;
  if (relPath !== relPath.trim()) return false;
  if (CONTROL_OR_BIDI_RE.test(relPath)) return false;
  if (relPath.startsWith('/') || relPath.includes('\\')) return false;
  const decoded = decodePercentBounded(relPath, 3);
  if (CONTROL_OR_BIDI_RE.test(decoded) || decoded.startsWith('/') || decoded.includes('\\')) {
    return false;
  }
  const parts = relPath.split('/');
  for (let i = 0; i < parts.length; i++) {
    const seg = parts[i];
    if (!seg || seg === '.' || seg === '..') return false;
  }
  const decodedParts = decoded.split('/');
  for (let i = 0; i < decodedParts.length; i++) {
    const seg = decodedParts[i];
    if (!seg || seg === '.' || seg === '..') return false;
  }
  return true;
}

export function resolveSafeBackupFilePath(baseDir: string, fileName: string): string {
  if (typeof baseDir !== 'string' || !baseDir.trim()) return '';
  if (!isSafeBackupRelativePath(fileName) || fileName.includes('/')) return '';
  if (CONTROL_OR_BIDI_RE.test(baseDir)) return '';
  const normalizedBase = baseDir.replace(/\/+$/, '');
  if (!normalizedBase || !normalizedBase.startsWith('/')) return '';
  return `${normalizedBase}/${fileName}`;
}

export function isSensitiveBackupKey(key: string | undefined | null): boolean {
  if (typeof key !== 'string' || !key || key.length > 96) return true;
  if (key !== key.trim()) return true;
  if (FORBIDDEN_KEYS.has(key)) return true;
  if (CONTROL_OR_BIDI_RE.test(key)) return true;
  if (key.includes('..') || key.includes('/') || key.includes('\\')) return true;
  return SENSITIVE_KEY_RE.test(key);
}

export function isSensitiveBackupValue(value: BackupPrimitiveValue): boolean {
  if (typeof value === 'boolean') return false;
  if (typeof value === 'number') return !Number.isFinite(value);
  if (typeof value !== 'string') return true;
  if (value.length > BACKUP_MAX_VALUE_LEN) return true;
  if (CONTROL_OR_BIDI_RE.test(value)) return true;
  const decoded = decodePercentBounded(value, 3);
  return SENSITIVE_VALUE_RE.test(value) || SENSITIVE_VALUE_RE.test(decoded);
}

function isPrimitiveValue(value: Object | undefined | null): value is BackupPrimitiveValue {
  if (typeof value === 'boolean') return true;
  if (typeof value === 'number') return Number.isFinite(value);
  if (typeof value === 'string') return value.length <= BACKUP_MAX_VALUE_LEN;
  return false;
}

function utf8ByteLength(text: string): number {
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

export function sanitizeBackupManifestForExport(
  rawStores: Record<string, Record<string, Object>>,
  nowMs: number = Date.now(),
  appVersionCode: number = 0
): BackupExportResult {
  const safeStores: Record<string, Record<string, BackupPrimitiveValue>> = {};
  let exportedStores = 0;
  let exportedKeys = 0;
  let skippedKeys = 0;

  const storeNames = Object.keys(rawStores || {});
  for (let s = 0; s < storeNames.length; s++) {
    const storeName = storeNames[s];
    if (!isAllowlistedBackupStore(storeName)) {
      const ignored = rawStores[storeName];
      if (ignored && typeof ignored === 'object' && !Array.isArray(ignored)) {
        skippedKeys += Object.keys(ignored).length;
      }
      continue;
    }
    const src = rawStores[storeName];
    if (!src || typeof src !== 'object' || Array.isArray(src)) continue;
    const keys = Object.keys(src);
    const outStore: Record<string, BackupPrimitiveValue> = {};
    let storeCount = 0;
    for (let k = 0; k < keys.length; k++) {
      const key = keys[k];
      if (storeCount >= BACKUP_MAX_KEYS_PER_STORE || isSensitiveBackupKey(key)) {
        skippedKeys++;
        continue;
      }
      const val = src[key];
      if (!isPrimitiveValue(val) || isSensitiveBackupValue(val)) {
        skippedKeys++;
        continue;
      }
      outStore[key] = val;
      storeCount++;
      exportedKeys++;
    }
    if (storeCount > 0) {
      safeStores[storeName] = outStore;
      exportedStores++;
    }
  }

  let manifest: BackupManifest = {
    version: BACKUP_MANIFEST_VERSION,
    createdAtMs: Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : 0,
    appVersionCode: Number.isFinite(appVersionCode) && appVersionCode > 0 ? Math.floor(appVersionCode) : 0,
    stores: safeStores
  };
  let json = JSON.stringify(manifest);

  // Enforce strict 64 KiB manifest ceiling by dropping trailing stores if needed.
  if (utf8ByteLength(json) > BACKUP_MANIFEST_MAX_BYTES) {
    const names = Object.keys(safeStores);
    while (names.length > 0 && utf8ByteLength(json) > BACKUP_MANIFEST_MAX_BYTES) {
      const drop = names.pop() as string;
      const droppedCount = Object.keys(safeStores[drop]).length;
      delete safeStores[drop];
      exportedStores = Math.max(0, exportedStores - 1);
      exportedKeys = Math.max(0, exportedKeys - droppedCount);
      skippedKeys += droppedCount;
      manifest = {
        version: manifest.version,
        createdAtMs: manifest.createdAtMs,
        appVersionCode: manifest.appVersionCode,
        stores: safeStores
      };
      json = JSON.stringify(manifest);
    }
  }

  return {
    manifest: manifest,
    json: json,
    exportedStores: exportedStores,
    exportedKeys: exportedKeys,
    skippedKeys: skippedKeys
  };
}

export function parseAndValidateBackupManifestForRestore(
  rawJson: string | undefined | null,
  _bundleVersionCode: number = 0
): BackupRestoreValidationResult {
  const emptyEntries: Record<string, Record<string, BackupPrimitiveValue>> = {};
  if (typeof rawJson !== 'string' || !rawJson.trim()) {
    return { ok: false, reason: 'empty_manifest', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }
  if (utf8ByteLength(rawJson) > BACKUP_MANIFEST_MAX_BYTES) {
    return { ok: false, reason: 'manifest_too_large', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }
  let parsed: Object;
  try {
    parsed = JSON.parse(rawJson) as Object;
  } catch (_) {
    return { ok: false, reason: 'malformed_json', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return { ok: false, reason: 'invalid_root', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }
  const root = parsed as Record<string, Object>;
  if (Object.prototype.hasOwnProperty.call(root, '__proto__') ||
    Object.prototype.hasOwnProperty.call(root, 'constructor') ||
    Object.prototype.hasOwnProperty.call(root, 'prototype')) {
    return { ok: false, reason: 'forbidden_key', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }
  const version = root['version'];
  if (typeof version !== 'number' || !Number.isInteger(version) || version !== BACKUP_MANIFEST_VERSION) {
    return { ok: false, reason: 'unsupported_version', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }
  const rawStores = root['stores'];
  if (!rawStores || typeof rawStores !== 'object' || Array.isArray(rawStores)) {
    return { ok: false, reason: 'invalid_stores', entries: emptyEntries, acceptedStores: 0, acceptedKeys: 0, rejectedKeys: 0 };
  }

  const storesObj = rawStores as Record<string, Object>;
  const accepted: Record<string, Record<string, BackupPrimitiveValue>> = {};
  let acceptedStores = 0;
  let acceptedKeys = 0;
  let rejectedKeys = 0;

  const storeNames = Object.keys(storesObj);
  for (let s = 0; s < storeNames.length; s++) {
    const storeName = storeNames[s];
    if (FORBIDDEN_KEYS.has(storeName) || !isAllowlistedBackupStore(storeName)) {
      const bad = storesObj[storeName];
      if (bad && typeof bad === 'object' && !Array.isArray(bad)) {
        rejectedKeys += Object.keys(bad as Record<string, Object>).length;
      } else {
        rejectedKeys++;
      }
      continue;
    }
    const rawStore = storesObj[storeName];
    if (!rawStore || typeof rawStore !== 'object' || Array.isArray(rawStore)) {
      rejectedKeys++;
      continue;
    }
    const storeRec = rawStore as Record<string, Object>;
    const keys = Object.keys(storeRec);
    const cleanStore: Record<string, BackupPrimitiveValue> = {};
    let storeCount = 0;
    for (let k = 0; k < keys.length; k++) {
      const key = keys[k];
      if (storeCount >= BACKUP_MAX_KEYS_PER_STORE || isSensitiveBackupKey(key)) {
        rejectedKeys++;
        continue;
      }
      const val = storeRec[key];
      if (!isPrimitiveValue(val) || isSensitiveBackupValue(val)) {
        rejectedKeys++;
        continue;
      }
      cleanStore[key] = val;
      storeCount++;
      acceptedKeys++;
    }
    if (storeCount > 0) {
      accepted[storeName] = cleanStore;
      acceptedStores++;
    }
  }

  return {
    ok: true,
    reason: 'ok',
    entries: accepted,
    acceptedStores: acceptedStores,
    acceptedKeys: acceptedKeys,
    rejectedKeys: rejectedKeys
  };
}

export function buildBackupExtensionResultJson(errorCode: number, errorInfo: string): string {
  const safeCode = Number.isFinite(errorCode) ? Math.floor(errorCode) : -1;
  const safeInfo = typeof errorInfo === 'string'
    ? errorInfo.replace(CONTROL_OR_BIDI_RE, ' ').trim().slice(0, 160)
    : '';
  return JSON.stringify([
    {
      type: 'ErrorInfo',
      errorCode: String(safeCode),
      errorInfo: safeInfo
    }
  ]);
}
