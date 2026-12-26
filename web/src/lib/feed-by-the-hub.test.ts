// Which cards a chat has is the hub's to say. A model of its side (server/internal/db/feed_causal.go: a counter and an epoch
// on every card, a fence at a clear; conversation_branches.go: the cards of a turn that was taken back) against the page's feed.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { getFeedState, loadFeed, rereadFeed, type FeedItem } from "./feed";
import { noteConversation, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster } from "./managers";
import { connect, disconnect, reset } from "./store";

let socket: { onmessage?: (message: { data: string }) => void };
beforeEach(() => {
  vi.stubGlobal("localStorage", { getItem: () => "tok" });
  vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
  vi.stubGlobal("WebSocket", class { constructor() { socket = this as typeof socket; } close() {} });
  connect();
});
afterEach(() => { disconnect(); reset(); resetRoster(); resetManagerChoice(); vi.unstubAllGlobals(); });

/** A hub with one chat, and what the page does when it hears of what happens there: a chat that is not open gets the pushes alone. `whole`: its reads give the newest cards whole. */
function chat(id: string, whole = true) {
  let clock = 0, counter = 0, epoch = 1, online = true, open = false;
  let fence = { epoch: 0, counter: 0, at: "" };
  const cards: FeedItem[] = [], archived = new Set<string>();
  const time = () => new Date(Date.UTC(2026, 10, 1, 8, 0, ++clock)).toISOString();
  const has = () => cards.filter((card) => !archived.has(card.id) && card.causal_epoch! >= fence.epoch && card.causal_seq! > fence.counter && card.at > fence.at);
  const push = (card: FeedItem) => { if (online) socket.onmessage?.({ data: JSON.stringify({ type: "assistant_feed", item: card, manager: "m1" }) }); };
  setRoster({ managers: [{ id: "m1", name: "M", online: true, feed_tail: whole }], default: "m1" });
  noteConversation(id, "m1");
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost"), since = url.searchParams.get("since");
    if (!url.pathname.endsWith("/feed")) return Response.json({});
    if (!online) throw new TypeError("offline");
    return Response.json({ items: has().filter((card) => !since || card.at > since), watermark: new Date(Date.UTC(2026, 10, 1, 8, 0, clock)).toISOString(),
      ...(url.searchParams.has("tail") ? {} : { next_cursor: "" }), ...(fence.at ? { clear_floor_at: fence.at, clear_floor_seq: fence.counter + 1000 } : {}) });
  }));
  const ids = (list: readonly FeedItem[]) => list.map((card) => card.id).sort((a, b) => Number(a) - Number(b));
  return {
    hub: () => ids(has()),
    page: () => ids(getFeedState().feeds[id] ?? []),
    read: () => { open = true; return loadFeed(id); },
    card() { cards.push({ id: String(++counter), conversation: id, at: time(), kind: "task", ref: `todo_${counter}`, body: {}, causal_seq: counter, causal_epoch: epoch }); push(cards.at(-1)!); },
    /** An older card changed, such as a draft whose reply went out: the hub pushes it, from before a clear or a turn that was taken back, too. */
    again(pick: number) { if (cards.length) push({ ...cards[pick % cards.length], body: { sent_at: "now" } }); },
    clear() { fence = { epoch: ++epoch, counter, at: time() }; clock++; },
    /** The last cards' turn is taken back. The rows change first; which cards went is settled after the page's first read, and
     *  the page reads once more after that (useFeedReread). */
    async rewind(taken: number) {
      if (open && online) await rereadFeed(id, false);
      if (taken) for (const card of cards.filter(({ id }) => !archived.has(id)).slice(-taken)) archived.add(card.id);
      epoch++;
      if (open && online) await rereadFeed(id, false);
    },
    async connected(now: boolean) { online = now; if (open && online) await rereadFeed(id, false); },
    get online() { return online; },
  };
}

it.each([true, false])("a chat that is not open here is cleared, goes on, is rewound and goes on; then it is opened (whole reads: %s)", async (whole) => {
  const one = chat(`closed-${whole}`, whole);
  one.card(); one.clear(); one.card(); await one.rewind(0); one.card();
  await one.read();
  expect(one.page()).toEqual(["2", "3"]);
});

it.each([true, false])("an open chat is rewound, goes on for a turn and is cleared (whole reads: %s)", async (whole) => {
  const one = chat(`open-${whole}`, whole);
  await one.read();
  one.card(); await one.rewind(0); one.card(); one.clear();
  await one.read(); one.card();
  expect(one.page()).toEqual(["3"]);
});

it.each([true, false])("a chat that is not open here is cleared, goes on and is cleared again; then it is opened (whole reads: %s)", async (whole) => {
  const one = chat(`twice-${whole}`, whole);
  one.card(); one.clear(); one.card(); one.card(); one.clear();
  await one.read();
  expect(one.page()).toEqual([]);
});

it("the cards of a turn that was taken back go, and stay away when one is pushed again", async () => {
  const one = chat("taken-back");
  one.card(); one.card(); await one.read();
  await one.rewind(1);
  expect(one.page()).toEqual(["1"]);
  one.again(1);
  expect(one.page()).toEqual(["1"]);
  one.again(0);
  expect(one.page()).toEqual(["1"]);
});

it("shows exactly the hub's cards after 1,500 random courses of a chat", async () => {
  let state = 7;
  const random = (below: number) => { state = (state * 1103515245 + 12345) % 2147483648; return Math.floor(state / 65536) % below; };
  const lacks: string[] = [], hasMore: string[] = [];
  for (let run = 0; run < 1500; run++) {
    const whole = run % 3 !== 0, one = chat(`random-${run}`, whole), log: string[] = [];
    const step = async (name: string, act: () => unknown) => { log.push(name); await act(); };
    if (random(2)) await step("opened", one.read);
    for (let left = 4 + random(7); left > 0; left--) {
      const what = random(11);
      if (what < 4) await step("card", one.card);
      else if (what < 6) { await step("clear", one.clear); if (one.online && random(2)) await step("read", one.read); }
      else if (what < 7) await step("rewind", () => one.rewind(whole ? random(3) : 0)); // an older manager's reads do not say what went
      else if (what < 8) await step("pushed again", () => one.again(random(20)));
      else if (what < 9) await step(one.online ? "offline" : "online", () => one.connected(!one.online));
      else if (one.online) await step("read", one.read);
    }
    if (!one.online) await one.connected(true);
    await one.read(); one.card();
    const hub = one.hub(), page = one.page();
    if (hub.some((card) => !page.includes(card))) lacks.push(log.join(", "));
    if (page.some((card) => !hub.includes(card))) hasMore.push(log.join(", "));
  }
  expect({ lacks: lacks.slice(0, 5), hasMore: hasMore.slice(0, 5) }).toEqual({ lacks: [], hasMore: [] });
}, 60_000);
