// Hub HTTP client for own-device browser session sync. Every call uses the full device credential
// issued by Browser QR sign-in (the same kind of credential the Hub accepts through byOwnDevice) and
// the profile-scoped routes landed in PR #52466:
//   POST   /api/v1/machines/{mid}/browser/profiles/{profile}/storage-state
//   DELETE /api/v1/machines/{mid}/browser/profiles/{profile}/cookies?site=...&include_storage=1
// Errors are reduced to a stable kind and HTTP status. Response bodies, cookie values, localStorage
// values and tokens are never included in an error, and nothing here logs.

import { deriveSite } from "./site.js";

export const EXTENSION_CLIENT_HEADER = "browser-extension/1";
export const REQUEST_TIMEOUT_MS = 15_000;
export const DATA_REQUEST_TIMEOUT_MS = 135_000;
export const REMOTE_PROFILES = Object.freeze(["remote_strict", "remote_private_allowed"]);
export const STORAGE_STATE_CAPABILITY = "remote_browser_storage_state_v1";

export class HubRequestError extends Error {
  constructor(kind, { status = 0, state = "" } = {}) {
    super(kind);
    this.name = "HubRequestError";
    this.kind = kind;
    this.status = status;
    this.state = state;
  }
}

export function normalizeHubUrl(raw) {
  const input = String(raw ?? "").trim();
  if (!input) return "";
  let parsed;
  try {
    parsed = new URL(input);
  } catch {
    return "";
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return "";
  if (!parsed.host || parsed.username || parsed.password) return "";
  const pathname = parsed.pathname.replace(/\/+$/, "");
  return `${parsed.origin}${pathname}`;
}

// hubPermissionOrigins returns the match pattern for the Persona server origin itself. Extension
// pages fetch the Hub API cross-origin, so the popup requests and verifies this host permission on
// the explicit sign-in click before any Hub call. Match patterns ignore ports, so one pattern covers
// every port of that host.
export function hubPermissionOrigins(hubUrl) {
  const base = normalizeHubUrl(hubUrl);
  if (!base) return [];
  let parsed;
  try {
    parsed = new URL(base);
  } catch {
    return [];
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return [];
  const host = parsed.hostname.toLowerCase();
  if (!host) return [];
  return [`${parsed.protocol}//${host}/*`];
}

function requireHubBase(hubUrl) {
  const base = normalizeHubUrl(hubUrl);
  if (!base) throw new HubRequestError("invalid_host");
  return base;
}

export function deviceHeaders(token) {
  if (typeof token !== "string" || !token) throw new HubRequestError("auth");
  return {
    Authorization: `Bearer ${token}`,
    "X-Persona-Client": EXTENSION_CLIENT_HEADER,
    "X-Persona-Client-Protocol": "3",
    "X-Persona-Min-Hub-Protocol": "1",
    "Accept-Language": "en",
  };
}

function isRouteId(value) {
  return typeof value === "string" && value.length > 0 && value.length <= 512 && value !== "." && value !== ".." && !/[\s/\\]/.test(value);
}

function requireRouteId(value, kind) {
  if (!isRouteId(value)) throw new HubRequestError(kind);
  return value;
}

export function classifyHttpError(status, data) {
  const message = typeof data?.error === "string" ? data.error.toLowerCase() : "";
  const state = typeof data?.state === "string" ? data.state : "";
  if (status === 401) return new HubRequestError("auth", { status });
  if (status === 403) return new HubRequestError("forbidden", { status });
  if (status === 404) return new HubRequestError("not_found", { status });
  if (status === 413) return new HubRequestError("quota", { status });
  if (status === 400) {
    if (message.includes("at most") || message.includes("exceed") || message.includes("oversized") || message.includes("larger than")) {
      return new HubRequestError("quota", { status });
    }
    if (message.includes("no cookies or localstorage")) return new HubRequestError("no_data", { status });
    if (
      message.includes("invalid site") ||
      message.includes("invalid origin") ||
      message.includes("outside the declared sites") ||
      message.includes("public suffix") ||
      message.includes("http origins must be explicit loopback")
    ) {
      return new HubRequestError("invalid_site", { status });
    }
    return new HubRequestError("invalid_request", { status });
  }
  if (status === 409) {
    if (message.includes("manage browser storage")) return new HubRequestError("capability_missing", { status, state });
    if (message.includes("too old to manage cookies")) return new HubRequestError("cookies_capability_missing", { status, state });
    if (message.includes("offline")) return new HubRequestError("offline", { status, state });
    if (message.includes("signed in to yourself")) return new HubRequestError("forbidden", { status, state });
    return new HubRequestError("conflict", { status, state });
  }
  return new HubRequestError(status >= 500 ? "unexpected" : "conflict", { status, state });
}

async function fetchJson(url, { method = "GET", headers = {}, body, timeoutMs = REQUEST_TIMEOUT_MS, fetchFn = fetch } = {}) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    let response;
    try {
      response = await fetchFn(url, {
        method,
        headers: {
          ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
          ...headers,
        },
        body: body !== undefined ? JSON.stringify(body) : undefined,
        cache: "no-store",
        credentials: "omit",
        redirect: "error",
        signal: controller.signal,
      });
    } catch {
      throw new HubRequestError("network");
    }
    let text = "";
    try {
      text = await response.text();
    } catch {
      text = "";
    }
    let data = null;
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = null;
      }
    }
    if (!response.ok) throw classifyHttpError(response.status, data);
    if (!data || typeof data !== "object" || Array.isArray(data)) {
      throw new HubRequestError("unexpected", { status: response.status });
    }
    return data;
  } finally {
    clearTimeout(timer);
  }
}

function requireString(value, kind = "unexpected") {
  if (typeof value !== "string" || !value) throw new HubRequestError(kind);
  return value;
}

function countOrZero(value) {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? Math.trunc(value) : 0;
}

export async function startBrowserLogin(hubUrl, { name = "Persona Browser Session Sync", replaces = "" } = {}, { fetchFn = fetch } = {}) {
  const base = requireHubBase(hubUrl);
  const payload = { name: String(name).trim().slice(0, 80) || "Persona Browser Session Sync" };
  if (replaces) payload.replaces = String(replaces).slice(0, 64);
  const data = await fetchJson(`${base}/api/v1/auth/browser-login/start`, { method: "POST", body: payload, fetchFn });
  return {
    id: requireString(data.id),
    secret: requireString(data.secret),
    qr: data.qr && typeof data.qr === "object" ? data.qr : null,
    url: typeof data.url === "string" ? data.url : "",
    expiresAt: typeof data.expires_at === "string" ? data.expires_at : "",
  };
}

export async function pollBrowserLogin(hubUrl, { id, secret }, { fetchFn = fetch } = {}) {
  const base = requireHubBase(hubUrl);
  if (!id || !secret) throw new HubRequestError("unexpected");
  const data = await fetchJson(`${base}/api/v1/auth/browser-login/poll`, { method: "POST", body: { id, secret }, fetchFn });
  const state = requireString(data.state);
  if (state === "approved") {
    return { state, token: requireString(data.token), id: requireString(data.id), replaced: typeof data.replaced === "string" ? data.replaced : "" };
  }
  return { state };
}

export async function confirmBrowserLogin(hubUrl, { id, secret, number }, { fetchFn = fetch } = {}) {
  const base = requireHubBase(hubUrl);
  if (!id || !secret || !/^[0-9]{2}$/.test(String(number ?? ""))) throw new HubRequestError("invalid_request");
  const data = await fetchJson(`${base}/api/v1/auth/browser-login/confirm`, {
    method: "POST",
    body: { id, secret, number: String(number) },
    fetchFn,
  });
  const state = requireString(data.state);
  if (state !== "approved") return { state };
  return { state, token: requireString(data.token), id: requireString(data.id), replaced: typeof data.replaced === "string" ? data.replaced : "" };
}

export async function revokeDeviceCredential(hubUrl, token, deviceId, { fetchFn = fetch } = {}) {
  const base = normalizeHubUrl(hubUrl);
  if (!base || !token || !deviceId) return { ok: true };
  try {
    await fetchJson(`${base}/api/v1/auth/tokens/${encodeURIComponent(deviceId)}`, {
      method: "DELETE",
      headers: deviceHeaders(token),
      fetchFn,
    });
    return { ok: true };
  } catch (error) {
    if (error instanceof HubRequestError && (error.status === 401 || error.status === 404)) return { ok: true };
    return { ok: false };
  }
}

export async function listMachines({ hubUrl, token }, { fetchFn = fetch } = {}) {
  const base = requireHubBase(hubUrl);
  const data = await fetchJson(`${base}/api/v1/machines`, { headers: deviceHeaders(token), fetchFn });
  if (!Array.isArray(data.machines)) throw new HubRequestError("unexpected");
  const machines = [];
  for (const row of data.machines) {
    if (!row || typeof row.id !== "string" || !row.id) continue;
    machines.push({
      id: row.id,
      name: typeof row.name === "string" && row.name ? row.name : row.id,
      online: row.online === true,
    });
  }
  return machines;
}

function requireRemoteProfile(profile) {
  if (!REMOTE_PROFILES.includes(profile)) throw new HubRequestError("invalid_profile");
  return profile;
}

export function storageStateUrl(hubUrl, machineId, profile) {
  const base = requireHubBase(hubUrl);
  requireRouteId(machineId, "invalid_request");
  requireRemoteProfile(profile);
  return `${base}/api/v1/machines/${encodeURIComponent(machineId)}/browser/profiles/${encodeURIComponent(profile)}/storage-state`;
}

export function revokeCookiesUrl(hubUrl, machineId, profile, site) {
  const base = requireHubBase(hubUrl);
  requireRouteId(machineId, "invalid_request");
  requireRemoteProfile(profile);
  const derived = deriveSite(site);
  if (!derived.ok || derived.site !== site) throw new HubRequestError("invalid_site");
  const query = `site=${encodeURIComponent(site)}&include_storage=1`;
  return `${base}/api/v1/machines/${encodeURIComponent(machineId)}/browser/profiles/${encodeURIComponent(profile)}/cookies?${query}`;
}

export async function pushStorageState({ hubUrl, token, machineId, profile, payload }, { fetchFn = fetch } = {}) {
  if (!payload || typeof payload !== "object" || !Array.isArray(payload.sites) || payload.sites.length === 0) {
    throw new HubRequestError("invalid_request");
  }
  const url = storageStateUrl(hubUrl, machineId, profile);
  const data = await fetchJson(url, {
    method: "POST",
    headers: deviceHeaders(token),
    body: payload,
    timeoutMs: DATA_REQUEST_TIMEOUT_MS,
    fetchFn,
  });
  for (const field of ["imported_cookies", "imported_origins", "imported_storage_keys"]) {
    if (typeof data[field] !== "number" || !Number.isFinite(data[field]) || data[field] < 0) {
      throw new HubRequestError("unexpected");
    }
  }
  const sites = Array.isArray(data.sites)
    ? data.sites
      .filter((row) => row && typeof row.domain === "string" && row.domain)
      .map((row) => ({ domain: row.domain, count: countOrZero(row.count) }))
    : [];
  return {
    importedCookies: Math.trunc(data.imported_cookies),
    importedOrigins: Math.trunc(data.imported_origins),
    importedStorageKeys: Math.trunc(data.imported_storage_keys),
    sites,
  };
}

export async function revokeSite({ hubUrl, token, machineId, profile, site }, { fetchFn = fetch } = {}) {
  const url = revokeCookiesUrl(hubUrl, machineId, profile, site);
  const data = await fetchJson(url, {
    method: "DELETE",
    headers: deviceHeaders(token),
    timeoutMs: DATA_REQUEST_TIMEOUT_MS,
    fetchFn,
  });
  return {
    removed: countOrZero(data.removed),
    clearedOrigins: countOrZero(data.cleared_origins),
    skipped: countOrZero(data.skipped),
  };
}
