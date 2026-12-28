// Search in chat over the whole session: the hub asks the session's own computer to search every turn of
// it (`GET /api/v1/sessions/content-search` with `session_id` and `machine_id`, docs/protocol/protocol.md "Cross-device
// session content search"), so a hit in a turn this page has not loaded is found without paging back to it. Loaded
// only by the search panel (ChatSearch.tsx), off the first screen.
import { api } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import type { ChatSearchHit, ChatSearchResults } from "./chat-search";

/** What the session's computer found. `whole`: every turn was searched; otherwise only the loaded turns are certain. */
export interface RemoteChatSearch {
  hits: ChatSearchHit[];
  whole: boolean;
  truncated: boolean;
}

interface WireHit { item_id?: string; seq?: number; segment?: string; role?: string; snippet?: string; ranges?: [number, number][] }
interface WireSession { session_id?: string; machine_id?: string; partial?: boolean; more_hits?: number; hits?: WireHit[] }
interface WireReply { results?: WireSession[]; computers?: { machine_id?: string; status?: string }[]; scoped?: boolean }

/** The wire answer as search hits: only this session's, only hits `session.items` can land on (an item id and a seq). */
export function remoteHits(reply: WireReply, mid: string, sid: string): RemoteChatSearch {
  const computer = reply.computers?.find((c) => c.machine_id === mid);
  const sessions = (reply.results ?? []).filter((s) => s.session_id === sid && (s.machine_id ?? mid) === mid);
  const hits: ChatSearchHit[] = [];
  let whole = computer?.status === "searched";
  let truncated = false;
  for (const s of sessions) {
    if (s.partial) whole = false;
    if ((s.more_hits ?? 0) > 0) truncated = true;
    for (const h of s.hits ?? []) {
      if (!h.item_id || !Number.isSafeInteger(h.seq) || h.segment || typeof h.snippet !== "string") {
        whole = false; // an older segment of a continued thread: found, but not somewhere the chat can go
        continue;
      }
      const ranges = (h.ranges ?? []).filter((r) => Array.isArray(r) && r[0] >= 0 && r[1] > r[0] && r[1] <= h.snippet!.length);
      hits.push({ itemId: h.item_id, seq: h.seq, category: h.role === "tool" ? "tool_output" : "text", snippet: h.snippet, ranges });
    }
  }
  return { hits, whole, truncated };
}

/** Asks the hub to search the whole session. Rejects when the hub or the computer cannot (the panel then says only
 *  what is loaded was searched). `manager`: the one that carries the computer; the route goes by the request, not by
 *  machine_id. */
export async function searchWholeSession(mid: string, sid: string, query: string, manager?: string, signal?: AbortSignal): Promise<RemoteChatSearch> {
  const params = new URLSearchParams({ query: query.trim(), session_id: sid, machine_id: mid, include_tools: "1", limit: "1", budget_ms: "5000" });
  const reply = await api<WireReply>(`/sessions/content-search?${params}`, { signal, ...(manager && { headers: { [MANAGER_HEADER]: manager } }) });
  // `scoped`: the manager knew session_id. One from before it answers across sessions, which says nothing of this one.
  if (!reply || reply.scoped !== true || !Array.isArray(reply.computers) || !reply.computers.some((c) => c.machine_id === mid)) throw new Error("session search unavailable");
  return remoteHits(reply, mid, sid);
}

/** The loaded turns' hits first (they carry the finer categories), then the hub's on other items: one may be loaded, but
 *  cut here where the computer read its full text. */
export function mergeRemoteHits(local: ChatSearchResults, remote: RemoteChatSearch | undefined, limit: number): ChatSearchResults {
  if (!remote) return local;
  const seen = new Set(local.hits.map((h) => h.itemId));
  const extra = remote.hits.filter((h) => !seen.has(h.itemId));
  const hits = [...local.hits, ...extra];
  return { hits: hits.slice(0, limit), truncated: local.truncated || remote.truncated || hits.length > limit };
}
