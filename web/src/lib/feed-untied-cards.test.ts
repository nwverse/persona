// Every card a hub writes since #42129 carries a counter (causal_seq), but few name the row they belong after: notices
// about a turn do, task and plan cards do not. A card that names none has its place by its time, as with an older hub.
import { describe, expect, it } from "vitest";
import { displayLines, getFeedState, receiveFeedItems, setFeedClearFloor, type DisplayLinesOptions, type FeedItem } from "./feed";
import { chatLines } from "./turns";
import type { Item } from "./types";

const at = (minute: number, second = 0) => new Date(Date.UTC(2026, 10, 1, 8, minute, second)).toISOString();
// Turn n of a long chat, a minute each; its rows have numbers far above any card's counter.
const ask = (n: number): Item => ({ id: `u${n}`, seq: 5000 + n * 2, role: "user", kind: "text", text: `Question ${n}`, ts: at(n) } as Item);
const answer = (n: number): Item => ({ id: `a${n}`, seq: 5001 + n * 2, role: "assistant", kind: "text", text: `Answer ${n}`, ts: at(n, 10) } as Item);
const chat = (turns: number, answering = false) => Array.from({ length: turns }, (_, i) => (answering && i === turns - 1 ? [ask(i + 1)] : [ask(i + 1), answer(i + 1)])).flat();
const card = (kind: string, n: number, over: object = {}): FeedItem => ({ id: `${kind}${n}`, conversation: "c", at: at(n, 5), kind, ref: `${kind}_${n}`, body: { title: `Work ${n}` }, ...over } as FeedItem);
const order = (items: Item[], cards: FeedItem[], options: DisplayLinesOptions, from?: number) => displayLines(chatLines(items), cards, from, { items, ...options })
  .flatMap((row) => (row.kind === "feed" ? [row.item.id] : row.kind === "chat" && row.line.kind === "segment" ? [row.line.seg.user?.id] : [])).join(" ");

describe.each(["task", "plan", "message"])("a %s card", (kind) => {
  describe.each([["an older hub", () => ({})], ["a hub that counts its cards", (n: number) => ({ causal_seq: n, causal_epoch: 1 })]])("of %s", (_, fields) => {
    const cards = [2, 3].map((n) => card(kind, n, fields(n)));
    const inTheirTurns = `u1 u2 ${kind}2 u3 ${kind}3 u4`;

    it.each([
      ["when the chat is opened", chat(4), { settled: true, hasMore: false }],
      ["when the chat is opened with older turns left", chat(4), { settled: true, hasMore: true }],
      ["while a turn goes on", chat(4, true), { settled: false, hasMore: false }],
      ["after a turn failed", chat(4), { settled: true, error: true, hasMore: false }],
    ])("stands in its own turn %s", (_name, items, options) => {
      expect(order(items, cards, options)).toBe(inTheirTurns);
    });

    it("stays there when the next message is sent", () => {
      expect(order(chat(5, true), cards, { settled: false })).toBe(`${inTheirTurns} u5`);
      expect(order(chat(5), cards, { settled: true })).toBe(`${inTheirTurns} u5`);
    });

    it("comes with the page of its turn", () => {
      const items = chat(4).slice(4); // turns 3 and 4
      expect(order(items, cards, { settled: true, hasMore: true }, Date.parse(items[0].ts!))).toBe(`u3 ${kind}3 u4`);
    });

    it("goes when the chat is cleared after it, and shows when it is written after that", () => {
      const conversation = `clear-${kind}-${Object.keys(fields(1)).length}`;
      const mine = (n: number) => ({ ...card(kind, n, fields(n)), conversation });
      receiveFeedItems([mine(1), mine(2)]);
      setFeedClearFloor(conversation, at(3));
      receiveFeedItems([mine(4)]);
      const kept = getFeedState().feeds[conversation];
      expect(kept.map((item) => item.id)).toEqual([`${kind}4`]);
      expect(order(chat(5).slice(6), kept, { settled: true, clearFloor: 5008 })).toBe(`u4 ${kind}4 u5`);
    });
  });
});

it("a card that names its row stands after that row's turn, whatever its time and counter", () => {
  const tied = card("notice", 9, { after_item_id: "u2", turn_id: "u2", causal_seq: 900, causal_epoch: 1 });
  const untied = card("task", 3, { causal_seq: 901, causal_epoch: 1 });
  expect(order(chat(4), [tied, untied], { settled: true })).toBe("u1 u2 notice9 u3 task3 u4");
  expect(order(chat(4, true), [tied, untied], { settled: false })).toBe("u1 u2 notice9 u3 task3 u4");
  // its row is not loaded yet: it waits for it
  expect(order(chat(4).slice(4), [tied, untied], { settled: true, hasMore: true })).toBe("u3 task3 u4");
});

it("a card written after a clear shows, though its counter is far below the numbers of the chat's rows", () => {
  const items = chat(7).slice(8), clearFloor = 5010; // turns 5 to 7 (rows 5010 to 5015), after a clear that left out 1 to 4
  const cards = [5, 6].map((n) => card("task", n, { causal_seq: n - 2, causal_epoch: 2 })); // the 3rd and 4th card of this chat
  expect(order(items, cards, { settled: true, clearFloor })).toBe("u5 task5 u6 task6 u7");
  expect(order(items.slice(0, -1), cards, { settled: false, clearFloor })).toBe("u5 task5 u6 task6 u7");
});
