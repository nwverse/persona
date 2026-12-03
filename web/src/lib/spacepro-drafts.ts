import { isSpaceProGateway } from "./spacepro-session";
import { setWindowDraftWriter } from "./draft-persistence";

const path = "/__workspace/drafts";
const draftKey = /^(?:draft|quote):[^\u0000-\u001f\u007f]{1,1024}$/u;
const savedValues = new Map<string, string>();
const changes = new Map<string, { value: string | null; changedAt: number }>();
let lastChange = 0;

function workspace() {
  return isSpaceProGateway() && !/^\/(?:screen|admin|public-share)(?:\/|$)/.test(location.pathname);
}

/** Populate only composer text and quote entries before a newly opened workspace mounts its editors. */
export async function restoreSpaceProDrafts(): Promise<void> {
  if (!workspace()) return;
  setWindowDraftWriter(persistSpaceProDraft);
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 1500);
  try {
    const response = await fetch(path, { cache: "no-store", credentials: "same-origin", redirect: "error", signal: controller.signal });
    if (!response.ok) return;
    const saved: unknown = await response.json();
    if (!saved || typeof saved !== "object" || Array.isArray(saved)) return;
    savedValues.clear();
    // A concurrent window may have sent and removed a draft since this window's last reload.
    for (let i = localStorage.length - 1; i >= 0; i--) {
      const key = localStorage.key(i);
      if (key && draftKey.test(key) && !Object.hasOwn(saved, key) && !changes.has(key)) localStorage.removeItem(key);
    }
    for (const [key, value] of Object.entries(saved)) {
      if (!draftKey.test(key) || typeof value !== "string" || changes.has(key)) continue;
      savedValues.set(key, value);
      try { localStorage.setItem(key, value); } catch { /* Continue restoring drafts that still fit. */ }
    }
  } catch {
    // A locked keystore or full browser storage must not delay or break the ordinary workspace.
  } finally {
    clearTimeout(timeout);
  }
}

/** Mirror the official composer's completed localStorage writes. Session cookies remain private to the browser. */
export function persistSpaceProDraft(key: string, storage: Pick<Storage, "getItem"> | null): void {
  if (!workspace() || !draftKey.test(key)) return;
  let value: string | null;
  try { value = storage?.getItem(key) ?? null; } catch { return; }
  const prior = changes.get(key);
  if ((prior ? prior.value : savedValues.get(key) ?? null) === value) return;
  // Preserve edit order even when a close/visibility save overtakes an earlier asynchronous request.
  const changedAt = Math.max(lastChange + 1, Math.floor((performance.timeOrigin + performance.now()) * 1000));
  lastChange = changedAt;
  const change = { value, changedAt };
  changes.set(key, change);
  const body = JSON.stringify({ key, ...change });
  const send = async (retry: boolean): Promise<void> => {
    if (changes.get(key) !== change) return;
    try {
      const response = await fetch(path, {
        method: "POST", headers: { "Content-Type": "application/json" }, body, redirect: "error",
        credentials: "same-origin", keepalive: body.length * 3 < 60_000,
      });
      if (!response.ok && response.status >= 500 && retry) throw new Error("storage unavailable");
      if (response.ok && changes.get(key) === change) {
        if (value === null) savedValues.delete(key); else savedValues.set(key, value);
      }
    } catch {
      if (retry) { setTimeout(() => { void send(false); }, 300); return; }
    }
    if (changes.get(key) === change) changes.delete(key);
  };
  void send(true);
}
