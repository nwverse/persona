// Popup flow orchestration. Each step takes its Chrome API dependencies explicitly so the flow is
// testable without a browser and so permission checks cannot be bypassed: the site permission is
// requested only from an explicit click, verified with both contains() and getAll() before any
// cookie or localStorage read, and every failure is returned as a safe error key.

import {
  buildStorageStatePayload,
  collectLocalStorageInPage,
  collectWireCookies,
  sanitizeLocalStorageEntries,
} from "./collect.js";
import {
  HubRequestError,
  hubPermissionOrigins,
  listMachines,
  pushStorageState,
  revokeSite as hubRevokeSite,
} from "./hub-client.js";
import { errorKey } from "./redact.js";
import { permissionCovers, permissionOriginsForSite, siteFromUrl } from "./site.js";

export const PAIRING_KEYS = Object.freeze({
  hubUrl: "browserSessionSync.hubUrl",
  token: "browserSessionSync.deviceToken",
  deviceId: "browserSessionSync.deviceId",
});

function fail(kind) {
  return { ok: false, error: { kind, key: errorKey(kind) } };
}

function toFlowError(error) {
  if (error instanceof HubRequestError) {
    return { kind: error.kind, key: errorKey(error.kind), status: error.status };
  }
  return { kind: "unexpected", key: errorKey("unexpected"), status: 0 };
}

export function siteSessionForUrl(tabUrl) {
  const derived = siteFromUrl(tabUrl);
  if (!derived.ok) return fail(derived.error);
  return {
    ok: true,
    site: derived.site,
    origin: derived.origin,
    host: derived.host,
    loopback: derived.loopback,
  };
}

export async function verifyGrantedOrigins(requiredOrigins, permissions) {
  if (!Array.isArray(requiredOrigins) || requiredOrigins.length === 0) return false;
  try {
    const contained = await permissions.contains({ origins: requiredOrigins });
    if (contained !== true) return false;
    if (permissions && typeof permissions.getAll === "function") {
      const granted = await permissions.getAll();
      const origins = Array.isArray(granted?.origins) ? granted.origins : [];
      if (!permissionCovers(origins, requiredOrigins)) return false;
    }
    return true;
  } catch {
    return false;
  }
}

// ensureSitePermission requests the active site's eTLD+1 origins only when the user clicked an action.
// It verifies the returned grant with contains() and getAll() and fails closed otherwise.
export async function ensureSitePermission(site, { permissions }) {
  const origins = permissionOriginsForSite(site);
  if (origins.length === 0) return fail("invalid_site");
  let granted = false;
  try {
    const contained = await permissions.contains({ origins });
    if (contained === true) granted = await verifyGrantedOrigins(origins, permissions);
  } catch {
    granted = false;
  }
  if (!granted) {
    let requested = false;
    try {
      requested = await permissions.request({ origins });
    } catch {
      requested = false;
    }
    if (requested !== true) return fail("permission_denied");
    granted = await verifyGrantedOrigins(origins, permissions);
  }
  if (!granted) return fail("permission_denied");
  return { ok: true, origins };
}

// ensureHubPermission requests the Persona server origin from the click gesture that starts sign-in
// and verifies the returned grant. Extension pages fetch the Hub API cross-origin, so pairing cannot
// start without this host permission.
export async function ensureHubPermission(hubUrl, { permissions }) {
  const origins = hubPermissionOrigins(hubUrl);
  if (origins.length === 0) return fail("invalid_host");
  let granted = false;
  try {
    const contained = await permissions.contains({ origins });
    if (contained === true) granted = await verifyGrantedOrigins(origins, permissions);
  } catch {
    granted = false;
  }
  if (!granted) {
    let requested = false;
    try {
      requested = await permissions.request({ origins });
    } catch {
      requested = false;
    }
    if (requested !== true) return fail("hub_permission_denied");
    granted = await verifyGrantedOrigins(origins, permissions);
  }
  if (!granted) return fail("hub_permission_denied");
  return { ok: true, origins };
}

// checkHubPermission verifies an existing Hub origin grant without prompting. Every Hub call after
// pairing checks it so a revoked grant fails closed with an actionable message.
export async function checkHubPermission(hubUrl, { permissions }) {
  const origins = hubPermissionOrigins(hubUrl);
  if (origins.length === 0) return fail("invalid_host");
  const granted = await verifyGrantedOrigins(origins, permissions);
  return granted ? { ok: true, origins } : fail("hub_permission_denied");
}

export async function readLocalStorage(tabId, expectedOrigin, { scripting }) {
  let results;
  try {
    results = await scripting.executeScript({ target: { tabId }, func: collectLocalStorageInPage });
  } catch {
    return fail("local_storage_unavailable");
  }
  const result = Array.isArray(results) ? results[0]?.result : null;
  if (!result || result.ok !== true) return fail("local_storage_unavailable");
  if (result.origin !== expectedOrigin) return fail("origin_mismatch");
  const sanitized = sanitizeLocalStorageEntries(result.items);
  if (!sanitized.ok) return fail(sanitized.error);
  return { ok: true, items: sanitized.items };
}

// reviewSite re-verifies the granted site permission, then reads the site's cookies and the active
// tab's localStorage, and returns the request payload plus a value-free summary for the UI.
export async function reviewSite({ tabId, site, origin, permissions, cookies, scripting, nowSeconds = Math.floor(Date.now() / 1000) }) {
  const origins = permissionOriginsForSite(site);
  if (origins.length === 0) return fail("invalid_site");
  const granted = await verifyGrantedOrigins(origins, permissions);
  if (!granted) return fail("permission_denied");
  let rawCookies = [];
  if (site !== "::1") {
    try {
      rawCookies = await cookies.getAll({ domain: site });
    } catch {
      return fail("cookies_unavailable");
    }
  }
  const wire = collectWireCookies(rawCookies, { site, nowSeconds });
  if (!wire.ok) return fail(wire.error);
  const local = await readLocalStorage(tabId, origin, { scripting });
  if (!local.ok) return local;
  const built = buildStorageStatePayload({ site, origin, cookies: wire.cookies, localStorageItems: local.items });
  if (!built.ok) return fail(built.error);
  return {
    ok: true,
    payload: built.payload,
    summary: { ...built.summary, skippedCookies: wire.skipped },
  };
}

export async function loadMachines({ hubUrl, token, fetchFn }) {
  try {
    const machines = await listMachines({ hubUrl, token }, { fetchFn });
    return { ok: true, machines };
  } catch (error) {
    return { ok: false, error: toFlowError(error) };
  }
}

export async function pushSite({ hubUrl, token, machineId, profile, payload, fetchFn }) {
  try {
    const result = await pushStorageState({ hubUrl, token, machineId, profile, payload }, { fetchFn });
    return { ok: true, result };
  } catch (error) {
    return { ok: false, error: toFlowError(error) };
  }
}

export async function revokeSite({ hubUrl, token, machineId, profile, site, fetchFn }) {
  try {
    const result = await hubRevokeSite({ hubUrl, token, machineId, profile, site }, { fetchFn });
    return { ok: true, result };
  } catch (error) {
    return { ok: false, error: toFlowError(error) };
  }
}

function areaOrThrow(area) {
  if (!area || typeof area.get !== "function" || typeof area.set !== "function" || typeof area.remove !== "function") {
    throw new Error("storage area is unavailable");
  }
  return area;
}

export async function readPairing(area) {
  const store = areaOrThrow(area);
  const raw = await store.get([PAIRING_KEYS.hubUrl, PAIRING_KEYS.token, PAIRING_KEYS.deviceId]);
  const hubUrl = typeof raw?.[PAIRING_KEYS.hubUrl] === "string" ? raw[PAIRING_KEYS.hubUrl] : "";
  const token = typeof raw?.[PAIRING_KEYS.token] === "string" ? raw[PAIRING_KEYS.token] : "";
  const deviceId = typeof raw?.[PAIRING_KEYS.deviceId] === "string" ? raw[PAIRING_KEYS.deviceId] : "";
  if (!hubUrl || !token || !deviceId) return null;
  return { hubUrl, token, deviceId };
}

export async function savePairing({ hubUrl, token, deviceId }, area) {
  const store = areaOrThrow(area);
  if (typeof hubUrl !== "string" || !hubUrl || typeof token !== "string" || !token || typeof deviceId !== "string" || !deviceId) {
    throw new Error("invalid pairing");
  }
  await store.set({
    [PAIRING_KEYS.hubUrl]: hubUrl,
    [PAIRING_KEYS.token]: token,
    [PAIRING_KEYS.deviceId]: deviceId,
  });
}

export async function clearPairing(area) {
  const store = areaOrThrow(area);
  await store.remove([PAIRING_KEYS.hubUrl, PAIRING_KEYS.token, PAIRING_KEYS.deviceId]);
}
