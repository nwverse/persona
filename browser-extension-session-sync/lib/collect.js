// Collection and quota rules for one site's storage state. Cookie values and localStorage values are
// kept in memory only long enough to build the request payload; nothing in this module formats or
// returns them for display, and every error is a bare code without any value.

import { siteOfDomain, siteFromUrl, deriveSite } from "./site.js";

export const LIMITS = Object.freeze({
  maxBodyBytes: 8 * 1024 * 1024,
  maxOrigins: 20,
  maxLocalStorageKeys: 500,
  maxLocalStorageOriginBytes: 1024 * 1024,
  maxCookies: 20000,
  maxCookieValueBytes: 8192,
  maxLocalStorageScan: 501,
});

const encoder = new TextEncoder();

export function utf8ByteLength(value) {
  return encoder.encode(String(value)).length;
}

export function mapSameSite(value) {
  switch (String(value ?? "").toLowerCase()) {
    case "strict":
      return "Strict";
    case "lax":
      return "Lax";
    case "none":
    case "no_restriction":
      return "None";
    default:
      return "";
  }
}

// toWireCookie converts one chrome.cookies.Cookie into the Hub's BrowserCookie wire shape. Expired,
// malformed and out-of-site cookies are skipped; an oversized in-scope cookie value fails closed
// because the Hub would reject the whole payload.
export function toWireCookie(cookie, { site, nowSeconds }) {
  if (!cookie || typeof cookie !== "object") return { ok: false, reason: "invalid" };
  const name = typeof cookie.name === "string" ? cookie.name : "";
  if (!name) return { ok: false, reason: "invalid" };
  const value = typeof cookie.value === "string" ? cookie.value : "";
  const domain = typeof cookie.domain === "string" ? cookie.domain.toLowerCase() : "";
  if (!domain) return { ok: false, reason: "invalid" };
  if (siteOfDomain(domain) !== site) return { ok: false, reason: "outside_site" };
  if (site === "::1") return { ok: false, reason: "unsupported_ipv6" };
  let expires = 0;
  if (cookie.session !== true) {
    const raw = Number(cookie.expirationDate);
    if (Number.isFinite(raw) && raw > 0) expires = raw;
  }
  if (expires > 0 && expires < nowSeconds) return { ok: false, reason: "expired" };
  if (utf8ByteLength(value) > LIMITS.maxCookieValueBytes) return { ok: false, reason: "quota_cookie_value" };
  const path = typeof cookie.path === "string" && cookie.path.startsWith("/") ? cookie.path : "/";
  return {
    ok: true,
    cookie: {
      name,
      value,
      domain,
      path,
      expires,
      secure: cookie.secure === true,
      http_only: cookie.httpOnly === true,
      same_site: mapSameSite(cookie.sameSite),
      host_only: cookie.hostOnly === true,
    },
  };
}

export function collectWireCookies(chromeCookies, { site, nowSeconds }) {
  if (!Array.isArray(chromeCookies)) return { ok: false, error: "cookies_unavailable" };
  const cookies = [];
  let skipped = 0;
  for (const raw of chromeCookies) {
    const converted = toWireCookie(raw, { site, nowSeconds });
    if (!converted.ok) {
      if (converted.reason === "quota_cookie_value") return { ok: false, error: "quota_cookie_value" };
      skipped += 1;
      continue;
    }
    cookies.push(converted.cookie);
    if (cookies.length > LIMITS.maxCookies) return { ok: false, error: "quota_cookies" };
  }
  return { ok: true, cookies, skipped };
}

export function sanitizeLocalStorageEntries(entries) {
  if (!Array.isArray(entries)) return { ok: false, error: "local_storage_unavailable" };
  if (entries.length > LIMITS.maxLocalStorageKeys) return { ok: false, error: "quota_local_storage_keys" };
  const items = [];
  let bytes = 0;
  for (const entry of entries) {
    if (!entry || typeof entry.name !== "string" || typeof entry.value !== "string") {
      return { ok: false, error: "local_storage_unavailable" };
    }
    bytes += utf8ByteLength(entry.name) + utf8ByteLength(entry.value);
    if (bytes > LIMITS.maxLocalStorageOriginBytes) return { ok: false, error: "quota_local_storage_bytes" };
    items.push({ name: entry.name, value: entry.value });
  }
  return { ok: true, items };
}

// buildStorageStatePayload assembles the Playwright-compatible payload accepted by
// POST /api/v1/machines/{mid}/browser/profiles/{profile}/storage-state and checks every client-side
// quota before any network request is made.
export function buildStorageStatePayload({ site, origin, cookies, localStorageItems }) {
  const derivedSite = deriveSite(site);
  if (!derivedSite.ok || derivedSite.site !== site) return { ok: false, error: "invalid_site" };
  const derivedOrigin = siteFromUrl(origin);
  if (!derivedOrigin.ok || derivedOrigin.site !== site || derivedOrigin.origin !== origin) {
    return { ok: false, error: "invalid_site" };
  }
  const cookieList = Array.isArray(cookies) ? cookies : [];
  const storageItems = Array.isArray(localStorageItems) ? localStorageItems : [];
  if (cookieList.length === 0 && storageItems.length === 0) return { ok: false, error: "no_data" };
  if (cookieList.length > LIMITS.maxCookies) return { ok: false, error: "quota_cookies" };
  if (storageItems.length > LIMITS.maxLocalStorageKeys) return { ok: false, error: "quota_local_storage_keys" };
  let storageBytes = 0;
  for (const item of storageItems) {
    if (!item || typeof item.name !== "string" || typeof item.value !== "string") {
      return { ok: false, error: "local_storage_unavailable" };
    }
    storageBytes += utf8ByteLength(item.name) + utf8ByteLength(item.value);
    if (storageBytes > LIMITS.maxLocalStorageOriginBytes) return { ok: false, error: "quota_local_storage_bytes" };
  }
  const origins = storageItems.length > 0
    ? [{ origin, localStorage: storageItems.map((item) => ({ name: item.name, value: item.value })) }]
    : [];
  if (origins.length > LIMITS.maxOrigins) return { ok: false, error: "quota_origins" };
  const payload = {
    sites: [site],
    cookies: cookieList.map((cookie) => ({ ...cookie })),
    origins,
  };
  if (utf8ByteLength(JSON.stringify(payload)) > LIMITS.maxBodyBytes) return { ok: false, error: "quota_body" };
  return { ok: true, payload, summary: summarizePayload(payload) };
}

// summarizePayload is the only projection of a payload that may reach the UI: site names, origins and
// counts. Cookie names, cookie values, localStorage keys and localStorage values are never included.
export function summarizePayload(payload) {
  const origins = Array.isArray(payload?.origins) ? payload.origins : [];
  const cookieCount = Array.isArray(payload?.cookies) ? payload.cookies.length : 0;
  let localStorageKeyCount = 0;
  for (const entry of origins) {
    if (Array.isArray(entry?.localStorage)) localStorageKeyCount += entry.localStorage.length;
  }
  return {
    sites: Array.isArray(payload?.sites) ? payload.sites.filter((site) => typeof site === "string") : [],
    origins: origins.map((entry) => (typeof entry?.origin === "string" ? entry.origin : "")).filter(Boolean),
    originCount: origins.length,
    cookieCount,
    localStorageKeyCount,
  };
}

// collectLocalStorageInPage is injected into the active tab with chrome.scripting.executeScript. It
// must stay self-contained (no references to module scope) and stops after one entry past the key
// limit so an oversized page fails the quota check instead of flooding the popup.
export function collectLocalStorageInPage() {
  const origin = String(globalThis.location?.origin ?? "");
  try {
    const storage = globalThis.localStorage;
    if (!storage) return { ok: false, origin, items: [] };
    const total = storage.length;
    const count = Math.min(total, 501);
    const items = [];
    for (let i = 0; i < count; i++) {
      const name = storage.key(i);
      if (name === null) continue;
      const value = storage.getItem(name);
      items.push({ name: String(name), value: value === null ? "" : String(value) });
    }
    return { ok: true, origin, items };
  } catch {
    return { ok: false, origin, items: [] };
  }
}
