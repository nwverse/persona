import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { permissionCovers } from "../lib/site.js";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const messages = JSON.parse(readFileSync(join(root, "_locales/en/messages.json"), "utf8"));
const popupHtml = readFileSync(join(root, "popup.html"), "utf8");

class FakeElement {
  constructor(tag, id = "") {
    this.tagName = tag.toUpperCase();
    this.id = id;
    this.hidden = false;
    this.disabled = false;
    this.textContent = "";
    this.value = "";
    this.placeholder = "";
    this.children = [];
    this.listeners = new Map();
  }

  addEventListener(type, handler) {
    if (!this.listeners.has(type)) this.listeners.set(type, []);
    this.listeners.get(type).push(handler);
  }

  dispatch(type, event = {}) {
    const payload = { preventDefault() {}, ...event };
    for (const handler of this.listeners.get(type) || []) handler(payload);
  }

  replaceChildren(...nodes) {
    this.children = nodes;
    const selected = nodes.find((node) => node.selected) || nodes[0];
    this.value = selected ? selected.value : "";
  }
}

class FakeOption extends FakeElement {
  constructor() {
    super("option");
    this.selected = false;
  }
}

function buildDocument() {
  const elements = new Map();
  for (const match of popupHtml.matchAll(/<([a-z0-9]+)\b([^>]*?)\bid="([^"]+)"([^>]*)>/gi)) {
    const tag = match[1];
    const attrs = `${match[2]} ${match[4]}`;
    const element = new FakeElement(tag, match[3]);
    element.hidden = /\bhidden\b/.test(attrs);
    element.disabled = /\bdisabled\b/.test(attrs);
    elements.set(match[3], element);
  }
  return {
    elements,
    document: {
      getElementById: (id) => elements.get(id) || null,
      createElement: (tag) => (String(tag).toLowerCase() === "option" ? new FakeOption() : new FakeElement(tag)),
    },
  };
}

function translate(key, substitutions = []) {
  const entry = messages[key];
  if (!entry) return key;
  let text = entry.message;
  for (const [name, spec] of Object.entries(entry.placeholders || {})) {
    const index = Number(spec.content.slice(1)) - 1;
    text = text.split(`$${name.toUpperCase()}$`).join(String(substitutions[index] ?? ""));
  }
  return text;
}

function jsonResponse(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

async function flush() {
  for (let i = 0; i < 8; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

function installPopup(t, { storage = {}, fetchReply = null, requestGrant = true, hubGranted = true, cookies = [], localStorageItems = [] } = {}) {
  const { elements, document } = buildDocument();
  const store = new Map(Object.entries(storage));
  const fetchCalls = [];
  const permissionState = { origins: hubGranted ? ["https://persona.example.com/*"] : [], requests: [] };
  const tabCalls = [];
  const cookieCalls = [];
  const scriptCalls = [];
  const intervals = [];
  const fetchFn = async (url, init) => {
    fetchCalls.push({ url, init });
    if (fetchReply) {
      const reply = await fetchReply(url, init);
      if (reply) return reply;
    }
    if (url.endsWith("/api/v1/machines")) {
      return jsonResponse(200, { machines: [{ id: "box-1", name: "Studio Mac", online: true }] });
    }
    if (url.includes("/browser/profiles/") && url.endsWith("/storage-state")) {
      return jsonResponse(200, { sites: [{ domain: "example.com", count: 1 }], imported_cookies: 1, imported_origins: 1, imported_storage_keys: 1 });
    }
    if (url.includes("/browser/profiles/") && url.includes("/cookies?")) {
      return jsonResponse(200, { sites: [], removed: 2, cleared_origins: 2 });
    }
    if (url.includes("/api/v1/auth/tokens/")) {
      return jsonResponse(200, { ok: true });
    }
    return jsonResponse(404, { error: "not found" });
  };
  globalThis.document = document;
  globalThis.window = globalThis;
  globalThis.fetch = fetchFn;
  const originalSetInterval = globalThis.setInterval;
  const originalClearInterval = globalThis.clearInterval;
  globalThis.setInterval = (fn, ms) => {
    intervals.push({ fn, ms });
    return intervals.length;
  };
  globalThis.clearInterval = () => {};
  globalThis.chrome = {
    i18n: { getMessage: (key, substitutions) => translate(key, substitutions || []) },
    storage: {
      local: {
        get: async (keys) => Object.fromEntries(keys.filter((key) => store.has(key)).map((key) => [key, store.get(key)])),
        set: async (values) => { for (const [key, value] of Object.entries(values)) store.set(key, value); },
        remove: async (keys) => { for (const key of keys) store.delete(key); },
      },
    },
    tabs: {
      query: async () => [{ id: 7, url: "https://www.example.com/inbox" }],
      create: async (options) => { tabCalls.push(options); return { id: 8 }; },
    },
    permissions: {
      contains: async ({ origins }) => permissionCovers(permissionState.origins, origins),
      request: async ({ origins }) => {
        permissionState.requests.push(origins);
        if (requestGrant) permissionState.origins.push(...origins);
        return requestGrant;
      },
      getAll: async () => ({ permissions: [], origins: [...permissionState.origins] }),
    },
    cookies: {
      getAll: async (filter) => {
        cookieCalls.push(filter);
        return cookies;
      },
    },
    scripting: {
      executeScript: async (details) => {
        scriptCalls.push(details);
        return [{ frameId: 0, result: { ok: true, origin: "https://www.example.com", items: localStorageItems } }];
      },
    },
  };
  t.after(() => {
    delete globalThis.document;
    delete globalThis.window;
    delete globalThis.chrome;
    globalThis.setInterval = originalSetInterval;
    globalThis.clearInterval = originalClearInterval;
  });
  return { elements, store, fetchCalls, permissionState, tabCalls, cookieCalls, scriptCalls, intervals };
}

function allVisibleText(elements) {
  return [...elements.values()].map((element) => element.textContent).join("\n");
}

const SECRET_COOKIE = {
  name: "sid",
  value: "cookie-secret-value",
  domain: ".example.com",
  path: "/",
  expirationDate: Math.floor(Date.now() / 1000) + 3600,
  session: false,
  secure: true,
  httpOnly: true,
  sameSite: "lax",
  hostOnly: false,
};
const SECRET_STORAGE = [{ name: "storage-key-secret", value: "storage-value-secret" }];
const SECRET_TOKEN = "device-token-secret-value";
const SECRETS = ["cookie-secret-value", "storage-key-secret", "storage-value-secret", SECRET_TOKEN, "sid"];
const PAIRED = {
  "browserSessionSync.hubUrl": "https://persona.example.com",
  "browserSessionSync.deviceToken": SECRET_TOKEN,
  "browserSessionSync.deviceId": "dev_1",
};

test("popup starts on pairing with no preselected target and requests sign-in on click", async (t) => {
  const env = installPopup(t, {
    hubGranted: false,
    fetchReply: async (url) => (url.endsWith("/api/v1/auth/browser-login/start")
      ? jsonResponse(200, { id: "req_1", secret: "challenge-secret-value", qr: {}, url: "persona://browser-login?request=req_1", expires_at: "2027-01-01T00:10:00Z" })
      : null),
  });
  await import(`../popup.js?pairing=${t.name}`);
  await flush();
  assert.equal(env.elements.get("pairing-view").hidden, false);
  assert.equal(env.elements.get("main-view").hidden, true);
  assert.equal(env.elements.get("sign-out-btn").hidden, true);
  assert.equal(env.fetchCalls.length, 0, "opening the popup performs no network request");

  env.elements.get("hub-url-input").value = "https://persona.example.com/";
  env.elements.get("connect-form").dispatch("submit");
  await flush();
  assert.deepEqual(env.permissionState.requests[0], ["https://persona.example.com/*"], "the Hub origin is requested before the first Hub fetch");
  assert.equal(env.fetchCalls.length, 1);
  assert.equal(env.fetchCalls[0].url, "https://persona.example.com/api/v1/auth/browser-login/start");
  assert.equal(env.fetchCalls[0].init.method, "POST");
  assert.equal(env.elements.get("pairing-progress").hidden, false);
  assert.equal(env.elements.get("pairing-status").textContent, "Waiting for approval...");
  assert.equal(env.elements.get("open-web-auth-btn").hidden, false);
  assert.equal(env.intervals.length, 1, "pairing polls only after an explicit start");
  assert.equal(allVisibleText(env.elements).includes("challenge-secret-value"), false, "the challenge secret never reaches the DOM");

  env.elements.get("open-web-auth-btn").dispatch("click");
  assert.equal(env.tabCalls.length, 1);
  assert.equal(env.tabCalls[0].url, "https://persona.example.com/#/authorize-browser?request=req_1");
});

test("denied Hub host permission blocks sign-in before any network request", async (t) => {
  const env = installPopup(t, { hubGranted: false, requestGrant: false });
  await import(`../popup.js?hubdenied=${t.name}`);
  await flush();
  env.elements.get("hub-url-input").value = "https://persona.example.com/";
  env.elements.get("connect-form").dispatch("submit");
  await flush();
  assert.deepEqual(env.permissionState.requests, [["https://persona.example.com/*"]]);
  assert.equal(env.fetchCalls.length, 0, "no Hub request is sent without Hub host permission");
  assert.equal(env.elements.get("pairing-error").hidden, false);
  assert.equal(env.elements.get("pairing-error").textContent, "Allow access to your Persona server address to connect, then try again.");
  assert.equal(env.elements.get("pairing-progress").hidden, true);
  assert.equal(env.intervals.length, 0);
});

test("a revoked Hub host permission blocks push and revoke with an actionable message", async (t) => {
  const env = installPopup(t, { storage: PAIRED, cookies: [SECRET_COOKIE], localStorageItems: SECRET_STORAGE });
  await import(`../popup.js?hubrevoked=${t.name}`);
  await flush();
  env.elements.get("machine-select").value = "box-1";
  env.elements.get("machine-select").dispatch("change");
  env.elements.get("profile-select").value = "remote_strict";
  env.elements.get("profile-select").dispatch("change");
  env.permissionState.origins = [];
  env.elements.get("revoke-btn").dispatch("click");
  await flush();
  assert.equal(env.elements.get("action-error").hidden, false);
  assert.equal(env.elements.get("action-error").textContent, "Allow access to your Persona server address to connect, then try again.");
  assert.equal(env.fetchCalls.filter((call) => call.init.method === "DELETE").length, 0);
  const text = allVisibleText(env.elements);
  for (const secret of SECRETS) assert.equal(text.includes(secret), false, `hub permission error leaked ${secret}`);
});

test("main view has zero default selection and requires explicit target selection before actions", async (t) => {
  const env = installPopup(t, { storage: PAIRED, cookies: [SECRET_COOKIE], localStorageItems: SECRET_STORAGE });
  await import(`../popup.js?defaults=${t.name}`);
  await flush();
  assert.equal(env.elements.get("main-view").hidden, false);
  assert.equal(env.elements.get("pairing-view").hidden, true);
  assert.equal(env.elements.get("site-value").textContent, "example.com");
  assert.equal(env.elements.get("origin-value").textContent, "https://www.example.com");
  assert.equal(env.elements.get("connection-label").textContent, "Server: persona.example.com");
  assert.equal(env.elements.get("machine-select").value, "");
  assert.equal(env.elements.get("profile-select").value, "");
  const machineOptions = env.elements.get("machine-select").children;
  assert.equal(machineOptions[0].value, "");
  assert.equal(machineOptions[0].selected, true);
  assert.equal(machineOptions.some((option) => option.selected && option.value !== ""), false);
  assert.equal(env.elements.get("review-btn").disabled, false);
  assert.equal(env.elements.get("revoke-btn").disabled, true, "revoke requires an explicit target");
  assert.equal(env.elements.get("push-btn").disabled, true);
  assert.equal(env.elements.get("confirm-sheet").hidden, true);
  assert.equal(env.cookieCalls.length, 0, "no cookies are read on popup open");
  assert.equal(env.scriptCalls.length, 0, "no localStorage is read on popup open");
  assert.equal(env.permissionState.requests.length, 0, "no permission is requested on popup open");
  assert.equal(env.fetchCalls.filter((call) => call.init.method !== "GET").length, 0, "no write request runs automatically");
});

test("review, push and revoke flows show counts only and never expose plaintext", async (t) => {
  const env = installPopup(t, { storage: PAIRED, cookies: [SECRET_COOKIE], localStorageItems: SECRET_STORAGE });
  await import(`../popup.js?flows=${t.name}`);
  await flush();
  env.elements.get("machine-select").value = "box-1";
  env.elements.get("machine-select").dispatch("change");
  env.elements.get("profile-select").value = "remote_strict";
  env.elements.get("profile-select").dispatch("change");
  assert.equal(env.elements.get("revoke-btn").disabled, false);

  env.elements.get("review-btn").dispatch("click");
  await flush();
  assert.deepEqual(env.permissionState.requests, [[
    "https://example.com/*",
    "https://*.example.com/*",
    "http://example.com/*",
    "http://*.example.com/*",
  ]]);
  assert.equal(env.cookieCalls.length, 1);
  assert.deepEqual(env.cookieCalls[0], { domain: "example.com" });
  assert.equal(env.scriptCalls.length, 1);
  assert.equal(env.elements.get("confirm-sheet").hidden, false);
  assert.equal(env.elements.get("summary-site").textContent, "Site: example.com");
  assert.equal(env.elements.get("summary-origin").textContent, "Origin: https://www.example.com");
  assert.equal(env.elements.get("summary-target").textContent, "Target: Studio Mac / Remote browser (strict)");
  assert.equal(env.elements.get("summary-cookies").textContent, "Cookies: 1");
  assert.equal(env.elements.get("summary-localstorage").textContent, "localStorage keys: 1");
  assert.equal(env.elements.get("push-btn").disabled, false);
  const afterReview = allVisibleText(env.elements);
  for (const secret of SECRETS) assert.equal(afterReview.includes(secret), false, `review leaked ${secret}`);

  env.elements.get("push-btn").dispatch("click");
  await flush();
  const pushCalls = env.fetchCalls.filter((call) => call.url.endsWith("/storage-state"));
  assert.equal(pushCalls.length, 1);
  assert.equal(pushCalls[0].url, "https://persona.example.com/api/v1/machines/box-1/browser/profiles/remote_strict/storage-state");
  assert.equal(pushCalls[0].init.method, "POST");
  assert.equal(pushCalls[0].init.headers.Authorization, `Bearer ${SECRET_TOKEN}`);
  const body = JSON.parse(pushCalls[0].init.body);
  assert.deepEqual(body.sites, ["example.com"]);
  assert.equal(body.cookies.length, 1);
  assert.equal(body.cookies[0].value, "cookie-secret-value");
  assert.deepEqual(body.origins, [{ origin: "https://www.example.com", localStorage: SECRET_STORAGE }]);
  assert.equal(env.elements.get("confirm-sheet").hidden, true);
  assert.equal(env.elements.get("action-status").textContent, "Pushed 1 cookies and 1 localStorage keys to Studio Mac / Remote browser (strict).");
  assert.equal(env.elements.get("action-error").hidden, true);
  const afterPush = allVisibleText(env.elements);
  for (const secret of SECRETS) assert.equal(afterPush.includes(secret), false, `push leaked ${secret}`);

  env.elements.get("revoke-btn").dispatch("click");
  await flush();
  const revokeCalls = env.fetchCalls.filter((call) => call.init.method === "DELETE" && call.url.includes("/cookies?"));
  assert.equal(revokeCalls.length, 1);
  assert.equal(revokeCalls[0].url, "https://persona.example.com/api/v1/machines/box-1/browser/profiles/remote_strict/cookies?site=example.com&include_storage=1");
  assert.equal(env.elements.get("action-status").textContent, "Revoked example.com with 2 cleared origins on Studio Mac / Remote browser (strict).");
  const afterRevoke = allVisibleText(env.elements);
  for (const secret of SECRETS) assert.equal(afterRevoke.includes(secret), false, `revoke leaked ${secret}`);
});

test("denied site permission blocks every read and shows an actionable message", async (t) => {
  const env = installPopup(t, { storage: PAIRED, requestGrant: false, cookies: [SECRET_COOKIE], localStorageItems: SECRET_STORAGE });
  await import(`../popup.js?denied=${t.name}`);
  await flush();
  env.elements.get("review-btn").dispatch("click");
  await flush();
  assert.equal(env.permissionState.requests.length, 1);
  assert.equal(env.cookieCalls.length, 0);
  assert.equal(env.scriptCalls.length, 0);
  assert.equal(env.elements.get("confirm-sheet").hidden, true);
  assert.equal(env.elements.get("action-error").hidden, false);
  assert.equal(env.elements.get("action-error").textContent, "Site access was not granted. Click again and allow access to this site to read its cookies and localStorage.");
});

test("capability-missing and offline failures show actionable messages without plaintext", async (t) => {
  const capabilityMessage = "Persona on this computer is too old to manage browser storage in the remote browser. Redeploy it";
  const offlineMessage = "This computer is offline. Import or view while it\u2019s online";
  const env = installPopup(t, {
    storage: PAIRED,
    cookies: [SECRET_COOKIE],
    localStorageItems: SECRET_STORAGE,
    fetchReply: async (url) => {
      if (url.endsWith("/storage-state")) return jsonResponse(409, { error: capabilityMessage, code: "conflict" });
      if (url.includes("/cookies?")) return jsonResponse(409, { error: offlineMessage, code: "conflict" });
      return null;
    },
  });
  await import(`../popup.js?errors=${t.name}`);
  await flush();
  env.elements.get("machine-select").value = "box-1";
  env.elements.get("machine-select").dispatch("change");
  env.elements.get("profile-select").value = "remote_private_allowed";
  env.elements.get("profile-select").dispatch("change");
  env.elements.get("review-btn").dispatch("click");
  await flush();
  env.elements.get("push-btn").dispatch("click");
  await flush();
  assert.equal(env.elements.get("action-error").hidden, false);
  const capabilityText = env.elements.get("action-error").textContent;
  assert.ok(capabilityText.includes("remote_browser_storage_state_v1"));
  assert.ok(capabilityText.includes("Update Persona on that computer"));
  assert.equal(capabilityText.includes("Redeploy"), false, "raw server text is not echoed");

  env.elements.get("revoke-btn").dispatch("click");
  await flush();
  assert.ok(env.elements.get("action-error").textContent.includes("offline"));
  const text = allVisibleText(env.elements);
  for (const secret of SECRETS) assert.equal(text.includes(secret), false, `error leaked ${secret}`);
});

test("a server quota rejection shows the quota message without echoing the server text", async (t) => {
  const serverQuota = "browser storage state: at most 500 localStorage entries may be imported per origin";
  const env = installPopup(t, {
    storage: PAIRED,
    cookies: [SECRET_COOKIE],
    localStorageItems: SECRET_STORAGE,
    fetchReply: async (url) => (url.endsWith("/storage-state") ? jsonResponse(400, { error: serverQuota, code: "bad_request" }) : null),
  });
  await import(`../popup.js?quota=${t.name}`);
  await flush();
  env.elements.get("machine-select").value = "box-1";
  env.elements.get("machine-select").dispatch("change");
  env.elements.get("profile-select").value = "remote_strict";
  env.elements.get("profile-select").dispatch("change");
  env.elements.get("review-btn").dispatch("click");
  await flush();
  env.elements.get("push-btn").dispatch("click");
  await flush();
  const text = env.elements.get("action-error").textContent;
  assert.ok(text.includes("sync limits"));
  assert.equal(text.includes("at most 500"), false);
  const dom = allVisibleText(env.elements);
  for (const secret of SECRETS) assert.equal(dom.includes(secret), false, `quota error leaked ${secret}`);
});

test("unsupported pages show a fail-closed site message and keep actions disabled", async (t) => {
  const env = installPopup(t, { storage: PAIRED });
  globalThis.chrome.tabs.query = async () => [{ id: 7, url: "http://example.com/inbox" }];
  await import(`../popup.js?site=${t.name}`);
  await flush();
  assert.equal(env.elements.get("site-error").hidden, false);
  assert.ok(env.elements.get("site-error").textContent.includes("HTTPS"));
  assert.equal(env.elements.get("review-btn").disabled, true);
  assert.equal(env.elements.get("revoke-btn").disabled, true);
  assert.equal(env.elements.get("site-value").textContent, "-");
});

test("sign out revokes the device credential and clears local pairing", async (t) => {
  const env = installPopup(t, { storage: PAIRED });
  await import(`../popup.js?signout=${t.name}`);
  await flush();
  env.elements.get("sign-out-btn").dispatch("click");
  await flush();
  const revoke = env.fetchCalls.find((call) => call.url === "https://persona.example.com/api/v1/auth/tokens/dev_1");
  assert.ok(revoke);
  assert.equal(revoke.init.method, "DELETE");
  assert.equal(env.store.size, 0);
  assert.equal(env.elements.get("pairing-view").hidden, false);
  assert.equal(env.elements.get("main-view").hidden, true);
  assert.equal(allVisibleText(env.elements).includes(SECRET_TOKEN), false);
});
