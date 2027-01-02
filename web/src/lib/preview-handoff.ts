// Remote browser preview handoff (RFC #51948 Stage A1 Slice 4, T8): pure parsing and validation for the additive
// blocked/page handoff fields plus the one-click POST /api/v1/machines/{mid}/open-url call. Imported only by the
// lazy PreviewPanel so the first-screen bundle stays unchanged.
//
// Hard invariant: open-url and every handoff_url stay strictly http(s). A custom scheme is never accepted here and
// never sent to open-url. Audit and logs keep host-only detail on the server.
import { api, ApiError, enc, errorText } from "./api";

export type PreviewHandoffReason = "custom_scheme" | "app_link" | "sso_device_binding";

/** Matches netaddr.MaxURLLength on the server. */
export const MAX_HANDOFF_URL_LENGTH = 8192;
const FORBIDDEN_URL_CHAR = /[\u0000- \u007f\\]/;

export interface BlockedHandoffFields {
  eligible: boolean;
  reason?: PreviewHandoffReason;
  url?: string;
  host?: string;
}

export interface PageHandoff {
  reason: "app_link" | "sso_device_binding";
  url: string;
  host: string;
}

export interface HandoffOpenResult {
  ok: boolean;
  code?: string;
  error?: string;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function normalizeHost(host: string): string {
  return host.trim().toLowerCase().replace(/\.$/, "");
}

/**
 * Strict client-side http(s) validation for a handoff URL. Rejects every custom or dangerous scheme, userinfo,
 * control characters, backslashes and URLs longer than netaddr.MaxURLLength. Returns the original validated URL.
 */
export function safeHandoffHTTPURL(raw: unknown): string | null {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_HANDOFF_URL_LENGTH) return null;
  if (FORBIDDEN_URL_CHAR.test(raw)) return null;
  if (!/^https?:\/\//i.test(raw)) return null;
  const sep = raw.indexOf("://");
  const authority = raw.slice(sep + 3).split(/[/?#]/, 1)[0] ?? "";
  if (!authority || authority.includes("@")) return null;
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return null;
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") return null;
  if (url.username || url.password) return null;
  if (!url.hostname) return null;
  return raw;
}

/** Parses the additive handoff fields of a `blocked` event; fail closed unless the URL is a valid http(s) origin. */
export function parseBlockedHandoffMessage(raw: unknown): BlockedHandoffFields {
  if (!isRecord(raw)) return { eligible: false };
  const reason: PreviewHandoffReason | undefined =
    raw.handoff_reason === "custom_scheme"
      ? "custom_scheme"
      : raw.handoff_reason === "app_link" || raw.handoff_reason === "sso_device_binding"
        ? raw.handoff_reason
        : undefined;
  const url = raw.handoff_eligible === true && reason === "custom_scheme" ? safeHandoffHTTPURL(raw.handoff_url) : null;
  if (!url) return reason ? { eligible: false, reason } : { eligible: false };
  const host = typeof raw.handoff_host === "string" && raw.handoff_host.trim() ? normalizeHost(raw.handoff_host) : undefined;
  return { eligible: true, reason, url, ...(host ? { host } : {}) };
}

/** Parses the additive non-blocking handoff metadata of a `page` event; returns null when absent or invalid. */
export function parsePageHandoffMessage(raw: unknown): PageHandoff | null {
  if (!isRecord(raw)) return null;
  const reason = raw.handoff_reason === "app_link" || raw.handoff_reason === "sso_device_binding" ? raw.handoff_reason : null;
  if (!reason) return null;
  const url = safeHandoffHTTPURL(raw.handoff_url);
  if (!url) return null;
  const host = typeof raw.handoff_host === "string" ? normalizeHost(raw.handoff_host) : "";
  if (!host) return null;
  let parsedHost = "";
  try {
    parsedHost = normalizeHost(new URL(url).hostname);
  } catch {
    return null;
  }
  if (!parsedHost || host !== parsedHost) return null;
  return { reason, url, host };
}

/** Stable identity for a handoff banner so repeated page events for the same URL/host do not resurrect a dismissal. */
export function handoffIdentityKey(handoff: { reason: PreviewHandoffReason; url: string; host?: string }): string {
  let normalizedURL = handoff.url;
  let urlHost = "";
  try {
    const parsed = new URL(handoff.url);
    normalizedURL = parsed.href;
    urlHost = normalizeHost(parsed.hostname);
  } catch {
    // Keep the raw URL as a stable key; invalid URLs never produce a handoff banner.
  }
  const host = normalizeHost(handoff.host ?? "") || urlHost;
  return `${handoff.reason}|${host}|${normalizedURL}`;
}

/**
 * Whether the target machine supports POST /open-url. Machine JSON carries the node's capability list in newer
 * envelopes; older hubs only project `preview_url` (preview_url_v1), which ships with the same node generation as
 * open_url_v1. An explicit capabilities list is authoritative; otherwise preview_url is the compatible fallback.
 */
export function machineSupportsOpenURL(machine: unknown): boolean {
  if (!isRecord(machine)) return false;
  if (Array.isArray(machine.capabilities)) return machine.capabilities.includes("open_url_v1");
  return machine.preview_url === true;
}

/** Client-chosen request id; the node dedupes repeated ids for a short TTL and requires 8 to 128 characters. */
export function newHandoffRequestID(): string {
  const bytes = new Uint8Array(12);
  const cryptoObj = globalThis.crypto;
  if (cryptoObj && typeof cryptoObj.getRandomValues === "function") cryptoObj.getRandomValues(bytes);
  else for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256);
  return `handoff_${Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("")}`;
}

/**
 * Opens a validated http(s) handoff URL in the target computer's real browser with a fresh request_id per call.
 * Never sends a custom or dangerous scheme: an invalid URL fails before any request is made. Only an already
 * authorized private-network preview (`allowPrivate === true`) forwards `allow_private_network: true`; otherwise
 * the field is omitted and the hub stays fail-closed.
 */
export async function openHandoffInBrowser(machineId: string, rawURL: string, allowPrivate = false): Promise<HandoffOpenResult> {
  const url = safeHandoffHTTPURL(rawURL);
  if (!url || !machineId) return { ok: false, code: "invalid_url", error: "handoff URL must be http(s)" };
  const request_id = newHandoffRequestID();
  try {
    const reply = await api<{ opened?: boolean }>(`/machines/${enc(machineId)}/open-url`, {
      method: "POST",
      json: { url, request_id, ...(allowPrivate === true ? { allow_private_network: true } : {}) },
    });
    if (reply?.opened === false) return { ok: false, code: "open_failed", error: "open-url was not accepted" };
    return { ok: true };
  } catch (error) {
    return {
      ok: false,
      ...(error instanceof ApiError && error.code ? { code: error.code } : {}),
      error: errorText(error),
    };
  }
}
