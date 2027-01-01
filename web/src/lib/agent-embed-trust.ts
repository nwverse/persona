// Browser-local remembered approvals for non-default `<agent-embed>` HTML paths.
// Kept out of `lib/agent-embed.ts` so the first-screen Markdown chunk pays 0 B; loaded only when
// `AgentEmbed.tsx` itself mounts on demand.
//
// Security boundaries:
// - Stored under `scopedKey` (`persona.feedCache.v1:...`), so `clearFeedCache()` on sign-out or
//   credential rotation automatically wipes every remembered path approval along with cached feeds.
// - Stores only normalized exact HTML file paths (`normalizeLocalPath`, `.html`/`.htm`) plus
//   `mid`, bounded to an LRU cap (`AGENT_EMBED_APPROVAL_MAX_ENTRIES`). Arbitrary directories are
//   never auto-trusted silently; each non-default file still requires one explicit user click.

import { feedCacheScope, scopedKey } from "./feed-cache";
import { normalizeLocalPath } from "./agent-embed";

const APPROVAL_STORAGE_NAME = "agent-embed-approved-v1";
const HTML_EXT_RE = /\.(?:html|htm)$/i;
export const AGENT_EMBED_APPROVAL_MAX_ENTRIES = 64;

function approvalStorageKey(scope: string | null): string | null {
  return scopedKey(scope, APPROVAL_STORAGE_NAME);
}

function approvalEntryKey(mid: string, path: string): string | null {
  const cleanMid = mid.trim();
  const normalized = normalizeLocalPath(path);
  if (!cleanMid || !normalized || !HTML_EXT_RE.test(normalized)) return null;
  return `${cleanMid}\0${normalized}`;
}

function readApprovalList(storageKey: string): string[] {
  if (typeof localStorage === "undefined") return [];
  try {
    const raw = localStorage.getItem(storageKey);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter((item): item is string => typeof item === "string" && item.includes("\0"));
  } catch {
    return [];
  }
}

function writeApprovalList(storageKey: string, list: string[]): void {
  if (typeof localStorage === "undefined") return;
  try {
    if (list.length === 0) localStorage.removeItem(storageKey);
    else localStorage.setItem(storageKey, JSON.stringify(list.slice(-AGENT_EMBED_APPROVAL_MAX_ENTRIES)));
  } catch {
    // Ignore storage quota / private-mode failures; in-memory approval still works for this render.
  }
}

/** Returns whether `(mid, path)` has a remembered explicit user approval under the current hub scope. */
export function isAgentEmbedPathApproved(mid: string, path: string, scope = feedCacheScope()): boolean {
  const storageKey = approvalStorageKey(scope);
  const entry = approvalEntryKey(mid, path);
  if (!storageKey || !entry) return false;
  return readApprovalList(storageKey).includes(entry);
}

/** Remembers an explicit user click approval for `(mid, path)` under the current hub scope. */
export function rememberAgentEmbedPathApproval(mid: string, path: string, scope = feedCacheScope()): boolean {
  const storageKey = approvalStorageKey(scope);
  const entry = approvalEntryKey(mid, path);
  if (!storageKey || !entry) return false;
  const list = readApprovalList(storageKey).filter((item) => item !== entry);
  list.push(entry);
  writeApprovalList(storageKey, list);
  return true;
}

/** Removes remembered `<agent-embed>` approvals for the given scope (or every scope when omitted). */
export function clearAgentEmbedPathApprovals(scope?: string | null): void {
  if (typeof localStorage === "undefined") return;
  try {
    if (scope !== undefined) {
      const storageKey = approvalStorageKey(scope);
      if (storageKey) localStorage.removeItem(storageKey);
      return;
    }
    const keys: string[] = [];
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k && k.endsWith(`:${APPROVAL_STORAGE_NAME}`)) keys.push(k);
    }
    for (const k of keys) localStorage.removeItem(k);
  } catch {
    // Ignore unavailable storage.
  }
}
