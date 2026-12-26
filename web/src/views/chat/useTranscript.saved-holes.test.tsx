// @vitest-environment jsdom
// A main chat's copy saved before copies said they are whole (#42166) can miss turns in between, and nothing in it tells.
// It is there to read while the hub cannot be asked. It is never continued, saved again, or taken for the whole chat.
import { IDBFactory } from "fake-indexeddb";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { listenSession } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";

interface Pending { path: string; resolve: (page: ItemsPage) => void; reject: (reason: Error) => void }
const calls: Pending[] = [];
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => new Promise((resolve, reject) => calls.push({ path, resolve, reject })),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, next: Listener) => { listener = next; return () => { listener = undefined; }; },
  send: () => {},
}));

import { clearMemoryPages, feedCacheScope, readFeedCache, writeFeedCache, type FeedCache } from "../../lib/feed-cache";
import { resetManagerChoice } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { resetStalePullsForTests, useTranscript, type Transcript } from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let signIns = 0, root: Root, shown: Transcript, scope: string, following = true;
const item = (id: string, seq: number, role: Item["role"] = "assistant", more: Partial<Item> = {}): Item => ({ id, seq, role, kind: "text", text: id, ts: "2026-11-15T10:00:00Z", ...more });
/** Turn n: its question on line 10n, its answer on the next. */
const turns = (...ns: number[]) => ns.flatMap((n) => [item(`q${n}`, n * 10, "user"), item(`a${n}`, n * 10 + 1)]);
const ids = (items: Item[] | undefined = shown.items) => items?.map((row) => row.id).join(" ");
const names = (...ns: number[]) => ids(turns(...ns));

function Probe({ sid, updatedAt }: { sid: string; updatedAt?: string }) {
  shown = useTranscript("m", sid, { cache: sid === "main" ? { scope, manager: "", main: true } : undefined, updatedAt, isFollowing: () => following });
  return null;
}
const open = (sid = "main", updatedAt?: string) => act(async () => root.render(<Probe sid={sid} updatedAt={updatedAt} />));
const tick = (ms = 5) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });
async function until(check: () => boolean) {
  for (let i = 0; i < 500; i++) { if (check()) return; await tick(); }
  throw new Error(`not met: ${ids()} | ${calls.map((call) => call.path).join(" ")}`);
}
const answer = (page: ItemsPage) => act(async () => calls.pop()!.resolve(page));
const fail = () => act(async () => calls.pop()!.reject(new Error("offline")));
const newest = (...ns: number[]): ItemsPage => ({ history: "h", items: turns(...ns), to_seq: ns.at(-1)! * 10 + 1, has_more: true });
const saved = async (sid = "main") => (await import("../../lib/feed-cache-idb")).readFeedCachePage(scope, "m", sid, () => true);
/** What is saved comes to be exactly these rows, and says that none is missing. */
async function savesOnly(rows: string, sid = "main") {
  let page = await saved(sid);
  for (let i = 0; i < 300 && ids(page?.items) !== rows; i++) { await tick(10); page = await saved(sid); }
  expect([ids(page?.items), page?.whole]).toEqual([rows, true]);
  return page!;
}
/** What the version before leaves: turns 4 to 12 are missing. */
async function leave(items = turns(1, 2, 3, 13, 14), sid = "main") {
  const page: FeedCache = { machineID: "m", sessionID: sid, items, hasMore: false, history: "h", coveredSeq: items.at(-1)!.seq, updatedAt: Date.now(), timelineKey: "r" };
  expect(await (await import("../../lib/feed-cache-idb")).writeFeedCachePage(scope, page)).toBe(true);
  if (sid === "main") expect(writeFeedCache(scope, page)).toBe(true);
  clearMemoryPages();
}
/** Opens the chat while the hub is away: all of the old copy is there to read. */
async function openAway() {
  await open();
  await until(() => calls.length === 1);
  await fail();
  await until(() => ids() === names(1, 2, 3, 13, 14));
}
const elsewhere = async () => { await open("other"); await until(() => calls.length > 0); await answer({ history: "o", items: turns(1), to_seq: 11, has_more: false }); calls.length = 0; };
const reload = async () => { await act(async () => root.unmount()); clearMemoryPages(); calls.length = 0; root = createRoot(document.createElement("div")); await open(); await until(() => calls.length > 0); };
const older = async () => { await act(async () => { void shown.loadEarlier(); }); return calls.at(-1)?.path; };

beforeEach(async () => {
  vi.stubGlobal("indexedDB", new IDBFactory());
  resetStalePullsForTests(); resetManagerChoice();
  Object.assign(getState(), { assistant: null });
  localStorage.clear();
  localStorage.setItem("persona.token", `test-credential-${++signIns}`);
  clearMemoryPages(); scope = feedCacheScope()!; following = true;
  await vi.dynamicImportSettled();
  await (await import("../../lib/feed-cache-sync")).clearFeedCacheSync();
  calls.length = 0;
  root = createRoot(document.createElement("div"));
});
afterEach(async () => { await act(async () => root.unmount()); localStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("gives way to the newest page once the hub is back, on screen and in what is saved", async () => {
  await leave();
  await openAway();
  await tick(60);
  expect(ids((await saved())?.items)).toBe(names(1, 2, 3, 13, 14)); // kept until there is something better
  act(() => { void shown.refresh!(); });
  expect(calls.at(-1)!.path).not.toContain("after_seq");
  await answer(newest(14, 15));
  expect(ids()).toBe(names(14, 15));
  expect(await older()).toContain("before_seq=140");
  await answer({ history: "h", items: turns(12, 13), to_seq: 131, has_more: true });
  await savesOnly(names(12, 13, 14, 15));
  await reload();
  expect(calls.at(-1)!.path).toContain("after_seq=151"); // from here on it is continued
  await answer({ history: "h", items: turns(16), from_seq: 151, to_seq: 161 });
  await until(() => ids() === names(12, 13, 14, 15, 16));
  expect(shown.hasMore).toBe(true);
});

it("stays on screen under someone who reads further up, and is not saved again", async () => {
  await leave();
  await openAway();
  following = false;
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  expect(ids()).toBe(names(1, 2, 3, 13, 14, 15));
  expect(shown.hasMore).toBe(false);
  expect((await savesOnly(names(14, 15))).hasMore).toBe(true);
  await elsewhere();
  await open();
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
});

it("gives way as well when the hub's first word comes over the socket", async () => {
  await leave();
  await openAway();
  await act(async () => listener!.items!({ ...newest(14, 15), from_seq: 139 } as never));
  await until(() => ids() === names(14, 15));
  expect(shown.hasMore).toBe(true);
  await savesOnly(names(14, 15));
});

it("gives way when it was kept back as outdated and shown because the hub was away", async () => {
  await leave();
  await openAway();
  await elsewhere();
  await open("main", new Date(Date.now() + 20 * 60_000).toISOString());
  expect(ids()).toBe("");
  await until(() => calls.length > 0);
  await fail();
  await until(() => ids() === names(1, 2, 3, 13, 14));
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  expect(ids()).toBe(names(14, 15));
  await savesOnly(names(14, 15));
});

it("is not continued by what comes in after it", async () => {
  await leave();
  await openAway();
  await act(async () => listener!.items!({ history: "h", items: turns(16), from_seq: 155, to_seq: 161 } as never)); // turn 15 is missing: it is asked for
  await until(() => calls.length > 0);
  expect(calls.at(-1)!.path).not.toContain("after_seq");
  await answer(newest(15, 16));
  expect(ids()).toBe(names(15, 16));
  await savesOnly(names(15, 16));
});

// The hub counts rounds as questions the page does not, and a report's turn is kept from where its work began: the newest
// two turns of the copy reach back over the hole.
const round = (n: number) => [item(`r${n}`, n * 10, "user", { client_msg_id: `segment-once:relay-${n}`, source: { kind: "supervision" } as Item["source"], injected: { kind: "system", state: "supervise", line: "x" } as Item["injected"] }), item(`a${n}`, n * 10 + 1)];
const launch = [item("q1", 10, "user"), item("launch", 11, "assistant", { kind: "tool_use", tool_name: "Agent", tool_use_id: "call", tool_input: {} }), item("a1", 12)];
const report = [item("q13", 130, "user"), item("report", 131, "user", { task: { kind: "agent", status: "completed", tool_use_id: "call" } as Item["task"], wake: true }), item("a13", 132)];
it.each([
  ["background rounds", [...turns(1, 2, 3), ...round(12), ...round(13), ...turns(14)]],
  ["a report", [...launch, ...turns(2, 3), ...report, ...turns(14)]],
])("does not pass for the newest two turns with %s in it", async (_, items) => {
  await leave(items);
  expect(ids(readFeedCache(scope)?.items)).toMatch(/^q[13] /); // over the hole
  await open();
  expect(ids()).toMatch(/^q[13] /); // there at once, as ever
  await until(() => calls.length === 1);
  expect(calls[0].path).not.toContain("after_seq");
  await answer(newest(14, 15));
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
  await savesOnly(names(14, 15));
});

it("an Agent chat's copy never had the fault: it is continued", async () => {
  await leave(turns(1, 2, 3, 4), "agent");
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(1, 2, 3, 4));
  expect(calls[0].path).toContain("after_seq=41");
  await answer({ history: "h", items: turns(5), from_seq: 41, to_seq: 51 });
  await until(() => ids() === names(1, 2, 3, 4, 5));
  expect((await savesOnly(names(1, 2, 3, 4, 5), "agent")).hasMore).toBe(false);
});
