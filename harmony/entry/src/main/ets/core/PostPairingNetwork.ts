/**
 * Pure TypeScript post-pairing network management: Hub addresses (direct/LAN/relay/Cloudflare),
 * Cloudflare Access service token validation (strictly never leaking secrets), reachability
 * result presentation, and Connect Another Device QR / pairing code protocol helpers.
 *
 * Wire references:
 *   - POST /api/v1/auth/pair-codes ({ web?: string } -> { token, pair_url, web_url, expires_at })
 *   - Apple `CloudflareAccessView.swift`, `HubAddressesView.swift`, `ConnectDeviceView.swift`
 */

export type HubAddressRouteKind = 'direct' | 'lan' | 'relay' | 'cloudflare';

export type HubAddressInputStatus = 'empty' | 'ready' | 'unsupported_scheme' | 'invalid' | 'duplicate';

export interface HubAddressValidation {
  readonly status: HubAddressInputStatus;
  readonly normalizedUrl: string;
}

export interface HubAddressEntry {
  readonly url: string;
  readonly isPrimary: boolean;
  readonly isInUse: boolean;
  readonly routeKind: HubAddressRouteKind;
  readonly hasAccessToken: boolean;
}

export interface HubReachabilityStatus {
  readonly url: string;
  readonly state: 'idle' | 'testing' | 'reachable' | 'unreachable';
  readonly latencyMs: number;
  readonly errorCode: string;
}

export type ConnectDeviceTarget = 'app' | 'web';

export interface ConnectDevicePairCode {
  readonly token: string;
  readonly pairUrl: string;
  readonly webUrl: string;
  readonly expiresAtMs: number;
  readonly via: string[];
}

export const AUTH_PAIR_CODES_PATH: string = '/api/v1/auth/pair-codes';

function extractHostname(rawUrl: string): string {
  const clean = (rawUrl || '').trim();
  const match = /^https?:\/\/([^/?#]+)/i.exec(clean);
  if (!match) return '';
  let authority = match[1];
  const atIdx = authority.lastIndexOf('@');
  if (atIdx >= 0) authority = authority.slice(atIdx + 1);
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    return closeIdx >= 0 ? authority.slice(0, closeIdx + 1).toLowerCase() : authority.toLowerCase();
  }
  const colonIdx = authority.indexOf(':');
  return (colonIdx >= 0 ? authority.slice(0, colonIdx) : authority).toLowerCase();
}

function isIpv4PrivateOrCgnat(host: string): boolean {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (!m) return false;
  const a = Number(m[1]);
  const b = Number(m[2]);
  if (a === 10 || a === 127) return true;
  if (a === 192 && b === 168) return true;
  if (a === 172 && b >= 16 && b <= 31) return true;
  if (a === 100 && b >= 64 && b <= 127) return true; // Tailscale / CGNAT
  return false;
}

export function isLoopbackHubUrl(rawUrl: string): boolean {
  const host = extractHostname(rawUrl);
  if (!host) return false;
  return host === 'localhost' || host.endsWith('.localhost') ||
    host === '::1' || host === '[::1]' || host.startsWith('127.');
}

export function classifyHubAddressKind(rawUrl: string, hasAccessToken: boolean = false): HubAddressRouteKind {
  const host = extractHostname(rawUrl);
  if (hasAccessToken || host.endsWith('.cfargotunnel.com') || host.endsWith('.trycloudflare.com')) {
    return 'cloudflare';
  }
  if (!host) return 'direct';
  if (isLoopbackHubUrl(rawUrl) || host.endsWith('.local') || host.endsWith('.lan') || isIpv4PrivateOrCgnat(host)) {
    return 'lan';
  }
  if (host.includes('relay') || host.endsWith('.ts.net') || host.endsWith('.ngrok-free.app') || host.endsWith('.ngrok.io')) {
    return 'relay';
  }
  return 'direct';
}

export function normalizeHubAddressUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';
  let candidate = trimmed;
  if (!/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(candidate)) {
    candidate = 'https://' + candidate;
  }
  while (candidate.endsWith('/') && candidate.length > 9) {
    candidate = candidate.slice(0, candidate.length - 1);
  }
  return candidate;
}

export function validateHubAddressInput(raw: string, existingUrls: readonly string[]): HubAddressValidation {
  const trimmed = (raw || '').trim();
  if (!trimmed) {
    return { status: 'empty', normalizedUrl: '' };
  }
  const hasScheme = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\//.exec(trimmed);
  if (hasScheme) {
    const scheme = hasScheme[1].toLowerCase();
    if (scheme !== 'https' && scheme !== 'http') {
      return { status: 'unsupported_scheme', normalizedUrl: '' };
    }
  }
  const normalized = normalizeHubAddressUrl(trimmed);
  if (/[\s\u0000-\u001f\u007f]/.test(normalized)) {
    return { status: 'invalid', normalizedUrl: '' };
  }
  const host = extractHostname(normalized);
  if (!host || host.includes('..') || !/^[a-z0-9.:\[\]-]+$/.test(host)) {
    return { status: 'invalid', normalizedUrl: '' };
  }
  // Reject bare single-label invalid strings unless localhost or valid IPv6 bracket
  if (!host.includes('.') && host !== 'localhost' && !host.startsWith('[')) {
    return { status: 'invalid', normalizedUrl: '' };
  }
  const canonicalExisting = new Set<string>(
    existingUrls.map((u: string) => normalizeHubAddressUrl(u).toLowerCase())
  );
  if (canonicalExisting.has(normalized.toLowerCase())) {
    return { status: 'duplicate', normalizedUrl: normalized };
  }
  return { status: 'ready', normalizedUrl: normalized };
}

export function reorderAddressList(addresses: readonly string[], index: number, delta: number): string[] {
  const next = addresses.slice();
  const target = index + delta;
  if (index < 0 || index >= next.length || target < 0 || target >= next.length || index === target) {
    return next;
  }
  const moved = next[index];
  next[index] = next[target];
  next[target] = moved;
  return next;
}

export function buildHubAddressEntries(
  primaryUrl: string,
  candidateUrls: readonly string[],
  activeUrl: string,
  accessOrigin: string
): HubAddressEntry[] {
  const out: HubAddressEntry[] = [];
  const seen = new Set<string>();
  const addEntry = (raw: string, isPrimary: boolean): void => {
    const clean = normalizeHubAddressUrl(raw);
    if (!clean) return;
    const key = clean.toLowerCase();
    if (seen.has(key)) return;
    seen.add(key);
    const hasAccess = !!accessOrigin && clean.toLowerCase().startsWith(accessOrigin.toLowerCase());
    out.push({
      url: clean,
      isPrimary,
      isInUse: !!activeUrl && normalizeHubAddressUrl(activeUrl).toLowerCase() === key,
      routeKind: classifyHubAddressKind(clean, hasAccess),
      hasAccessToken: hasAccess
    });
  };
  if (primaryUrl) addEntry(primaryUrl, true);
  for (const addr of candidateUrls) {
    addEntry(addr, false);
  }
  return out;
}

/** Extracts origin (`scheme://host[:port]`) safely without paths, query strings, or credentials. */
export function extractSafeOrigin(rawUrl: string): string {
  const clean = normalizeHubAddressUrl(rawUrl);
  const m = /^(https?:\/\/)([^/?#]+)/i.exec(clean);
  if (!m) return '';
  let authority = m[2];
  const atIdx = authority.lastIndexOf('@');
  if (atIdx >= 0) authority = authority.slice(atIdx + 1);
  return m[1].toLowerCase() + authority;
}

/** Builds the web sign-in base URL sent to `POST /api/v1/auth/pair-codes` (`{ web }`). */
export function buildWebSignInBase(hubUrl: string): string {
  const clean = (hubUrl || '').trim();
  const m = /^(https?:\/\/)([^/?#]+)(\/[^?#]*)?/i.exec(clean);
  if (!m) return '';
  let authority = m[2];
  const atIdx = authority.lastIndexOf('@');
  if (atIdx >= 0) authority = authority.slice(atIdx + 1);
  let path = m[3] || '/';
  if (!path.endsWith('/')) path += '/';
  return m[1].toLowerCase() + authority + path;
}

export function buildPairCodeRequestBody(hubUrl: string): Record<string, Object> {
  const web = buildWebSignInBase(hubUrl);
  const body: Record<string, Object> = {};
  if (web) body['web'] = web;
  return body;
}

export function parsePairCodeResponse(raw: Record<string, Object> | null | undefined, nowMs: number = Date.now()): ConnectDevicePairCode | null {
  if (!raw || typeof raw !== 'object') return null;
  const token = typeof raw['token'] === 'string' ? (raw['token'] as string).trim() : '';
  if (!token) return null;
  const pairUrl = typeof raw['pair_url'] === 'string' ? (raw['pair_url'] as string).trim() : '';
  const webUrl = typeof raw['web_url'] === 'string' ? (raw['web_url'] as string).trim() : '';
  const expiresRaw = typeof raw['expires_at'] === 'string' ? (raw['expires_at'] as string).trim() : '';
  const parsedExp = expiresRaw ? Date.parse(expiresRaw) : Number.NaN;
  const expiresAtMs = Number.isFinite(parsedExp) ? parsedExp : nowMs + 10 * 60 * 1000;
  const viaRaw = Array.isArray(raw['via']) ? (raw['via'] as Object[]) : [];
  const via: string[] = [];
  for (const item of viaRaw) {
    if (typeof item === 'string' && item.trim()) via.push(item.trim());
  }
  return { token, pairUrl, webUrl, expiresAtMs, via };
}

export function pairCodeSecondsLeft(expiresAtMs: number, nowMs: number): number {
  if (!Number.isFinite(expiresAtMs) || !Number.isFinite(nowMs)) return 0;
  return Math.max(0, Math.ceil((expiresAtMs - nowMs) / 1000));
}

export function formatPairCodeCountdown(seconds: number): string {
  const clamped = Math.max(0, Math.trunc(seconds));
  const m = Math.floor(clamped / 60);
  const s = clamped % 60;
  return String(m) + ':' + String(s).padStart(2, '0');
}

/**
 * Selects the QR payload string for HarmonyOS `QRCode(value)` for either another Persona App
 * or a web browser, falling back cleanly when `pair_url` or `web_url` is absent.
 */
export function selectConnectDeviceQrPayload(code: ConnectDevicePairCode, target: ConnectDeviceTarget): string {
  if (target === 'web') {
    return code.webUrl || code.pairUrl || code.token;
  }
  return code.pairUrl || code.token;
}

/** Validates Cloudflare Access fields without ever returning raw secret values in diagnostics. */
export function validateCloudflareAccessDraft(
  origin: string,
  clientId: string,
  clientSecret: string
): { readonly valid: boolean; readonly clearing: boolean; readonly errorCode: string } {
  const id = (clientId || '').trim();
  const secret = (clientSecret || '').trim();
  if (!id && !secret) {
    return { valid: true, clearing: true, errorCode: '' };
  }
  if (!id || !secret) {
    return { valid: false, clearing: false, errorCode: 'cloudflare_access_incomplete' };
  }
  if (!origin.toLowerCase().startsWith('https://')) {
    return { valid: false, clearing: false, errorCode: 'credentials_require_https' };
  }
  if (id.length > 1024 || secret.length > 4096 || /[\u0000-\u001f\u007f]/.test(id) || /[\u0000-\u001f\u007f]/.test(secret)) {
    return { valid: false, clearing: false, errorCode: 'cloudflare_access_invalid' };
  }
  return { valid: true, clearing: false, errorCode: '' };
}

/** Masks a CF Access Client ID for safe display; never accepts or prints secrets. */
export function maskAccessClientId(clientId: string): string {
  const clean = (clientId || '').trim();
  if (!clean) return '';
  if (clean.length <= 8) return '••••' + clean.slice(-2);
  return clean.slice(0, 4) + '••••' + clean.slice(-4);
}
