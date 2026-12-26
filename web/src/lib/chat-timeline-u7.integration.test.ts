import { afterEach, describe, expect, it, vi } from "vitest";
import {
  cleanCacheItems,
  feedCacheAfterClear,
  selectContinuousFeedCachePage,
  validItem,
  type FeedCache,
} from "./feed-cache";
import { prepareFeedCachePage } from "./feed-cache-idb";
import {
  applyFeedBranchRewind,
  displayLines,
  feedCardRetiredByBranchRewind,
  feedClearFloorInclusive,
  feedClearFloorSeq,
  getFeedState,
  loadFeed,
  receiveFeedItems,
  type FeedBranchRewind,
  type FeedItem,
} from "./feed";
import { connect, disconnect, reset } from "./store";
import { chatLines } from "./turns";
import type { Item } from "./types";
import { u7ClearFloorInclusive } from "./chat-timeline-u7";

const causalItem = (overrides: Partial<Item> = {}): Item => ({
  id: "u1",
  seq: 1,
  role: "user",
  kind: "text",
  text: "First question",
  ts: "2026-12-20T10:00:01Z",
  causal_seq: 1,
  ...overrides,
});

const assistantItem = (overrides: Partial<Item> = {}): Item => causalItem({
  id: "a1",
  seq: 2,
  role: "assistant",
  kind: "text",
  text: "First reply",
  ts: "2026-12-20T10:00:02Z",
  ...overrides,
});

const causalCard = (id: string, after: string, causalSeq: number, at: string, kind: FeedItem["kind"] = "notice"): FeedItem => ({
  id,
  conversation: "u7-display",
  at,
  kind,
  body: { text: `Notice ${id}` },
  after_item_id: after,
  causal_seq: causalSeq,
  causal_epoch: 1,
  turn_id: `turn-${causalSeq}`,
});

describe("U7 Web wire, store and cache propagation", () => {
  afterEach(() => {
    disconnect();
    reset();
    vi.unstubAllGlobals();
  });

  it("preserves causal fields and clear_floor_seq across HTTP pages, live WS frames and reconnect catch-up", async () => {
    const conversation = "u7-wire";
    const f1: FeedItem = { id: "f1", conversation, at: "2026-12-20T10:00:01Z", kind: "notice", turn_id: "turn-1", after_item_id: "u1", causal_seq: 1, causal_epoch: 1 };
    const f2: FeedItem = { id: "f2", conversation, at: "2026-12-20T10:00:02Z", kind: "notice", causal_seq: 2, causal_epoch: 1 };
    const live: FeedItem = { id: "f-live", conversation, at: "2026-12-20T10:00:03Z", kind: "notice", after_item_id: "u2", causal_seq: 3, causal_epoch: 1 };
    const caught: FeedItem = { id: "f-caught", conversation, at: "2026-12-20T10:00:04Z", kind: "notice", after_item_id: "u3", causal_seq: 4, causal_epoch: 1 };
    const pages = [
      { items: [f1], clear_floor_seq: 1, next_cursor: "page-2" },
      { items: [f2], clear_floor_seq: 1, next_cursor: "" },
      { items: [caught], clear_floor_seq: 1, next_cursor: "" },
    ];
    const queries: string[] = [];
    let socket: { onmessage?: (event: { data: string }) => void } | undefined;
    class Socket {
      onmessage?: (event: { data: string }) => void;
      constructor() { socket = this; }
      close() {}
    }
    vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
    vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
    vi.stubGlobal("WebSocket", Socket);
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (!url.pathname.endsWith("/feed")) return Response.json({});
      queries.push(url.search);
      return Response.json(pages.shift() ?? { items: [], clear_floor_seq: 1, next_cursor: "" });
    }));
    connect();
    expect(socket).toBeDefined();
    await loadFeed(conversation);
    expect(queries).toHaveLength(2);
    const stored = getFeedState().feeds[conversation];
    expect(stored.map((item) => item.id)).toEqual(["f1", "f2"]);
    expect(stored[0]).toMatchObject({ turn_id: "turn-1", after_item_id: "u1", causal_seq: 1, causal_epoch: 1 });
    expect(stored[1]).toMatchObject({ causal_seq: 2, causal_epoch: 1 });
    expect(feedClearFloorSeq(conversation)).toBe(1);
    expect(feedClearFloorInclusive(conversation)).toBe(2);
    expect(u7ClearFloorInclusive(feedClearFloorSeq(conversation))).toBe(2);

    socket!.onmessage?.({ data: JSON.stringify({ type: "assistant_feed", item: live, manager: "assistant" }) });
    expect(getFeedState().feeds[conversation].find((item) => item.id === "f-live")).toMatchObject({ after_item_id: "u2", causal_seq: 3, causal_epoch: 1 });

    socket!.onmessage?.({ data: JSON.stringify({ type: "hello", features: [], resumed: false }) });
    await vi.waitFor(() => {
      expect(getFeedState().feeds[conversation].some((item) => item.id === "f-caught")).toBe(true);
    });
    expect(getFeedState().feeds[conversation].find((item) => item.id === "f-caught")).toMatchObject({ after_item_id: "u3", causal_seq: 4, causal_epoch: 1 });
    expect(feedClearFloorSeq(conversation)).toBe(1);
  });

  it("preserves causal item fields and clear_floor_seq in the feed cache validators and IndexedDB prepared page", () => {
    const item = causalItem({
      id: "cached-1",
      seq: 12,
      turn_id: "turn-2",
      after_item_id: "u11",
      causal_seq: 7,
      causal_epoch: 3,
    });
    expect(validItem(item)).toBe(true);
    expect(validItem({ ...item, causal_seq: "7" })).toBe(false);
    expect(validItem({ ...item, after_item_id: 9 })).toBe(false);
    expect(cleanCacheItems([item])?.[0]).toMatchObject({ turn_id: "turn-2", after_item_id: "u11", causal_seq: 7, causal_epoch: 3 });
    const page: FeedCache = {
      machineID: "m1",
      sessionID: "c1",
      items: [item],
      hasMore: false,
      clearFloorSeq: 11,
    };
    const prepared = prepareFeedCachePage("scope", page);
    expect(prepared).not.toBeNull();
    expect(prepared!.clearFloorSeq).toBe(11);
    expect(prepared!.items[0]).toMatchObject({ turn_id: "turn-2", after_item_id: "u11", causal_seq: 7, causal_epoch: 3 });
    const degraded = selectContinuousFeedCachePage({ ...page, items: [causalItem({ seq: 1 }), item] }, 1, () => true);
    expect(degraded?.items).toHaveLength(1);
    expect(degraded?.items[0]).toMatchObject({ causal_seq: 7, causal_epoch: 3 });
    const clipped = feedCacheAfterClear({ ...page, items: [causalItem({ id: "old", seq: 11 }), item] }, 11);
    expect(clipped?.items.map((entry) => entry.id)).toEqual(["cached-1"]);
    expect(clipped?.clearFloorSeq).toBe(11);
    receiveFeedItems([{ ...causalCard("f-merge", "u1", 2, "2026-12-20T10:00:03Z"), turn_id: "turn-2" }]);
  });
});

describe("U7 displayLines convergence integration", () => {
  const feedRows = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind === "feed").map((row) => row.id);
  const nonDay = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind !== "day");

  it("holds a card while its user echo is delayed, then renders it after the exchange and before the next user", () => {
    const u1 = causalItem();
    const a1 = assistantItem();
    const u2 = causalItem({ id: "u2", seq: 3, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const card = causalCard("f1", "u1", 1, "2026-12-20T10:00:00.500Z");
    const heldBeforeEcho = displayLines([], [card], undefined, { items: [], settled: false, hasMore: false });
    expect(feedRows(heldBeforeEcho)).toEqual([]);
    const lines = chatLines([u1, a1, u2]);
    const rows = nonDay(displayLines(lines, [card], undefined, { items: [u1, a1, u2], settled: false, hasMore: false }));
    expect(rows.map((row) => row.kind)).toEqual(["chat", "feed", "chat"]);
    const firstLine = rows[0]!.kind === "chat" && rows[0]!.line.kind === "segment" ? rows[0]!.line.seg.user?.id : undefined;
    expect(firstLine).toBe("u1");
    expect(rows[1]!.kind === "feed" ? rows[1]!.item.id : undefined).toBe("f1");
  });

  it("resolves a held missing-anchor card when a history page prepends its anchor", () => {
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const card = causalCard("f1", "u1", 1, "2026-12-20T10:00:01.500Z");
    const tailOnly = displayLines(chatLines([u2]), [card], undefined, { items: [u2], settled: true, hasMore: true });
    expect(feedRows(tailOnly)).toEqual([]);
    const u1 = causalItem();
    const a1 = assistantItem();
    const prepended = nonDay(displayLines(chatLines([u1, a1, u2]), [card], undefined, { items: [u1, a1, u2], settled: true, hasMore: true }));
    expect(prepended.map((row) => row.kind)).toEqual(["chat", "feed", "chat"]);
    expect(prepended[1]!.kind === "feed" ? prepended[1]!.item.id : undefined).toBe("f1");
  });

  it("settles a missing-anchor or unanchored card after the highest visible user when the transcript settled or errored", () => {
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const missingAnchor = causalCard("f-missing", "u0", 1, "2026-12-20T10:00:01Z");
    const unanchored = { ...causalCard("f-free", "", 0, "2026-12-20T10:00:02Z"), after_item_id: undefined };
    const liveHeld = nonDay(displayLines(chatLines([u2]), [missingAnchor, unanchored], undefined, { items: [u2], settled: false, hasMore: true }));
    expect(feedRows(liveHeld)).toEqual([]);
    const partialHistory = nonDay(displayLines(chatLines([u2]), [missingAnchor, unanchored], undefined, { items: [u2], settled: true, hasMore: true }));
    expect(feedRows(partialHistory)).toEqual(["feed-f-free"]);
    const settled = nonDay(displayLines(chatLines([u2]), [missingAnchor, unanchored], undefined, { items: [u2], settled: true, hasMore: false }));
    expect(settled.map((row) => row.kind)).toEqual(["chat", "feed", "feed"]);
    expect(settled.slice(1).map((row) => (row.kind === "feed" ? row.item.id : ""))).toEqual(["f-missing", "f-free"]);
    const errored = nonDay(displayLines(chatLines([u2]), [missingAnchor], undefined, { items: [u2], error: true, hasMore: true }));
    expect(errored.map((row) => row.kind)).toEqual(["chat", "feed"]);
  });

  it("clips transcript lines and cards by effective causal sequence at the inclusive clear floor", () => {
    const u1 = causalItem();
    const a1 = assistantItem();
    const u2 = causalItem({ id: "u2", seq: 3, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const f1 = causalCard("f1", "u1", 1, "2026-12-20T10:00:01.500Z");
    const f2 = causalCard("f2", "u2", 2, "2026-12-20T10:00:04Z");
    const rows = nonDay(displayLines(chatLines([u1, a1, u2]), [f1, f2], undefined, {
      items: [u1, a1, u2],
      settled: true,
      clearFloor: u7ClearFloorInclusive(1),
    }));
    expect(rows.map((row) => row.kind)).toEqual(["chat", "feed"]);
    expect(rows[0]!.kind === "chat" && rows[0]!.line.kind === "segment" ? rows[0]!.line.seg.user?.id : undefined).toBe("u2");
    expect(rows[1]!.kind === "feed" ? rows[1]!.item.id : undefined).toBe("f2");
    // A resolved card anchored to the clipped turn drops with its anchor even when its own causal_seq is high.
    const highOwn = causalCard("f-high", "u1", 99, "2026-12-20T10:00:02Z");
    const afterClip = nonDay(displayLines(chatLines([u1, a1, u2]), [highOwn, f2], undefined, {
      items: [u1, a1, u2],
      settled: true,
      clearFloor: 2,
    }));
    expect(feedRows(afterClip)).toEqual(["feed-f2"]);
  });

  it("keeps an older hub on the safe wall-clock merge without fabricating anchors or holding cards", () => {
    const u1 = causalItem({ causal_seq: undefined });
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: undefined });
    const early: FeedItem = { id: "early", conversation: "u7-display", at: "2026-12-20T10:00:01.500Z", kind: "notice", body: { text: "Early" } };
    const late: FeedItem = { id: "late", conversation: "u7-display", at: "2026-12-20T10:00:06Z", kind: "notice", body: { text: "Late" } };
    const rows = nonDay(displayLines(chatLines([u1, u2]), [late, early], undefined, { items: [u1, u2], settled: false }));
    expect(rows.map((row) => row.kind)).toEqual(["chat", "feed", "chat", "feed"]);
    expect(feedRows(rows)).toEqual(["feed-early", "feed-late"]);
  });

  it("applies branch rewind replacement atomically in the feed store and updates the display order", () => {
    const conversation = "u7-rewind";
    // Feed causal_seq is an independent counter: f1 has a high own value yet its anchor u1 is kept, while f2 has a
    // low own value yet its anchor u2 lies above the transcript boundary and must retire.
    const f1: FeedItem = { id: "f1", conversation, at: "2026-12-20T10:00:01.500Z", kind: "notice", body: { text: "Card f1" }, after_item_id: "u1", causal_seq: 99, causal_epoch: 1 };
    const f2: FeedItem = { id: "f2", conversation, at: "2026-12-20T10:00:04Z", kind: "notice", body: { text: "Card f2" }, after_item_id: "u2", causal_seq: 1, causal_epoch: 1 };
    const unanchored: FeedItem = { id: "unanchored", conversation, at: "2026-12-20T10:00:02Z", kind: "notice", body: { text: "Unanchored card" }, causal_seq: 99, causal_epoch: 1 };
    const ghost: FeedItem = { id: "ghost", conversation, at: "2026-12-20T10:00:03Z", kind: "notice", body: { text: "Ghost card" }, after_item_id: "u-missing", causal_seq: 2, causal_epoch: 1 };
    const f2b: FeedItem = { id: "f2b", conversation, at: "2026-12-20T10:00:04.500Z", kind: "notice", body: { text: "Card f2b" }, after_item_id: "u2b", causal_seq: 2, causal_epoch: 2 };
    const rewind: FeedBranchRewind = {
      toTurn: 1,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u2"]),
      visibleItemIds: new Set(["u1", "u2b"]),
    };
    expect(feedCardRetiredByBranchRewind(f1, rewind)).toBe(false);
    expect(feedCardRetiredByBranchRewind(f2, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(unanchored, rewind)).toBe(false);
    expect(feedCardRetiredByBranchRewind(ghost, rewind)).toBe(true);
    receiveFeedItems([f1, f2, unanchored, ghost]);
    applyFeedBranchRewind(conversation, { ...rewind, replacementCards: [f2b] });
    const stored = getFeedState().feeds[conversation];
    expect(stored.map((item) => item.id)).toEqual(["f1", "unanchored", "f2b"]);
    expect(stored.some((item) => item.id === "f2" || item.id === "ghost")).toBe(false);
    const u1 = causalItem();
    const u2b = causalItem({ id: "u2b", seq: 3, text: "Rewritten question", ts: "2026-12-20T10:00:04Z", causal_seq: 2 });
    const rows = nonDay(displayLines(chatLines([u1, u2b]), stored, undefined, { items: [u1, u2b], settled: true }));
    expect(feedRows(rows)).toEqual(["feed-f1", "feed-unanchored", "feed-f2b"]);
    // Even a stale feed list keeps f2 and ghost out when displayLines receives the rewrite plan directly.
    const direct = nonDay(displayLines(chatLines([u1, u2b]), [f1, f2, unanchored, ghost], undefined, {
      items: [u1, u2b],
      settled: true,
      branchRewind: { ...rewind, retiredCardIds: new Set(["f2", "ghost"]), replacementCards: [f2b] },
    }));
    expect(feedRows(direct)).toEqual(["feed-f1", "feed-unanchored", "feed-f2b"]);
    expect(feedRows(direct)).not.toContain("feed-f2");
  });

  it("does not synthesize inline positions for out-of-band dock, tray, decision or plan surfaces", () => {
    const u1 = causalItem();
    const outOfBand = [
      { surface: "dock", id: "dock-only-1" },
      { surface: "tray", id: "tray-only-1" },
      { surface: "decision", id: "decision-1" },
      { surface: "plan", id: "plan-fixed-1" },
    ];
    const f1 = causalCard("f1", "u1", 1, "2026-12-20T10:00:01.500Z");
    const rows = displayLines(chatLines([u1]), [f1], undefined, { items: [u1], settled: true });
    const ids = nonDay(rows).flatMap((row) => (row.kind === "feed" ? [row.item.id] : row.kind === "chat" ? [row.line.id] : []));
    expect(ids).toContain("f1");
    for (const entry of outOfBand) expect(ids).not.toContain(entry.id);
  });
});
