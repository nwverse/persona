import test from "node:test";
import assert from "node:assert/strict";
import {
  DATA_REQUEST_TIMEOUT_MS,
  EXTENSION_CLIENT_HEADER,
  HubRequestError,
  REMOTE_PROFILES,
  STORAGE_STATE_CAPABILITY,
  classifyHttpError,
  confirmBrowserLogin,
  deviceHeaders,
  hubPermissionOrigins,
  listMachines,
  normalizeHubUrl,
  pollBrowserLogin,
  pushStorageState,
  revokeCookiesUrl,
  revokeDeviceCredential,
  revokeSite,
  startBrowserLogin,
  storageStateUrl,
} from "../lib/hub-client.js";

const HUB = "https://persona.example.com";
const TOKEN = "device-token-secret-value";
const CAPABILITY_MISSING_MESSAGE = "Persona on this computer is too old to manage browser storage in the remote browser. Redeploy it";
const COOKIES_MISSING_MESSAGE = "Persona on this computer is too old to manage cookies in the remote browser. Redeploy it";
const OFFLINE_MESSAGE = "This computer is offline. Import or view while it\u2019s online";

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

test("normalizeHubUrl accepts http(s) server addresses and refuses credentials or other schemes", () => {
  assert.equal(normalizeHubUrl("https://persona.example.com/"), HUB);
  assert.equal(normalizeHubUrl(" https://persona.example.com/base/ "), `${HUB}/base`);
  assert.equal(normalizeHubUrl("http://localhost:8080/"), "http://localhost:8080");
  assert.equal(normalizeHubUrl(""), "");
  assert.equal(normalizeHubUrl("ftp://persona.example.com"), "");
  assert.equal(normalizeHubUrl("https://user:pass@persona.example.com"), "");
  assert.equal(normalizeHubUrl("not a url"), "");
});

test("deviceHeaders carries the full device bearer token and Hub client conventions", () => {
  assert.equal(EXTENSION_CLIENT_HEADER, "browser-extension/1");
  assert.deepEqual(deviceHeaders(TOKEN), {
    Authorization: `Bearer ${TOKEN}`,
    "X-Persona-Client": "browser-extension/1",
    "X-Persona-Client-Protocol": "3",
    "X-Persona-Min-Hub-Protocol": "1",
    "Accept-Language": "en",
  });
  assert.throws(() => deviceHeaders(""), (error) => error instanceof HubRequestError && error.kind === "auth");
});

test("hubPermissionOrigins targets only the Persona server origin", () => {
  assert.deepEqual(hubPermissionOrigins("https://persona.example.com/"), ["https://persona.example.com/*"]);
  assert.deepEqual(hubPermissionOrigins("https://persona.example.com/base/"), ["https://persona.example.com/*"]);
  assert.deepEqual(hubPermissionOrigins("http://localhost:8080/"), ["http://localhost/*"]);
  assert.deepEqual(hubPermissionOrigins("http://[::1]:8080/"), ["http://[::1]/*"]);
  assert.deepEqual(hubPermissionOrigins("ftp://persona.example.com"), []);
  assert.deepEqual(hubPermissionOrigins(""), []);
});

test("Browser QR sign-in calls use the existing Hub handshake shapes", async () => {
  const start = captureFetch(jsonResponse(200, { id: "req1", secret: "challenge-secret", qr: { rows: [] }, url: "persona://browser-login?request=req1", expires_at: "2027-01-01T00:10:00Z" }));
  const started = await startBrowserLogin(HUB, { name: "Persona Browser Session Sync", replaces: "dev_old" }, { fetchFn: start.fetchFn });
  assert.deepEqual(started, {
    id: "req1",
    secret: "challenge-secret",
    qr: { rows: [] },
    url: "persona://browser-login?request=req1",
    expiresAt: "2027-01-01T00:10:00Z",
  });
  assert.equal(start.calls[0].url, `${HUB}/api/v1/auth/browser-login/start`);
  assert.equal(start.calls[0].init.method, "POST");
  assert.deepEqual(JSON.parse(start.calls[0].init.body), { name: "Persona Browser Session Sync", replaces: "dev_old" });
  assert.equal(start.calls[0].init.credentials, "omit");
  assert.equal(start.calls[0].init.redirect, "error");

  const poll = captureFetch(jsonResponse(200, { state: "pending" }));
  assert.deepEqual(await pollBrowserLogin(HUB, { id: "req1", secret: "challenge-secret" }, { fetchFn: poll.fetchFn }), { state: "pending" });
  assert.equal(poll.calls[0].url, `${HUB}/api/v1/auth/browser-login/poll`);
  assert.deepEqual(JSON.parse(poll.calls[0].init.body), { id: "req1", secret: "challenge-secret" });

  const approved = captureFetch(jsonResponse(200, { state: "approved", id: "dev_1", token: TOKEN }));
  assert.deepEqual(await pollBrowserLogin(HUB, { id: "req1", secret: "challenge-secret" }, { fetchFn: approved.fetchFn }), {
    state: "approved",
    token: TOKEN,
    id: "dev_1",
    replaced: "",
  });

  const confirm = captureFetch(jsonResponse(200, { state: "approved", id: "dev_1", token: TOKEN, replaced: "dev_old" }));
  assert.deepEqual(await confirmBrowserLogin(HUB, { id: "req1", secret: "challenge-secret", number: "42" }, { fetchFn: confirm.fetchFn }), {
    state: "approved",
    token: TOKEN,
    id: "dev_1",
    replaced: "dev_old",
  });
  assert.equal(confirm.calls[0].url, `${HUB}/api/v1/auth/browser-login/confirm`);
  assert.deepEqual(JSON.parse(confirm.calls[0].init.body), { id: "req1", secret: "challenge-secret", number: "42" });
  await assert.rejects(() => confirmBrowserLogin(HUB, { id: "req1", secret: "s", number: "4" }), (error) => error.kind === "invalid_request");
});

test("a denied or voided poll surfaces the Hub state without leaking the challenge secret", async () => {
  const denied = captureFetch(jsonResponse(409, { state: "denied", error: "denied", code: "conflict" }));
  await assert.rejects(
    () => pollBrowserLogin(HUB, { id: "req1", secret: "challenge-secret" }, { fetchFn: denied.fetchFn }),
    (error) => error instanceof HubRequestError && error.status === 409 && error.state === "denied" && error.message === "conflict",
  );
  const expired = captureFetch(jsonResponse(410, { error: "expired", code: "gone" }));
  await assert.rejects(
    () => confirmBrowserLogin(HUB, { id: "req1", secret: "challenge-secret", number: "42" }, { fetchFn: expired.fetchFn }),
    (error) => error.status === 410,
  );
});

test("revokeDeviceCredential treats 401 and 404 as already revoked", async () => {
  const ok = captureFetch(jsonResponse(200, { ok: true }));
  assert.deepEqual(await revokeDeviceCredential(HUB, TOKEN, "dev_1", { fetchFn: ok.fetchFn }), { ok: true });
  assert.equal(ok.calls[0].url, `${HUB}/api/v1/auth/tokens/dev_1`);
  assert.equal(ok.calls[0].init.method, "DELETE");
  assert.equal(ok.calls[0].init.headers.Authorization, `Bearer ${TOKEN}`);
  for (const status of [401, 404]) {
    const missing = captureFetch(jsonResponse(status, { error: "gone" }));
    assert.deepEqual(await revokeDeviceCredential(HUB, TOKEN, "dev_1", { fetchFn: missing.fetchFn }), { ok: true });
  }
  const down = captureFetch(jsonResponse(500, { error: "boom" }));
  assert.deepEqual(await revokeDeviceCredential(HUB, TOKEN, "dev_1", { fetchFn: down.fetchFn }), { ok: false });
});

test("listMachines sends the own-device credential and returns only safe display fields", async () => {
  const { calls, fetchFn } = captureFetch(jsonResponse(200, {
    machines: [
      { id: "box-1", name: "Studio Mac", online: true, capabilities: ["remote_browser_storage_state_v1"], home: "/Users/private", error: "ignored" },
      { id: "box-2", name: "", online: false },
      { id: "", name: "skipped" },
    ],
  }));
  const machines = await listMachines({ hubUrl: HUB, token: TOKEN }, { fetchFn });
  assert.deepEqual(machines, [
    { id: "box-1", name: "Studio Mac", online: true },
    { id: "box-2", name: "box-2", online: false },
  ]);
  assert.equal(calls[0].url, `${HUB}/api/v1/machines`);
  assert.equal(calls[0].init.method, "GET");
  assert.equal(calls[0].init.headers.Authorization, `Bearer ${TOKEN}`);
  assert.equal(calls[0].init.headers["X-Persona-Client"], EXTENSION_CLIENT_HEADER);
  assert.equal(calls[0].init.body, undefined);
});

test("storageStateUrl and revokeCookiesUrl build the exact PR #52466 profile routes", () => {
  assert.equal(STORAGE_STATE_CAPABILITY, "remote_browser_storage_state_v1");
  assert.deepEqual([...REMOTE_PROFILES], ["remote_strict", "remote_private_allowed"]);
  assert.equal(
    storageStateUrl(HUB, "box-1", "remote_strict"),
    `${HUB}/api/v1/machines/box-1/browser/profiles/remote_strict/storage-state`,
  );
  assert.throws(
    () => storageStateUrl(HUB, "box/1", "remote_private_allowed"),
    (error) => error instanceof HubRequestError && error.kind === "invalid_request",
    "a slash in a machine id is refused before URL building",
  );
});

test("profile and site validation fails closed before any request", () => {
  for (const profile of ["", "assistant", "remote_unknown", "unknown", null]) {
    assert.throws(() => storageStateUrl(HUB, "box-1", profile), (error) => error instanceof HubRequestError && error.kind === "invalid_profile");
    assert.throws(() => revokeCookiesUrl(HUB, "box-1", profile, "example.com"), (error) => error.kind === "invalid_profile");
  }
  assert.throws(() => storageStateUrl(HUB, "", "remote_strict"), (error) => error.kind === "invalid_request");
  assert.throws(() => storageStateUrl(HUB, "..", "remote_strict"), (error) => error.kind === "invalid_request");
  assert.throws(() => storageStateUrl(HUB, "box 1", "remote_strict"), (error) => error.kind === "invalid_request");
  for (const site of ["", "co.uk", "*.example.com", "127.0.0.2", "example.com:443", "example.com/path", "bad_label.example.com"]) {
    assert.throws(() => revokeCookiesUrl(HUB, "box-1", "remote_strict", site), (error) => error.kind === "invalid_site", site);
  }
  assert.equal(
    revokeCookiesUrl(HUB, "box-1", "remote_strict", "example.com"),
    `${HUB}/api/v1/machines/box-1/browser/profiles/remote_strict/cookies?site=example.com&include_storage=1`,
  );
  assert.equal(
    revokeCookiesUrl(HUB, "box-1", "remote_private_allowed", "example.co.uk"),
    `${HUB}/api/v1/machines/box-1/browser/profiles/remote_private_allowed/cookies?site=example.co.uk&include_storage=1`,
  );
  assert.equal(
    revokeCookiesUrl(HUB, "box-1", "remote_strict", "localhost"),
    `${HUB}/api/v1/machines/box-1/browser/profiles/remote_strict/cookies?site=localhost&include_storage=1`,
  );
});

test("pushStorageState sends the exact storage-state request and returns value-free counts", async () => {
  const payload = {
    sites: ["example.com"],
    cookies: [{ name: "sid", value: "cookie-secret-value", domain: ".example.com", path: "/", expires: 0, secure: true, http_only: true, same_site: "Lax", host_only: false }],
    origins: [{ origin: "https://www.example.com", localStorage: [{ name: "k", value: "local-secret-value" }] }],
  };
  const { calls, fetchFn } = captureFetch(jsonResponse(200, {
    sites: [{ domain: "example.com", count: 1 }],
    imported_cookies: 1,
    imported_origins: 1,
    imported_storage_keys: 1,
    profile: "remote_strict",
  }));
  const result = await pushStorageState({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload }, { fetchFn });
  assert.deepEqual(result, {
    importedCookies: 1,
    importedOrigins: 1,
    importedStorageKeys: 1,
    sites: [{ domain: "example.com", count: 1 }],
  });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, `${HUB}/api/v1/machines/box-1/browser/profiles/remote_strict/storage-state`);
  assert.equal(calls[0].init.method, "POST");
  assert.equal(calls[0].init.headers.Authorization, `Bearer ${TOKEN}`);
  assert.equal(calls[0].init.headers["Content-Type"], "application/json");
  assert.equal(calls[0].init.headers["X-Persona-Client"], EXTENSION_CLIENT_HEADER);
  assert.equal(calls[0].init.headers["X-Persona-Client-Protocol"], "3");
  assert.equal(calls[0].init.headers["X-Persona-Min-Hub-Protocol"], "1");
  assert.equal(calls[0].init.headers["Accept-Language"], "en");
  assert.deepEqual(JSON.parse(calls[0].init.body), payload);
  assert.ok(DATA_REQUEST_TIMEOUT_MS >= 120_000);
  await assert.rejects(
    () => pushStorageState({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload: { sites: [] } }, { fetchFn }),
    (error) => error.kind === "invalid_request",
  );
  const malformed = captureFetch(jsonResponse(200, { sites: [], imported_cookies: "1" }));
  await assert.rejects(
    () => pushStorageState({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload }, { fetchFn: malformed.fetchFn }),
    (error) => error.kind === "unexpected",
  );
});

test("revokeSite sends DELETE with site and include_storage=1 and returns value-free counts", async () => {
  const { calls, fetchFn } = captureFetch(jsonResponse(200, {
    sites: [{ domain: "example.com", count: 0 }],
    removed: 4,
    cleared_origins: 2,
    skipped: 1,
    profile: "remote_private_allowed",
  }));
  const result = await revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_private_allowed", site: "example.com" }, { fetchFn });
  assert.deepEqual(result, { removed: 4, clearedOrigins: 2, skipped: 1 });
  assert.equal(calls[0].url, `${HUB}/api/v1/machines/box-1/browser/profiles/remote_private_allowed/cookies?site=example.com&include_storage=1`);
  assert.equal(calls[0].init.method, "DELETE");
  assert.equal(calls[0].init.headers.Authorization, `Bearer ${TOKEN}`);
  assert.equal(calls[0].init.body, undefined);
});

test("classifyHttpError maps capability, quota, site, auth and offline failures to safe kinds", () => {
  const cases = [
    [401, { error: "unauthorized" }, "auth"],
    [403, { error: "Browser sign-ins can only be managed from an app or web page you signed in to yourself" }, "forbidden"],
    [404, { error: "not found" }, "not_found"],
    [413, { error: "request body is larger than 8388608 bytes" }, "quota"],
    [400, { error: "browser storage state: invalid site" }, "invalid_site"],
    [400, { error: "browser storage state: origin is outside the declared sites" }, "invalid_site"],
    [400, { error: "browser storage state: http origins must be explicit loopback" }, "invalid_site"],
    [400, { error: "browser storage state: at most 500 localStorage entries may be imported per origin" }, "quota"],
    [400, { error: "browser storage state: localStorage entries exceed the per-origin size limit" }, "quota"],
    [400, { error: "browser storage state: invalid or oversized cookie" }, "quota"],
    [400, { error: "browser storage state: no cookies or localStorage entries to import" }, "no_data"],
    [400, { error: "Couldn\u2019t read the cookies to import" }, "invalid_request"],
    [409, { error: CAPABILITY_MISSING_MESSAGE }, "capability_missing"],
    [409, { error: COOKIES_MISSING_MESSAGE }, "cookies_capability_missing"],
    [409, { error: OFFLINE_MESSAGE }, "offline"],
    [409, { error: "node call failed: boom cookie-secret-value" }, "conflict"],
    [500, { error: "internal" }, "unexpected"],
  ];
  for (const [status, body, kind] of cases) {
    const error = classifyHttpError(status, body);
    assert.equal(error.kind, kind, `${status} ${body.error}`);
    assert.equal(error.status, status);
    assert.equal(error.message, kind);
    assert.equal(JSON.stringify(error).includes("cookie-secret-value"), false);
    assert.equal(error.message.includes(body.error), false);
  }
  assert.equal(classifyHttpError(409, null).kind, "conflict");
});

test("push and revoke surface actionable capability, quota, offline and auth failures", async () => {
  const payload = { sites: ["example.com"], cookies: [], origins: [{ origin: "https://example.com", localStorage: [{ name: "k", value: "v" }] }] };
  const failures = [
    [jsonResponse(409, { error: CAPABILITY_MISSING_MESSAGE, code: "conflict" }), "capability_missing"],
    [jsonResponse(409, { error: OFFLINE_MESSAGE, code: "conflict" }), "offline"],
    [jsonResponse(400, { error: "browser storage state: at most 500 localStorage entries may be imported per origin", code: "bad_request" }), "quota"],
    [jsonResponse(401, { error: "unauthorized", code: "invalid_token" }), "auth"],
  ];
  for (const [response, kind] of failures) {
    const { fetchFn } = captureFetch(response);
    await assert.rejects(
      () => pushStorageState({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload }, { fetchFn }),
      (error) => error.kind === kind,
    );
  }
  const revokeCapability = captureFetch(jsonResponse(409, { error: CAPABILITY_MISSING_MESSAGE, code: "conflict" }));
  await assert.rejects(
    () => revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", site: "example.com" }, { fetchFn: revokeCapability.fetchFn }),
    (error) => error.kind === "capability_missing",
  );
  const revokeCookiesCapability = captureFetch(jsonResponse(409, { error: COOKIES_MISSING_MESSAGE, code: "conflict" }));
  await assert.rejects(
    () => revokeSite({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", site: "example.com" }, { fetchFn: revokeCookiesCapability.fetchFn }),
    (error) => error.kind === "cookies_capability_missing",
  );
  const network = async () => { throw new TypeError("fetch failed"); };
  await assert.rejects(
    () => pushStorageState({ hubUrl: HUB, token: TOKEN, machineId: "box-1", profile: "remote_strict", payload }, { fetchFn: network }),
    (error) => error.kind === "network",
  );
});
