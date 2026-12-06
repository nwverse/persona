import { BASE } from "./base";
import type { Machine } from "./types";

const storageKey = `persona.thumbNodeVersions${BASE ? `:${BASE}` : ""}`;
const pageEpoch = `v2-${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
let nodeVersions: Record<string, unknown> | undefined;
const pinnedEpochs = new Map<string, string>();

function readNodeVersions(): Record<string, unknown> {
  try {
    const stored: unknown = JSON.parse(localStorage.getItem(storageKey) ?? "null");
    if (stored && typeof stored === "object" && !Array.isArray(stored)) return stored as Record<string, unknown>;
  } catch { /* Fall back to the page epoch until the machine list arrives. */ }
  return {};
}

/** Keep the latest machine list's versions for a reload that renders before the hub replies. */
export function noteNodeVersions(machines: readonly Pick<Machine, "id" | "node_version">[]) {
  const next: Record<string, string> = Object.create(null);
  for (const { id, node_version } of machines) {
    if (node_version) next[id] = node_version;
  }
  nodeVersions = next;
  try {
    const json = JSON.stringify(next);
    if (localStorage.getItem(storageKey) !== json) localStorage.setItem(storageKey, json);
  } catch { /* The current page can still use the versions in memory. */ }
}

export function thumbEpoch(mid: string, stable: boolean): string {
  if (!stable) return pageEpoch;
  const pinned = pinnedEpochs.get(mid);
  if (pinned !== undefined) return pinned;
  const versions = nodeVersions ??= readNodeVersions();
  const version = Object.hasOwn(versions, mid) ? versions[mid] : undefined;
  const epoch = typeof version === "string" && version ? `v2-${version}` : pageEpoch;
  // A late machine update changes what the next page can use, keeping every URL already issued on this page reusable.
  pinnedEpochs.set(mid, epoch);
  return epoch;
}
