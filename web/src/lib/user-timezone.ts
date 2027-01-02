// The web client reports the browser's IANA time zone to the assistant profile, as the phone does on startup.
// The hub/manager bucket token history (GET /usage/days, /usage/hours) and date-prefixed conversation titles in the
// profile's zone (server/internal/assistant/zone.go), so without this a web-only owner on a machine set to UTC sees
// the Resources curve's "Now" point and the yearly heatmap's today on the hub's UTC day while their browser is on the
// next local day (UX review G16 date prefix, G22 Resources page). The server keeps a manually picked zone
// (timezone_picked) and ignores an empty value.
//
// Only the owner's own signed-in browser reports (#53178): an automated one may run in any zone, and a token's shape
// does not say what its session may change, so the hub's device list is asked first. The server applies the same rule
// to every write; this keeps the page from sending what would be refused.
import { api, ApiError, credentialOwner, isTemporaryViewSession, getToken, onCredentialChange } from "./api";

/** How long a failed report stands before a read may try again, and how long tabs share one tab's result. */
export const RETRY_MS = 60_000;
const WRITE_TIMEOUT_MS = 10_000;
const SHARED_KEY = "persona.timezoneReport";

/** done: saved. refused: this session may not report. failed: no answer, worth another try. superseded: another
 *  credential or zone took over before anything was sent. */
type Outcome = "done" | "refused" | "failed" | "superseded";
interface Attempt {
  owner: string;
  zone: string;
  settled: Promise<void>;
  outcome?: Outcome;
  /** When the outcome was reached, by this tab or the one that shared it. */
  at: number;
}
let latest: Attempt | null = null;
let started = false;

/** The browser's IANA zone (e.g. "Asia/Shanghai"), falling back to UTC when Intl is unavailable. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

function mayReport(): boolean {
  return navigator.webdriver !== true && Boolean(getToken()) && !isTemporaryViewSession();
}

/** Whether `attempt` is no longer the one to act for: a credential or zone replaced it, here or in another tab. */
function superseded(attempt: Attempt): boolean {
  return credentialOwner() !== attempt.owner || latest !== attempt;
}

/** The token a report verifies and writes with, named outright: another tab may store a new one at any moment, and
 *  that one's answer must not count for this one's device. */
type Credential = { token: string; tokenOwner: string };

/** This browser's credential id when the hub lists it as one of the owner's full devices. Anything else, the hub's own
 *  token (which names no device) among them, is null. */
async function ownDevice(credential: Credential): Promise<string | null> {
  try {
    const list = await api<{ current?: string; tokens?: { id: string; role?: string; expires_at?: string; revoked_at?: string }[] }>("/auth/tokens", credential);
    const own = list?.current ? list.tokens?.find((token) => token.id === list.current) : undefined;
    return own?.role === "full" && !own.expires_at && !own.revoked_at ? own.id : null;
  } catch (err) {
    if (refusal(err)) return null;
    throw err;
  }
}

function refusal(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 401 || err.status === 403);
}

const OUTCOMES = ["done", "refused", "failed"] as const;
type Shared = { device: string; zone: string; outcome: (typeof OUTCOMES)[number]; at: number };

/** What another tab of this browser reached for the same device and zone within RETRY_MS. A damaged entry is none. */
function sharedReport(device: string, zone: string): Shared | null {
  try {
    const kept = JSON.parse(localStorage.getItem(SHARED_KEY) ?? "null") as Shared | null;
    const age = Date.now() - (kept?.at ?? NaN);
    return kept?.device === device && kept.zone === zone && OUTCOMES.includes(kept.outcome) && age >= 0 && age < RETRY_MS ? kept : null;
  } catch {
    return null;
  }
}

/** One tab at a time. Without Web Locks (a hub opened over plain HTTP) only the kept result joins tabs; two reports
 *  that cross save once on the server. */
function oneTabAtATime<T>(run: () => Promise<T>): Promise<T> {
  const locks = (navigator as { locks?: LockManager }).locks;
  return locks ? locks.request(SHARED_KEY, { signal: AbortSignal.timeout(2 * WRITE_TIMEOUT_MS) }, run) as Promise<T> : run();
}

async function report(attempt: Attempt): Promise<{ outcome: Outcome; at: number }> {
  const credential: Credential = { token: getToken(), tokenOwner: attempt.owner };
  if (superseded(attempt)) return { outcome: "superseded", at: Date.now() };
  const device = await ownDevice(credential);
  if (superseded(attempt)) return { outcome: "superseded", at: Date.now() };
  if (!device) return { outcome: "refused", at: Date.now() };
  return oneTabAtATime(async () => {
    if (superseded(attempt)) return { outcome: "superseded", at: Date.now() };
    const shared = sharedReport(device, attempt.zone);
    if (shared) return shared;
    let outcome: Shared["outcome"] = "done";
    try {
      await api<unknown>("/assistant", { ...credential, method: "PUT", json: { timezone: attempt.zone }, timeout: WRITE_TIMEOUT_MS });
    } catch (err) {
      outcome = refusal(err) ? "refused" : "failed";
    }
    const reached: Shared = { device, zone: attempt.zone, outcome, at: Date.now() };
    try {
      localStorage.setItem(SHARED_KEY, JSON.stringify(reached));
    } catch {
      // Blocked storage: each tab reports for itself.
    }
    return reached;
  });
}

function start(owner: string, zone: string): Promise<void> {
  const attempt: Attempt = { owner, zone, settled: Promise.resolve(), at: 0 };
  latest = attempt;
  attempt.settled = report(attempt).catch(() => ({ outcome: "failed" as const, at: Date.now() })).then(({ outcome, at }) => {
    attempt.outcome = outcome;
    attempt.at = at;
    // A read that waited on a replaced credential goes out with the new one: wait for that one's report.
    return superseded(attempt) ? syncBrowserTimezone() : undefined;
  });
  return attempt.settled;
}

function retryDue(attempt: Attempt): boolean {
  const age = Date.now() - attempt.at;
  return attempt.outcome === "failed" && (age >= RETRY_MS || age < 0);
}

/**
 * Ordering gate for usage history reads: resolves once the sync for the CURRENT credential has settled.
 * Starts the sync on demand when the shell's post-render starter has not run yet: a lazy
 * Resources/Token Calendar chunk can issue its first usage read before `app-after-render` loads.
 */
export function ensureBrowserTimezoneSynced(): Promise<void> {
  return syncBrowserTimezone();
}

/** Readiness gate kept for existing callers/tests; delegates to the credential-aware ensure. */
export function timezoneSyncReady(): Promise<void> {
  return ensureBrowserTimezoneSynced();
}

/** Report this browser's zone for the current credential. Never rejects: the page works with the hub zone. Calls for
 *  the same credential and zone share one attempt; a failed one is tried again no sooner than RETRY_MS later. A changed
 *  credential (owner switch, even mid-request) or zone starts a fresh one. A session that may not report settles the
 *  gate at once, so usage reads take their own auth path. */
export function syncBrowserTimezone(): Promise<void> {
  const zone = browserTimeZone();
  if (!zone || !mayReport()) return Promise.resolve();
  const owner = credentialOwner();
  if (latest && latest.owner === owner && latest.zone === zone && !retryDue(latest)) return latest.settled;
  return start(owner, zone);
}

/** Start the one-time device sync from the post-render shell, and re-sync when the credential/owner changes
 *  (e.g. a fresh login after the shell first mounted, sign-out/sign-in, or an owner switch while a PUT is
 *  in flight). Safe to call once; an on-demand sync already started by a usage read is joined when it
 *  matches the current credential. */
export function startBrowserTimezoneSync(): void {
  if (started) return;
  started = true;
  void syncBrowserTimezone();
  onCredentialChange?.(() => {
    void syncBrowserTimezone();
  });
}
