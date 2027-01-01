import test from "node:test";
import assert from "node:assert/strict";
import {
  checkHubPermission,
  clearPairing,
  ensureHubPermission,
  ensureSitePermission,
  loadMachines,
  pushSite,
  readLocalStorage,
  readPairing,
  reviewSite,
  revokeSite,
  savePairing,
  siteSessionForUrl,
  verifyGrantedOrigins,
} from "../lib/flow.js";
import { permissionCovers } from "../lib/site.js";

const HUB = "https://persona.example.com";
const TOKEN = "device-token-secret-value";
const NOW = 1_800_000_000;
const CAPABILITY_MISSING_MESSAGE = "Persona on this computer is too old to manage browser storage in the remote browser. Redeploy it";

function fakePermissions({ granted = [], requestResult = true, grantOnRequest = true, getAllOrigins = null } = {}) {
  const state = { origins: [...granted], requests: [], containsCalls: [] };
  return {
    state,
    contains: async ({ origins }) => {
      state.containsCalls.push(origins);
      return permissionCovers(state.origins, origins);
    },
    request: async ({ origins }) => {
      state.requests.push(origins);
      if (requestResult && grantOnRequest) state.origins.push(...origins);
      return requestResult;
    },
    getAll: async () => ({ permissions: [], origins: getAllOrigins === null ? [...state.origins] : [...getAllOrigins] }),
  };
}

function fakeCookies(cookies) {
  const calls = [];
  return {
    calls,
    api: {
      getAll: async (filter) => {
        calls.push(filter);
        if (cookies instanceof Error) throw cookies;
        return typeof cookies === "function" ? cookies(filter) : cookies;
      },
    },
  };
}

function fakeScripting(result) {
  const calls = [];
  return {
    calls,
    api: {
      executeScript: async (details) => {
        calls.push(details);
        if (result instanceof Error) throw result;
        return [{ frameId: 0, result: typeof result === "function" ? result(details) : result }];
      },
    },
  };
}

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

function jsonResponse(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

function captureFetch(reply) {
  const calls = [];
  const fetchFn = async (url, init) => {
    calls.push({ url, init });
    return typeof reply === "function" ? reply(url, init, calls.length) : reply;
  };
  return { calls, fetchFn };
}

test("siteSessionForUrl accepts HTTPS sites and loopback pages and refuses everything else", () => {
  assert.deepEqual(siteSessionForUrl("https://www.example.com/inbox"), {
    ok: true,
    site: "example.com",
    origin: "https://www.example.com",
    host: "www.example.com",
    loopback: false,
  });
  assert.deepEqual(siteSessionForUrl("http://localhost:3000/dev"), {
    ok: true,
    site: "localhost",
    origin: "http://localhost:3000",
    host: "localhost",
    loopback: true,
  });
  assert.equal(siteSessionForUrl("http://example.com/").error.kind, "https_required");
  assert.equal(siteSessionForUrl("chrome://extensions").error.kind, "unsupported_scheme");
  assert.equal(siteSessionForUrl("https://co.uk/").error.kind, "public_suffix");
  assert.equal(siteSessionForUrl("https://192.168.1.10/").error.kind, "ip_not_allowed");
});

test("ensureSitePermission requests only the active eTLD+1 and verifies the returned grant", async () => {
  const permissions = fakePermissions({ granted: [] });
  const result = await ensureSitePermission("example.com", { permissions });
  assert.equal(result.ok, true);
  assert.deepEqual(permissions.state.requests, [[
    "https://example.com/*",
    "https://*.example.com/*",
    "http://example.com/*",
    "http://*.example.com/*",
  ]]);
  assert.deepEqual(result.origins, permissions.state.requests[0]);

  const already = fakePermissions({ granted: ["https://*.example.com/*", "http://*.example.com/*"] });
  const reused = await ensureSitePermission("example.com", { permissions: already });
  assert.equal(reused.ok, true);
  assert.deepEqual(already.state.requests, [], "an existing grant does not prompt again");
});

test("ensureSitePermission fails closed when the grant is denied or not persisted", async () => {
  const denied = fakePermissions({ requestResult: false });
  assert.deepEqual(await ensureSitePermission("example.com", { permissions: denied }), {
    ok: false,
    error: { kind: "permission_denied", key: "errorPermissionDenied" },
  });
  const notPersisted = fakePermissions({ requestResult: true, grantOnRequest: false });
  assert.equal((await ensureSitePermission("example.com", { permissions: notPersisted })).error.kind, "permission_denied");
  const missingGetAll = fakePermissions({ requestResult: true, getAllOrigins: [] });
  assert.equal((await ensureSitePermission("example.com", { permissions: missingGetAll })).error.kind, "permission_denied");
  const throwing = {
    contains: async () => { throw new Error("api error"); },
    request: async () => { throw new Error("api error"); },
    getAll: async () => ({ origins: [] }),
  };
  assert.equal((await ensureSitePermission("example.com", { permissions: throwing })).error.kind, "permission_denied");
  assert.equal((await ensureSitePermission("co.uk", { permissions: fakePermissions() })).error.kind, "invalid_site");
});

test("ensureHubPermission requests the Hub origin and verifies the grant before any Hub call", async () => {
  const permissions = fakePermissions({ granted: [] });
  const result = await ensureHubPermission("https://persona.example.com/", { permissions });
  assert.equal(result.ok, true);
  assert.deepEqual(result.origins, ["https://persona.example.com/*"]);
  assert.deepEqual(permissions.state.requests, [["https://persona.example.com/*"]]);

  const already = fakePermissions({ granted: ["https://persona.example.com/*"] });
  const reused = await ensureHubPermission("https://persona.example.com", { permissions: already });
  assert.equal(reused.ok, true);
  assert.deepEqual(already.state.requests, [], "an existing Hub grant does not prompt again");

  const denied = fakePermissions({ requestResult: false });
  assert.deepEqual(await ensureHubPermission("https://persona.example.com", { permissions: denied }), {
    ok: false,
    error: { kind: "hub_permission_denied", key: "errorHubPermissionDenied" },
  });
  const notPersisted = fakePermissions({ requestResult: true, grantOnRequest: false });
  assert.equal((await ensureHubPermission("https://persona.example.com", { permissions: notPersisted })).error.kind, "hub_permission_denied");
  const wrongHost = fakePermissions({ granted: [], getAllOrigins: ["https://other.example/*"] });
  assert.equal((await ensureHubPermission("https://persona.example.com", { permissions: wrongHost })).error.kind, "hub_permission_denied");
  assert.equal((await ensureHubPermission("ftp://persona.example.com", { permissions: fakePermissions() })).error.kind, "invalid_host");
});

test("checkHubPermission fails closed when a Hub grant is missing or revoked", async () => {
  const missing = await checkHubPermission("https://persona.example.com", { permissions: fakePermissions({ granted: [] }) });
  assert.deepEqual(missing, { ok: false, error: { kind: "hub_permission_denied", key: "errorHubPermissionDenied" } });
  const covered = await checkHubPermission("https://persona.example.com", { permissions: fakePermissions({ granted: ["https://*/*"] }) });
  assert.equal(covered.ok, true);
  assert.equal((await checkHubPermission("https://persona.example.com", { permissions: fakePermissions({ granted: ["https://persona.example.com/*"] }) })).ok, true);
  assert.equal((await checkHubPermission("https://persona.example.com", { permissions: fakePermissions({ granted: ["http://persona.example.com/*"] }) })).error.kind, "hub_permission_denied");
});

test("verifyGrantedOrigins requires both contains and a covering getAll result", async () => {
  const origins = ["https://example.com/*", "https://*.example.com/*"];
  assert.equal(await verifyGrantedOrigins(origins, fakePermissions({ granted: ["https://*/*"] })), true);
  assert.equal(await verifyGrantedOrigins(origins, fakePermissions({ granted: ["https://example.com/*"] })), false);
  assert.equal(await verifyGrantedOrigins([], fakePermissions({ granted: ["https://*/*"] })), false);
  const noGetAll = { contains: async () => true };
  assert.equal(await verifyGrantedOrigins(origins, noGetAll), true);
});

test("readLocalStorage verifies the page origin and sanitizes entries", async () => {
  const scripting = fakeScripting({ ok: true, origin: "https://www.example.com", items: [{ name: "k", value: "local-secret-value" }] });
  const result = await readLocalStorage(7, "https://www.example.com", { scripting: scripting.api });
  assert.deepEqual(result, { ok: true, items: [{ name: "k", value: "local-secret-value" }] });
  assert.deepEqual(scripting.calls[0].target, { tabId: 7 });
  assert.equal(typeof scripting.calls[0].func, "function");

  const mismatch = fakeScripting({ ok: true, origin: "https://other.example", items: [{ name: "k", value: "v" }] });
  assert.equal((await readLocalStorage(7, "https://www.example.com", { scripting: mismatch.api })).error.kind, "origin_mismatch");

  const blocked = fakeScripting({ ok: false, origin: "https://www.example.com", items: [] });
  assert.equal((await readLocalStorage(7, "https://www.example.com", { scripting: blocked.api })).error.kind, "local_storage_unavailable");

  const thrown = fakeScripting(new Error("no access"));
  assert.equal((await readLocalStorage(7, "https://www.example.com", { scripting: thrown.api })).error.kind, "local_storage_unavailable");
});

test("reviewSite verifies permission before reading and returns a value-free summary", async () => {
  const denied = fakePermissions({ granted: [] });
  const cookies = fakeCookies([chromeCookie()]);
  const scripting = fakeScripting({ ok: true, origin: "https://www.example.com", items: [{ name: "storage-key-secret", value: "storage-value-secret" }] });
  const blocked = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions: denied,
    cookies: cookies.api,
    scripting: scripting.api,
    nowSeconds: NOW,
  });
  assert.equal(blocked.ok, false);
  assert.equal(blocked.error.kind, "permission_denied");
  assert.equal(cookies.calls.length, 0, "cookies are never read without a verified permission");
  assert.equal(scripting.calls.length, 0, "localStorage is never read without a verified permission");

  const permissions = fakePermissions({ granted: ["https://*.example.com/*", "http://*.example.com/*"] });
  const reviewed = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions,
    cookies: cookies.api,
    scripting: scripting.api,
    nowSeconds: NOW,
  });
  assert.equal(reviewed.ok, true);
  assert.deepEqual(cookies.calls, [{ domain: "example.com" }]);
  assert.equal(reviewed.payload.sites[0], "example.com");
  assert.equal(reviewed.payload.cookies.length, 1);
  assert.equal(reviewed.payload.cookies[0].value, "cookie-secret-value");
  assert.deepEqual(reviewed.payload.origins, [{ origin: "https://www.example.com", localStorage: [{ name: "storage-key-secret", value: "storage-value-secret" }] }]);
  assert.deepEqual(reviewed.summary, {
    sites: ["example.com"],
    origins: ["https://www.example.com"],
    originCount: 1,
    cookieCount: 1,
    localStorageKeyCount: 1,
    skippedCookies: 0,
  });
  const rendered = JSON.stringify(reviewed.summary);
  for (const secret of ["cookie-secret-value", "storage-key-secret", "storage-value-secret", "sid"]) {
    assert.equal(rendered.includes(secret), false, secret);
  }
});

test("reviewSite surfaces origin mismatch, cookie failures and quota failures safely", async () => {
  const permissions = fakePermissions({ granted: ["https://*.example.com/*", "http://*.example.com/*"] });
  const mismatch = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions,
    cookies: fakeCookies([chromeCookie()]).api,
    scripting: fakeScripting({ ok: true, origin: "https://www.example.com.evil.example", items: [{ name: "k", value: "v" }] }).api,
    nowSeconds: NOW,
  });
  assert.equal(mismatch.ok, false);
  assert.equal(mismatch.error.kind, "origin_mismatch");
  assert.equal("payload" in mismatch, false);

  const cookieFailure = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions,
    cookies: fakeCookies(new Error("permission denied")).api,
    scripting: fakeScripting({ ok: true, origin: "https://www.example.com", items: [] }).api,
    nowSeconds: NOW,
  });
  assert.equal(cookieFailure.error.kind, "cookies_unavailable");

  const quota = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions,
    cookies: fakeCookies([chromeCookie()]).api,
    scripting: fakeScripting({ ok: true, origin: "https://www.example.com", items: [{ name: "big", value: "x".repeat(1024 * 1024) }] }).api,
    nowSeconds: NOW,
  });
  assert.equal(quota.ok, false);
  assert.equal(quota.error.kind, "quota_local_storage_bytes");
  assert.equal(quota.error.key, "errorQuota");

  const oversizedCookie = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions,
    cookies: fakeCookies([chromeCookie({ value: "x".repeat(8193) })]).api,
    scripting: fakeScripting({ ok: true, origin: "https://www.example.com", items: [] }).api,
    nowSeconds: NOW,
  });
  assert.equal(oversizedCookie.ok, false);
  assert.equal(oversizedCookie.error.key, "errorQuota");

  const empty = await reviewSite({
    tabId: 7,
    site: "example.com",
    origin: "https://www.example.com",
    permissions,
    cookies: fakeCookies([]).api,
    scripting: fakeScripting({ ok: true, origin: "https://www.example.com", items: [] }).api,
    nowSeconds: NOW,
  });
  assert.equal(empty.ok, false);
  assert.equal(empty.error.kind, "no_data");
});

test("pushSite sends the storage-state request and maps Hub failures to safe error keys", async () => {
  const payload = {
    sites: ["example.com"],
    cookies: [chromeCookie()],
    origins: [{ origin: "https://www.example.com", localStorage: [{ name: "k", value: "local-secret-value" }] }],
  };
  const ok = captureFetch(jsonResponse(200, {
    sites: [{ domain: "example.com", count: 1 }],
    imported_cookies: 1,
    imported_origins: 1,
    imported_storage_keys: 1,
  }));
  const pushed = await pushSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload, fetchFn: ok.fetchFn });
  assert.deepEqual(pushed, {
    ok: true,
    result: { importedCookies: 1, importedOrigins: 1, importedStorageKeys: 1, sites: [{ domain: "example.com", count: 1 }] },
  });
  assert.equal(ok.calls[0].url, `${HUB}/api/v1/machines/box-1/browser/profiles/remote_strict/storage-state`);
  assert.equal(ok.calls[0].init.method, "POST");
  assert.deepEqual(JSON.parse(ok.calls[0].init.body), payload);

  const capability = captureFetch(jsonResponse(409, { error: CAPABILITY_MISSING_MESSAGE, code: "conflict" }));
  const missing = await pushSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload, fetchFn: capability.fetchFn });
  assert.deepEqual(missing, {
    ok: false,
    error: { kind: "capability_missing", key: "errorCapabilityMissing", status: 409 },
  });
  assert.equal(JSON.stringify(missing).includes("cookie-secret-value"), false);
  assert.equal(JSON.stringify(missing).includes("local-secret-value"), false);
  assert.equal(JSON.stringify(missing).includes(TOKEN), false);

  const unauthorized = captureFetch(jsonResponse(401, { error: "unauthorized", code: "invalid_token" }));
  const authFailure = await pushSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload, fetchFn: unauthorized.fetchFn });
  assert.equal(authFailure.error.key, "errorAuth");

  const quota = captureFetch(jsonResponse(400, { error: "browser storage state: at most 500 localStorage entries may be imported per origin", code: "bad_request" }));
  const quotaFailure = await pushSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload, fetchFn: quota.fetchFn });
  assert.equal(quotaFailure.error.key, "errorQuota");

  const offline = captureFetch(jsonResponse(409, { error: "This computer is offline. Import or view while it\u2019s online", code: "conflict" }));
  const offlineFailure = await pushSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload, fetchFn: offline.fetchFn });
  assert.equal(offlineFailure.error.key, "errorOffline");
});

test("revokeSite sends the per-site DELETE and maps capability failures", async () => {
  const ok = captureFetch(jsonResponse(200, { sites: [], removed: 3, cleared_origins: 1, profile: "remote_strict" }));
  const revoked = await revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", site: "example.com", fetchFn: ok.fetchFn });
  assert.deepEqual(revoked, { ok: true, result: { removed: 3, clearedOrigins: 1, skipped: 0 } });
  assert.equal(ok.calls[0].url, `${HUB}/api/v1/machines/box-1/browser/profiles/remote_strict/cookies?site=example.com&include_storage=1`);
  assert.equal(ok.calls[0].init.method, "DELETE");

  const capability = captureFetch(jsonResponse(409, { error: CAPABILITY_MISSING_MESSAGE, code: "conflict" }));
  const missing = await revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", site: "example.com", fetchFn: capability.fetchFn });
  assert.equal(missing.error.key, "errorCapabilityMissing");

  const invalid = await revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", site: "co.uk", fetchFn: ok.fetchFn });
  assert.equal(invalid.error.key, "errorInvalidSite");
  assert.equal(ok.calls.length, 1, "an invalid site never reaches fetch");
});

test("loadMachines maps failures to safe errors", async () => {
  const ok = captureFetch(jsonResponse(200, { machines: [{ id: "box-1", name: "Studio Mac", online: true }] }));
  assert.deepEqual(await loadMachines({ hubUrl: HUB, token: TOKEN, fetchFn: ok.fetchFn }), {
    ok: true,
    machines: [{ id: "box-1", name: "Studio Mac", online: true }],
  });
  const unauthorized = captureFetch(jsonResponse(401, { error: "unauthorized" }));
  const failure = await loadMachines({ hubUrl: HUB, token: TOKEN, fetchFn: unauthorized.fetchFn });
  assert.deepEqual(failure, { ok: false, error: { kind: "auth", key: "errorAuth", status: 401 } });
});

test("pairing storage keeps the device token in chrome.storage.local only", async () => {
  const store = new Map();
  const area = {
    get: async (keys) => Object.fromEntries(keys.filter((key) => store.has(key)).map((key) => [key, store.get(key)])),
    set: async (values) => { for (const [key, value] of Object.entries(values)) store.set(key, value); },
    remove: async (keys) => { for (const key of keys) store.delete(key); },
  };
  assert.equal(await readPairing(area), null);
  await savePairing({ hubUrl: HUB, token: TOKEN, deviceId: "dev_1" }, area);
  assert.deepEqual(await readPairing(area), { hubUrl: HUB, token: TOKEN, deviceId: "dev_1" });
  assert.deepEqual([...store.keys()].sort(), ["browserSessionSync.deviceId", "browserSessionSync.deviceToken", "browserSessionSync.hubUrl"]);
  await clearPairing(area);
  assert.equal(await readPairing(area), null);
  assert.equal(store.size, 0);
  await assert.rejects(() => savePairing({ hubUrl: HUB, token: "", deviceId: "dev_1" }, area));
});

test("the full push and revoke flow never writes secrets to console", async () => {
  const calls = { log: 0, info: 0, warn: 0, error: 0, debug: 0 };
  const original = {};
  for (const name of Object.keys(calls)) {
    original[name] = console[name];
    console[name] = () => { calls[name] += 1; };
  }
  try {
    const permissions = fakePermissions({ granted: ["https://*.example.com/*", "http://*.example.com/*"] });
    const reviewed = await reviewSite({
      tabId: 7,
      site: "example.com",
      origin: "https://www.example.com",
      permissions,
      cookies: fakeCookies([chromeCookie()]).api,
      scripting: fakeScripting({ ok: true, origin: "https://www.example.com", items: [{ name: "k", value: "local-secret-value" }] }).api,
      nowSeconds: NOW,
    });
    assert.equal(reviewed.ok, true);
    const push = captureFetch(jsonResponse(200, { sites: [{ domain: "example.com", count: 1 }], imported_cookies: 1, imported_origins: 1, imported_storage_keys: 1 }));
    const pushed = await pushSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload: reviewed.payload, fetchFn: push.fetchFn });
    assert.equal(pushed.ok, true);
    const revoke = captureFetch(jsonResponse(200, { sites: [], removed: 1, cleared_origins: 1 }));
    const revoked = await revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", site: "example.com", fetchFn: revoke.fetchFn });
    assert.equal(revoked.ok, true);
  } finally {
    for (const name of Object.keys(calls)) console[name] = original[name];
  }
  assert.deepEqual(calls, { log: 0, info: 0, warn: 0, error: 0, debug: 0 });
});
