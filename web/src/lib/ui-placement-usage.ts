import { api, ApiError, credentialOwner } from "./api";
import { installPlacementCounter } from "./ui-placement-activation";
import { webUIPlacementScope } from "./ui-placements-projection";
import type { UIPlacementUsageBatch, UIPlacementUsageBucket, UIPlacementUsagePolicy } from "./ui-placement-usage-wire";
import { uIPlacementID, uIPlacementRegionID, type UIPlacementOwnerRef } from "./ui-placements-wire";

type Policy = UIPlacementUsagePolicy;
type Owner = UIPlacementOwnerRef;
type Source = {
  owner: Owner;
  credential: ReturnType<typeof credentialOwner>;
  path: string;
  buckets: Map<string, UIPlacementUsageBucket>;
  policy?: Policy;
  reading: number;
  saving: boolean;
  failed: boolean;
  timer?: ReturnType<typeof setTimeout>;
};

const sources = new Map<Owner["kind"], Source>();
const listeners = new Set<() => void>();
let snapshot: readonly { owner: Owner; policy?: Policy; saving: boolean; failed: boolean }[] = [];
export function usageSnapshot() { return snapshot; }
export function subscribeUsage(fn: () => void) {
  listeners.add(fn);
  return () => { listeners.delete(fn); };
}

function publish() {
  snapshot = [...sources.values()].map(({ owner, policy, saving, failed }) => ({ owner, policy, saving, failed }));
  listeners.forEach((fn) => fn());
}

function sameOwner(a: Owner | undefined, b: Owner) {
  return a?.kind === b.kind && a.hub_scope === b.hub_scope && a.manager_id === b.manager_id;
}

function live(s: Source) {
  return sources.get(s.owner.kind) === s && s.credential === credentialOwner();
}

function discard(s: Source) {
  if (s.timer !== undefined) clearTimeout(s.timer);
  s.timer = undefined;
  s.buckets.clear();
}

function accept(s: Source, p: Policy) {
  if (!sameOwner(p?.owner, s.owner) || !Number.isSafeInteger(p.generation) || p.generation < 1 || typeof p.enabled !== "boolean") {
    throw new Error("Invalid placement usage policy");
  }
  if (!p.enabled || s.policy?.generation !== p.generation) discard(s);
  s.policy = p;
  s.failed = false;
}

async function refresh(s: Source) {
  if (!live(s) || s.saving) return;
  const request = ++s.reading;
  try {
    const policy = await api<Policy>(s.path, {
      skipManagerSelection: true, passiveReport: true, priority: "low", isAuthContextCurrent: () => live(s),
    });
    if (live(s) && request === s.reading) accept(s, policy);
  } catch {
    if (!live(s) || request !== s.reading) return;
    discard(s);
    s.policy = undefined;
    s.failed = true;
  }
  if (live(s) && request === s.reading) publish();
}

export function refreshUsage() {
  for (const s of sources.values()) void refresh(s);
}

// Use the exact policy displayed when the owner clicked, including for a clear while disabled.
export async function changeUsage(policy: Policy, enabled: boolean | "clear"): Promise<boolean> {
  const s = sources.get(policy.owner.kind);
  if (!s || !live(s) || s.saving || s.policy?.generation !== policy.generation || !sameOwner(policy.owner, s.owner)) return false;
  ++s.reading;
  s.saving = true;
  discard(s);
  publish();
  try {
    const result = await api<Policy>(s.path, {
      method: enabled === "clear" ? "DELETE" : "PATCH",
      json: enabled === "clear" ? policy : { ...policy, enabled },
      skipManagerSelection: true, timeout: 10_000, isAuthContextCurrent: () => live(s),
    });
    if (!live(s) || result.generation <= policy.generation) throw new Error("Stale placement usage policy");
    accept(s, result);
    return true;
  } catch {
    if (live(s)) {
      s.policy = undefined;
      s.failed = true;
    }
    return false;
  } finally {
    s.saving = false;
    if (live(s)) publish();
  }
}

async function flush(s: Source, keepalive = false) {
  const policy = s.policy;
  const buckets = [...s.buckets.values()];
  discard(s); // A second lifecycle event cannot send the same increments again.
  if (!policy?.enabled || !buckets.length || s.saving || !live(s)) return;
  const body: UIPlacementUsageBatch = { owner: s.owner, generation: policy.generation, buckets };
  try {
    await api<void>(s.path, {
      method: "POST", json: body, keepalive, priority: "low", passiveReport: true,
      skipManagerSelection: true, timeout: 5_000, isAuthContextCurrent: () => live(s),
    });
  } catch (err) {
    // Never replay a sum after an uncertain commit. Re-read only the control state.
    if (err instanceof ApiError && err.status === 409 && live(s) && s.policy?.generation === policy.generation) {
      discard(s);
      s.policy = undefined;
      publish();
      void refresh(s);
    }
  }
}

function flushHidden() {
  for (const s of sources.values()) void flush(s, true);
}

function visibilityChanged() {
  if (document.visibilityState === "hidden") flushHidden();
  else refreshUsage();
}

function connect(kind: Owner["kind"], owner?: Owner) {
  const previous = sources.get(kind);
  if (previous && owner && sameOwner(previous.owner, owner) && live(previous)) return;
  if (previous) {
    discard(previous);
    sources.delete(kind);
  }
  if (!owner || owner.kind !== kind) return;
  const prefix = kind === "hub_public" ? "" : `/managers/${encodeURIComponent(owner.manager_id)}`;
  const s: Source = {
    owner, credential: credentialOwner(), path: `${prefix}/navigation/placements/usage`,
    buckets: new Map(), reading: 0, saving: false, failed: false,
  };
  sources.set(kind, s);
  void refresh(s);
}

export function connectUsage(shared?: Owner, personal?: Owner) {
  const currentShared = sources.get("hub_public");
  const currentPersonal = sources.get("assistant_private");
  const active = sources.size > 0;
  connect("hub_public", shared);
  connect("assistant_private", personal);
  if (currentShared === sources.get("hub_public") && currentPersonal === sources.get("assistant_private")) return;
  if (!active && sources.size) {
    document.addEventListener("visibilitychange", visibilityChanged);
    window.addEventListener("pagehide", flushHidden);
    window.addEventListener("pageshow", refreshUsage);
  } else if (active && !sources.size) {
    document.removeEventListener("visibilitychange", visibilityChanged);
    window.removeEventListener("pagehide", flushHidden);
    window.removeEventListener("pageshow", refreshUsage);
  }
  installPlacementCounter(sources.size ? (form, region, id, surface) => {
    const s = sources.get(region === "core/composer.saved-prompts" ? "assistant_private" : "hub_public");
    if (!s || !s.policy?.enabled || s.saving || !live(s) || !id || id.length > 256 || region.length > 128) return;
    const day = new Date().toISOString().slice(0, 10);
    const scope = webUIPlacementScope(form);
    const key = JSON.stringify([day, scope, region, id]);
    const bucket = s.buckets.get(key) ?? {
      day, scope, region_id: uIPlacementRegionID(region), id: uIPlacementID(id), direct: 0, overflow: 0,
    };
    bucket[surface]++;
    s.buckets.set(key, bucket);
    if (s.buckets.size >= 64 || bucket[surface] === 65535) {
      void flush(s);
    } else {
      s.timer ??= setTimeout(() => void flush(s), 60_000);
    }
  } : undefined);
  publish();
}
