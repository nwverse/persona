import test from "node:test";
import assert from "node:assert/strict";
import {
  LIMITS,
  buildStorageStatePayload,
  collectLocalStorageInPage,
  collectWireCookies,
  mapSameSite,
  sanitizeLocalStorageEntries,
  summarizePayload,
  toWireCookie,
  utf8ByteLength,
} from "../lib/collect.js";

const NOW = 1_800_000_000;

function chromeCookie(overrides = {}) {
  return {
    name: "sid",
    value: "cookie-secret-value",
    domain: ".example.com",
    path: "/",
    expirationDate: NOW + 3600,
    session: false,
    secure: true,
    httpOnly: true,
    sameSite: "lax",
    hostOnly: false,
    ...overrides,
  };
}

test("toWireCookie maps chrome cookie fields to the Hub BrowserCookie wire shape", () => {
  const result = toWireCookie(chromeCookie(), { site: "example.com", nowSeconds: NOW });
  assert.deepEqual(result, {
    ok: true,
    cookie: {
      name: "sid",
      value: "cookie-secret-value",
      domain: ".example.com",
      path: "/",
      expires: NOW + 3600,
      secure: true,
      http_only: true,
      same_site: "Lax",
      host_only: false,
    },
  });
  const hostOnly = toWireCookie(chromeCookie({ domain: "www.example.com", hostOnly: true, path: "", sameSite: "no_restriction", httpOnly: false }), { site: "example.com", nowSeconds: NOW });
  assert.equal(hostOnly.cookie.host_only, true);
  assert.equal(hostOnly.cookie.path, "/");
  assert.equal(hostOnly.cookie.same_site, "None");
  assert.equal(hostOnly.cookie.http_only, false);
  const session = toWireCookie(chromeCookie({ session: true, expirationDate: undefined }), { site: "example.com", nowSeconds: NOW });
  assert.equal(session.cookie.expires, 0);
  assert.equal(mapSameSite("strict"), "Strict");
  assert.equal(mapSameSite("unspecified"), "");
  assert.equal(mapSameSite(undefined), "");
});

test("toWireCookie skips expired, malformed and out-of-site cookies and fails closed on oversized values", () => {
  assert.deepEqual(toWireCookie(chromeCookie({ expirationDate: NOW - 1 }), { site: "example.com", nowSeconds: NOW }), { ok: false, reason: "expired" });
  assert.deepEqual(toWireCookie(chromeCookie({ name: "" }), { site: "example.com", nowSeconds: NOW }), { ok: false, reason: "invalid" });
  assert.deepEqual(toWireCookie(chromeCookie({ domain: ".other.example" }), { site: "example.com", nowSeconds: NOW }), { ok: false, reason: "outside_site" });
  assert.deepEqual(toWireCookie(chromeCookie({ domain: "localhost" }), { site: "localhost", nowSeconds: NOW }).ok, true);
  assert.deepEqual(toWireCookie(chromeCookie({ domain: "::1" }), { site: "::1", nowSeconds: NOW }), { ok: false, reason: "unsupported_ipv6" });
  const oversized = toWireCookie(chromeCookie({ value: "x".repeat(LIMITS.maxCookieValueBytes + 1) }), { site: "example.com", nowSeconds: NOW });
  assert.deepEqual(oversized, { ok: false, reason: "quota_cookie_value" });
  const atLimit = toWireCookie(chromeCookie({ value: "x".repeat(LIMITS.maxCookieValueBytes) }), { site: "example.com", nowSeconds: NOW });
  assert.equal(atLimit.ok, true);
});

test("collectWireCookies counts skipped cookies and enforces the cookie count limit", () => {
  const result = collectWireCookies([
    chromeCookie(),
    chromeCookie({ name: "old", expirationDate: NOW - 10 }),
    chromeCookie({ domain: ".elsewhere.example" }),
  ], { site: "example.com", nowSeconds: NOW });
  assert.equal(result.ok, true);
  assert.equal(result.cookies.length, 1);
  assert.equal(result.skipped, 2);
  assert.equal(collectWireCookies(null, { site: "example.com", nowSeconds: NOW }).ok, false);
  const many = Array.from({ length: LIMITS.maxCookies + 1 }, (_, index) => chromeCookie({ name: `c${index}` }));
  assert.deepEqual(collectWireCookies(many, { site: "example.com", nowSeconds: NOW }), { ok: false, error: "quota_cookies" });
});

test("sanitizeLocalStorageEntries enforces key and byte quotas fail-closed", () => {
  const ok = sanitizeLocalStorageEntries([{ name: "token", value: "local-secret" }]);
  assert.deepEqual(ok, { ok: true, items: [{ name: "token", value: "local-secret" }] });
  const tooMany = Array.from({ length: LIMITS.maxLocalStorageKeys + 1 }, (_, index) => ({ name: `k${index}`, value: "v" }));
  assert.deepEqual(sanitizeLocalStorageEntries(tooMany), { ok: false, error: "quota_local_storage_keys" });
  const tooBig = [{ name: "big", value: "x".repeat(LIMITS.maxLocalStorageOriginBytes) }];
  assert.deepEqual(sanitizeLocalStorageEntries(tooBig), { ok: false, error: "quota_local_storage_bytes" });
  assert.deepEqual(sanitizeLocalStorageEntries([{ name: 1, value: "v" }]), { ok: false, error: "local_storage_unavailable" });
  assert.deepEqual(sanitizeLocalStorageEntries(null), { ok: false, error: "local_storage_unavailable" });
});

test("buildStorageStatePayload builds the exact PR #52466 body and validates site and origin", () => {
  const cookies = [toWireCookie(chromeCookie(), { site: "example.com", nowSeconds: NOW }).cookie];
  const built = buildStorageStatePayload({
    site: "example.com",
    origin: "https://www.example.com",
    cookies,
    localStorageItems: [{ name: "session", value: "local-secret" }],
  });
  assert.equal(built.ok, true);
  assert.deepEqual(built.payload, {
    sites: ["example.com"],
    cookies,
    origins: [{ origin: "https://www.example.com", localStorage: [{ name: "session", value: "local-secret" }] }],
  });
  const cookiesOnly = buildStorageStatePayload({
    site: "example.com",
    origin: "https://www.example.com",
    cookies,
    localStorageItems: [],
  });
  assert.deepEqual(cookiesOnly.payload.origins, []);
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "https://www.example.com", cookies: [], localStorageItems: [] }), { ok: false, error: "no_data" });
  assert.deepEqual(buildStorageStatePayload({ site: "co.uk", origin: "https://co.uk", cookies, localStorageItems: [] }), { ok: false, error: "invalid_site" });
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "https://other.example", cookies, localStorageItems: [] }), { ok: false, error: "invalid_site" });
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "http://www.example.com", cookies, localStorageItems: [] }), { ok: false, error: "invalid_site" });
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "https://www.example.com/", cookies, localStorageItems: [] }), { ok: false, error: "invalid_site" });
  const loopback = buildStorageStatePayload({
    site: "localhost",
    origin: "http://localhost:3000",
    cookies: [],
    localStorageItems: [{ name: "a", value: "b" }],
  });
  assert.equal(loopback.ok, true);
  assert.deepEqual(loopback.payload.sites, ["localhost"]);
  assert.deepEqual(loopback.payload.origins, [{ origin: "http://localhost:3000", localStorage: [{ name: "a", value: "b" }] }]);
});

test("buildStorageStatePayload fails closed on every quota", () => {
  const cookies = [toWireCookie(chromeCookie(), { site: "example.com", nowSeconds: NOW }).cookie];
  const tooManyKeys = Array.from({ length: LIMITS.maxLocalStorageKeys + 1 }, (_, index) => ({ name: `k${index}`, value: "v" }));
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "https://example.com", cookies, localStorageItems: tooManyKeys }), { ok: false, error: "quota_local_storage_keys" });
  const bigValue = "x".repeat(3072);
  const tooBig = Array.from({ length: 400 }, (_, index) => ({ name: `k${index}`, value: bigValue }));
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "https://example.com", cookies, localStorageItems: tooBig }), { ok: false, error: "quota_local_storage_bytes" });
  const manyCookies = Array.from({ length: 1100 }, (_, index) => ({ ...cookies[0], name: `c${index}`, value: "y".repeat(8192) }));
  assert.deepEqual(buildStorageStatePayload({ site: "example.com", origin: "https://example.com", cookies: manyCookies, localStorageItems: [] }), { ok: false, error: "quota_body" });
});

test("summarizePayload exposes only sites, origins and counts and never any value or name", () => {
  const cookies = [toWireCookie(chromeCookie({ name: "cookie-name-secret", value: "cookie-value-secret" }), { site: "example.com", nowSeconds: NOW }).cookie];
  const built = buildStorageStatePayload({
    site: "example.com",
    origin: "https://www.example.com",
    cookies,
    localStorageItems: [{ name: "storage-key-secret", value: "storage-value-secret" }],
  });
  const summary = summarizePayload(built.payload);
  assert.deepEqual(summary, {
    sites: ["example.com"],
    origins: ["https://www.example.com"],
    originCount: 1,
    cookieCount: 1,
    localStorageKeyCount: 1,
  });
  const rendered = JSON.stringify(summary);
  for (const secret of ["cookie-name-secret", "cookie-value-secret", "storage-key-secret", "storage-value-secret"]) {
    assert.equal(rendered.includes(secret), false, secret);
  }
});

test("collectLocalStorageInPage reads the page origin and stops one entry past the key limit", () => {
  const originalWindow = globalThis.window;
  const originalLocation = globalThis.location;
  const originalStorage = globalThis.localStorage;
  try {
    const entries = new Map([["alpha", "beta"], ["empty", ""]]);
    globalThis.window = globalThis;
    globalThis.location = { origin: "https://www.example.com" };
    globalThis.localStorage = {
      get length() { return entries.size; },
      key(index) { return Array.from(entries.keys())[index] ?? null; },
      getItem(key) { return entries.has(key) ? entries.get(key) : null; },
    };
    const result = collectLocalStorageInPage();
    assert.deepEqual(result, {
      ok: true,
      origin: "https://www.example.com",
      items: [{ name: "alpha", value: "beta" }, { name: "empty", value: "" }],
    });
    const many = new Map(Array.from({ length: 900 }, (_, index) => [`k${index}`, "v"]));
    globalThis.localStorage = {
      get length() { return many.size; },
      key(index) { return Array.from(many.keys())[index] ?? null; },
      getItem(key) { return many.has(key) ? many.get(key) : null; },
    };
    assert.equal(collectLocalStorageInPage().items.length, LIMITS.maxLocalStorageScan);
    globalThis.localStorage = {
      get length() { throw new Error("blocked"); },
    };
    assert.equal(collectLocalStorageInPage().ok, false);
  } finally {
    if (originalWindow === undefined) delete globalThis.window; else globalThis.window = originalWindow;
    if (originalLocation === undefined) delete globalThis.location; else globalThis.location = originalLocation;
    if (originalStorage === undefined) delete globalThis.localStorage; else globalThis.localStorage = originalStorage;
  }
  assert.equal(utf8ByteLength("\u00e9"), 2);
});
