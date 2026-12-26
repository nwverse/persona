// @vitest-environment jsdom
// After rows of a chat went, the hub says which cards are left, and it settles that only after the rows changed.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { getFeedState, loadFeed, receiveFeedItems, rereadFeed, useFeed, type FeedItem } from "../../lib/feed";
import { noteConversation, resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import type { Item } from "../../lib/types";
import { useFeedReread } from "./useFeedReread";
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (minute: number) => new Date(Date.UTC(2026, 10, 1, 8, minute)).toISOString();
const row = (turn: number, id = `u${turn}`): Item => ({ id, seq: turn, role: "user", kind: "text", text: `Question ${turn}`, ts: at(turn) } as Item);
const task = (turn: number): FeedItem => ({ id: `t${turn}`, conversation: sid, at: at(turn), kind: "task", ref: `todo_${turn}`, causal_seq: turn, causal_epoch: 1 });
const notice = (turn: number): FeedItem => ({ ...task(turn), id: `n${turn}`, kind: "notice", ref: undefined, body: { text: "" }, after_item_id: `u${turn}`, turn_id: `u${turn}` });

let sid = "", runs = 0, cards: FeedItem[] = [], reads: string[] = [], answer: "at once" | "fails" | "never" = "at once", more: "none" | "fails" = "none";
let root: Root, held = false;
function Chat({ items, history }: { items: Item[]; history: string }) {
  held = useFeedReread(sid, false, { items, history }, useFeed((state) => state.feeds[sid]) ?? []);
  return null;
}
const show = (items: Item[], history = "h1") => act(async () => { root.render(<Chat items={items} history={history} />); await vi.advanceTimersByTimeAsync(1); });
const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
const page = () => (getFeedState().feeds[sid] ?? []).map((card) => card.id).join(" ");

beforeEach(async () => {
  vi.useFakeTimers();
  sid = `reread-${++runs}`; cards = []; reads = []; answer = "at once"; more = "none";
  setRoster({ managers: [{ id: "m1", name: "M", online: true, feed_tail: true }], default: "m1" });
  noteConversation(sid, "m1");
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (!url.pathname.endsWith("/feed")) return Response.json({});
    reads.push(url.searchParams.has("tail") ? "whole" : url.searchParams.has("pending_cursor") ? "pending" : "since");
    if (reads.at(-1) === "pending") throw new TypeError("offline");
    if (answer === "never") await new Promise(() => {});
    if (answer === "fails") throw new TypeError("offline");
    const since = url.searchParams.get("since"), body = JSON.stringify({ items: cards.filter((card) => !since || card.at > since), watermark: at(50), ...(more === "fails" ? { pending_cursor: "next" } : {}) });
    return { ok: true, status: 200, headers: new Headers(), text: async () => body, json: async () => JSON.parse(body) };
  }));
  root = createRoot(document.createElement("div"));
});
afterEach(() => { act(() => root.unmount()); resetRoster(); resetManagerChoice(); vi.useRealTimers(); vi.unstubAllGlobals(); });

/** A chat of three turns with these cards, open and read; nothing is read while nothing happens. */
async function open(...has: FeedItem[]) {
  cards = has;
  await loadFeed(sid);
  await show([row(1), row(2), row(3)]);
  await wait(20_000);
  expect(reads).toEqual(["whole"]);
  reads = [];
}

it("lets go of a task card, which names no row, though the hub settles the rewind after the first read", async () => {
  await open(task(1), task(3));
  await show([row(1), row(2)], "h1.r1");
  expect(page()).toBe("t1 t3");
  cards = [task(1)];
  await wait(2_100);
  expect(page()).toBe("t1");
  await wait(20_000);
  expect(reads).toEqual(["whole", "whole"]);
});

it("holds a notice of the turn that went until the hub has settled, and reads no more often than it takes", async () => {
  await open(notice(1), notice(3));
  await show([row(1), row(2)], "h1.r1");
  expect(held).toBe(true);
  await wait(5_000);
  expect([page(), held]).toEqual(["n1 n3", true]);
  cards = [notice(1)];
  await wait(5_100);
  expect([page(), held]).toEqual(["n1", false]);
  await wait(20_000);
  expect(reads).toEqual(["whole", "whole", "whole"]);
});

it("shows a notice again whose turn was only recorded anew: the hub has it still", async () => {
  await open(notice(1), notice(3));
  await show([row(1), row(2), row(3, "recorded-3")], "h2");
  await wait(10_200);
  expect([page(), held]).toEqual(["n1 n3", false]);
  await wait(20_000);
  expect(reads).toEqual(["whole", "whole", "whole"]);
});

it("lets go of the card of a turn that was made and taken back while the chat was not on screen", async () => {
  await open(task(1), task(2), task(4)); // pushed; its rows were never here
  cards = [task(1), task(2)];
  await show([row(1), row(2), row(3)], "h1.r1");
  await wait(20_000);
  expect([page(), reads.join(" ")]).toEqual(["t1 t2", "whole"]);
});

it("still reads after the hub settled when a queued row is taken up right after the rewind", async () => {
  await open(task(1), task(3));
  await show([row(1), row(2, "queued")], "h1.r1");
  await wait(200);
  await show([row(1), row(2)], "h1.r1");
  await wait(300);
  cards = [task(1)];
  await wait(20_000);
  expect(page()).toBe("t1");
  expect(reads.length).toBeLessThanOrEqual(4);
});

it("asks at once about a card that is pushed late for a row that went", async () => {
  await open(notice(1), notice(3));
  await show([row(1), row(2)], "h1.r1");
  cards = [notice(1)];
  await wait(20_000);
  reads = [];
  await act(async () => { receiveFeedItems([{ ...notice(3), id: "late" }]); await vi.advanceTimersByTimeAsync(10); });
  expect([page(), held, reads.join(" ")]).toEqual(["n1", false, "whole"]);
});

it("reads again after a read that failed", async () => {
  await open(task(1), task(3));
  await show([row(1), row(2)], "h1.r1");
  cards = [task(1)];
  answer = "fails";
  await wait(2_100);
  answer = "at once";
  await wait(20_000);
  expect([page(), reads.length]).toEqual(["t1", 3]);
});

it.each([["at once", 0], ["after the first read", 300]])("gets the hub's answer when the chat is opened again, though it was left %s, before the hub had settled", async (_, stayed) => {
  await open(task(1), task(3));
  await show([row(1), row(2)], "h1.r1");
  if (stayed) await wait(stayed);
  await act(async () => { root.unmount(); });
  root = createRoot(document.createElement("div"));
  cards = [task(1)];
  await wait(5_000);
  await loadFeed(sid);
  expect(page()).toBe("t1");
  expect(reads.at(-1)).toBe("whole");
});

it("does not hold a card for long when the hub does not answer", async () => {
  await open(notice(3));
  answer = "never";
  await show([row(1), row(2)], "h1.r1");
  expect(held).toBe(true);
  await wait(12_100);
  expect(held).toBe(false);
});

it("still owes the whole read after one that failed, and after one that was out when it was asked for", async () => {
  await open(task(1), task(3));
  answer = "fails";
  await rereadFeed(sid, false);
  answer = "at once"; cards = [task(1)];
  await loadFeed(sid);
  expect([page(), reads.join(" ")]).toEqual(["t1", "whole whole"]);
  // a later page of it fails
  cards = [task(1), task(3)];
  await loadFeed(sid); await rereadFeed(sid, false);
  expect(page()).toBe("t1 t3");
  cards = [task(1)]; more = "fails"; reads = [];
  await rereadFeed(sid, false);
  more = "none";
  await loadFeed(sid);
  expect([page(), reads.join(" ")]).toEqual(["t1", "whole pending whole"]);
  // two askers at once: the second one gets a whole read of its own
  reads = [];
  await Promise.all([rereadFeed(sid, false), rereadFeed(sid, false)]);
  expect(reads).toEqual(["whole", "whole"]);
});

it("keeps receipts, reports and reviews, which the newest cards come without", async () => {
  const receipt = { ...task(2), id: "r2", kind: "receipt" } as FeedItem;
  await open(task(1), receipt, task(3));
  cards = [task(1)];
  await rereadFeed(sid, false);
  expect(page()).toBe("t1 r2");
});
