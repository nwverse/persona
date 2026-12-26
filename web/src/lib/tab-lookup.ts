// A `/t/…` page whose tab is not among the rows the page has (a paged hub pushes only active and pinned summaries):
// ask the hub once for that machine's sessions before saying the tab is gone.
import { useEffect, useState } from "react";
import { ApiError, api } from "./api";
import { resolveTab } from "./herdr-tree";
import type { Session } from "./types";

export interface TabRoute { mid: string; space: string; slot: string; sid?: string }

export type TabLookup = { state: "idle" } | { state: "asking" } | { state: "found"; mid: string; sid: string } | { state: "missing" };

export const tabLookupKey = (r: TabRoute) => `${r.mid}\u0000${r.space}\u0000${r.slot}\u0000${r.sid ?? ""}`;

type Page = { sessions?: Session[] | null; next_cursor?: string };
const MAX_PAGES = 20;
const readPage = (r: TabRoute, cursor?: string) => {
  const q = new URLSearchParams({ machine_id: r.mid, group: r.space, limit: "200" });
  if (cursor) q.set("cursor", cursor);
  return api<Page>(`/sessions?${q}`);
};

/** Looks the tab up in the hub's list of its machine and space (every page of it; a hub without paging sends all). */
export async function lookupTab(r: TabRoute, read: (r: TabRoute, cursor?: string) => Promise<Page> = readPage): Promise<TabLookup> {
  const rows: Session[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < MAX_PAGES; i++) {
    const page = await read(r, cursor);
    rows.push(...(page.sessions ?? []).filter((s) => s.machine_id === r.mid));
    cursor = page.next_cursor;
    if (!cursor) break;
  }
  const pane = resolveTab(rows, r);
  return pane ? { state: "found", mid: pane.machine_id, sid: pane.session_id } : { state: "missing" };
}

/** Waits before asking again after a request that failed; the last one repeats. */
const RETRY_MS = [1_000, 2_000, 5_000, 10_000, 15_000];

/** The hub answered and would answer the same again. Any other failure (no network, a timeout, a hub that is busy or
 *  restarting, a list that moved while it was read) says nothing about the tab. */
const refused = (e: unknown) => e instanceof ApiError && [400, 403, 404, 410].includes(e.status);

/** While `need` (the list is in and the tab is not on it), the hub's answer for the route; idle otherwise. A request
 *  that fails is not an answer (#42348): it stays `asking` and is made again after a wait, or at once when the network is
 *  back or the page is looked at again. */
export function useTabLookup(route: TabRoute | undefined, need: boolean): TabLookup {
  const key = route ? tabLookupKey(route) : "";
  const [result, setResult] = useState<{ key: string; lookup: TabLookup }>({ key: "", lookup: { state: "idle" } });
  useEffect(() => {
    if (!route || !need) return;
    let live = true;
    let failures = 0;
    let waiting: ReturnType<typeof setTimeout> | undefined;
    const ask = () => {
      clearTimeout(waiting);
      waiting = undefined;
      lookupTab(route).then((lookup) => live && setResult({ key, lookup }), (e) => {
        if (!live) return;
        if (refused(e)) setResult({ key, lookup: { state: "missing" } });
        else waiting = setTimeout(ask, RETRY_MS[Math.min(failures++, RETRY_MS.length - 1)]);
      });
    };
    const back = () => { if (waiting !== undefined && document.visibilityState === "visible") ask(); };
    setResult({ key, lookup: { state: "asking" } });
    ask();
    window.addEventListener("online", back);
    document.addEventListener("visibilitychange", back);
    return () => {
      live = false;
      clearTimeout(waiting);
      window.removeEventListener("online", back);
      document.removeEventListener("visibilitychange", back);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, need]);
  if (!route || !need) return { state: "idle" };
  return result.key === key ? result.lookup : { state: "asking" };
}
