// Usage history reads wait for the current browser's profile update. A manual
// choice always wins on the server. Background sync needs a verified browser.
import { api, ApiError, credentialOwner, getToken, isTemporaryViewSession, onCredentialChange } from "./api";
import { BASE } from "./base";
import { credentialEpoch } from "./credential-epoch";
import type { DeviceEntry } from "./devices";
import { MANAGER_HEADER, managerHeaderFor, shownManager } from "./manager-choice";

const cooldown = 60_000;
const flights = new Map<string, Promise<void>>();
const latest = new Map<string, { key: string; ready: Promise<void>; retryAt: number }>();
let started = false;
let readOnlySession = () => false;

export function bindTimezoneSession(isReadOnly: () => boolean): void {
  readOnlySession = isReadOnly;
}

function detectedZone(): string | undefined {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone;
  } catch {
    return undefined;
  }
}

/** Only the explicit settings control uses the fallback. */
export function browserTimeZone(): string {
  return detectedZone() || "UTC";
}

function currentDevice(): string | undefined {
  try {
    const nav = navigator as Navigator & { userAgentData?: { brands?: { brand: string }[] } };
    if (readOnlySession() || nav.webdriver === true || /Headless|PhantomJS/i.test(nav.userAgent)
      || nav.userAgentData?.brands?.some(({ brand }) => /headless/i.test(brand))) return;
    const token = getToken();
    if (!token.startsWith("jd_") || token.startsWith("jd_probe_") || isTemporaryViewSession()) return;
    return token;
  } catch {
    return undefined;
  }
}

type Device = DeviceEntry & { expires_at?: string; scopes?: string[]; machine_id?: string };

// Read the current row with the exact credential used for the write. A device
// prefix alone says nothing about role, expiry or restrictions.
async function report(token: string, epoch: string, manager: string, route: string | undefined, zone: string): Promise<number> {
  const tokenOwner = credentialOwner();
  const currentSession = () => currentDevice() === token && credentialEpoch() === epoch && credentialOwner() === tokenOwner
    && shownManager() === manager && managerHeaderFor("/assistant") === route && detectedZone() === zone;
  if (!currentSession()) return 0;
  const authContext = { token, tokenOwner, isAuthContextCurrent: currentSession };
  let identity: { current?: string; tokens?: Device[] };
  try {
    identity = await api("/auth/tokens", { ...authContext, timeout: 5000 });
  } catch (error) {
    if (error instanceof ApiError && (error.status === 401 || error.status === 403)) return Infinity;
    throw error;
  }
  const { current, tokens } = identity;
  if (typeof current !== "string" || !current.trim() || !Array.isArray(tokens)) return Infinity;
  const matching = tokens.filter(row => row.id === current);
  const device = matching[0];
  if (matching.length !== 1 || device.role !== "full" || device.kind !== "web"
    || device.revoked_at != null || device.expires_at != null || device.machine_id
    || (device.scopes != null && (!Array.isArray(device.scopes) || device.scopes.length))) return Infinity;

  // Web Locks order tabs. A short shared reservation also limits retries in
  // browsers without locks and after a failed or interrupted request.
  const key = "persona.timezone." + JSON.stringify([BASE, manager]);
  const scope = JSON.stringify([current, epoch, route, zone]);
  const write = async () => {
    if (!currentSession()) return 0;
    const now = Date.now();
    try {
      const last = JSON.parse(localStorage.getItem(key) || "null");
      if (last?.scope === scope && typeof last.until === "number" && last.until > now && last.until <= now + cooldown) {
        return last.ok === true ? Infinity : last.until;
      }
    } catch {
      // Storage can be blocked or contain a malformed reservation.
    }
    const reserve = (ok: boolean) => {
      try {
        localStorage.setItem(key, JSON.stringify({ scope, until: Date.now() + cooldown, ok }));
      } catch {
        // Cross-tab hints are optional. Never turn a successful PUT into a retry.
      }
    };
    reserve(false);
    await api("/assistant", {
      ...authContext, headers: route ? { [MANAGER_HEADER]: route } : undefined, skipManagerSelection: true,
      method: "PUT", timeout: 10_000, json: { timezone: zone },
    });
    if (currentSession()) reserve(true);
    return Infinity;
  };
  let entered = false;
  let signal: AbortSignal | undefined;
  try {
    if (!navigator.locks) return write();
    if (typeof AbortSignal !== "undefined" && typeof AbortSignal.timeout === "function") {
      signal = AbortSignal.timeout(15_000);
    }
    return await navigator.locks.request(key, { signal }, () => {
      entered = true;
      return write();
    });
  } catch (error) {
    // Only lock acquisition can fall back. Never replay the callback or race a timed-out lock.
    const name = error && typeof error === "object" && "name" in error ? error.name : undefined;
    if (entered || signal?.aborted || name === "TimeoutError" || name === "AbortError") throw error;
    return write();
  }
}

export function ensureBrowserTimezoneSynced(): Promise<void> {
  return syncBrowserTimezone();
}

export function timezoneSyncReady(): Promise<void> {
  return ensureBrowserTimezoneSynced();
}

export function syncBrowserTimezone(): Promise<void> {
  const token = currentDevice();
  const zone = detectedZone();
  if (!token || !zone) {
    latest.clear();
    return Promise.resolve();
  }
  const epoch = credentialEpoch();
  const manager = shownManager();
  const route = managerHeaderFor("/assistant");
  // The credential stays in memory. Publish the gate before any API work
  // can synchronously notify credential listeners.
  const key = JSON.stringify([token, epoch, manager, route, zone]);
  const previous = latest.get(manager);
  if (previous?.key === key && Date.now() < previous.retryAt) return previous.ready;
  const active = flights.get(key);
  if (active) return active;
  const ready: Promise<void> = Promise.resolve().then(() => report(token, epoch, manager, route, zone))
    .catch(() => Date.now() + cooldown)
    .then(retryAt => {
      flights.delete(key);
      const attempt = latest.get(manager);
      if (attempt?.ready === ready) attempt.retryAt = retryAt;
    });
  flights.set(key, ready);
  latest.set(manager, { key, ready, retryAt: Infinity });
  return ready;
}

export function startBrowserTimezoneSync(): void {
  if (started) return;
  started = true;
  onCredentialChange(() => { void syncBrowserTimezone(); });
  void syncBrowserTimezone();
}
