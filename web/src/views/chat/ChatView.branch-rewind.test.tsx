// @vitest-environment jsdom
// U7 branch rewind in the live ChatView with clearFloorSeq undefined: an ordinary authoritative transcript rewrite
// retires the old branch card f2 in the feed store and timeline while installing the replacement branch card f2b.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Item, Session } from "../../lib/types";
import type { Transcript } from "./useTranscript";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  (g.CSS as { escape?: (s: string) => string } | undefined) ?? (g.CSS = {});
  (g.CSS as { escape?: (s: string) => string }).escape ??= (s: string) => s;
});

const transcriptState = vi.hoisted(() => {
  const initial: Transcript = {
    items: [],
    loading: false,
    firstRead: true,
    error: "",
    hasMore: false,
    loadingEarlier: false,
    streaming: "",
    streamEnded: false,
    notLive: false,
    history: "h1",
    replaceEpoch: 0,
    loadEarlier: async () => undefined,
    expandFold: async () => true,
    reload: () => {},
  };
  let current: Transcript = initial;
  const listeners = new Set<() => void>();
  return {
    get: () => current,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    reset(patch: Partial<Transcript> = {}) {
      current = { ...initial, ...patch };
    },
    update(patch: Partial<Transcript>) {
      current = { ...current, ...patch };
      listeners.forEach((listener) => listener());
    },
    clearListeners() {
      listeners.clear();
    },
  };
});

const feedMock = vi.hoisted(() => ({ loadFeedCalls: [] as { conversation: string; main?: boolean }[] }));

vi.mock("./useTranscript", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    useTranscript: () => useSyncExternalStore(transcriptState.subscribe, transcriptState.get, transcriptState.get),
  };
});
vi.mock("../../lib/panel", async (orig) => ({ ...(await orig<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../../lib/feed", async (orig) => {
  const real = await orig<typeof import("../../lib/feed")>();
  return {
    ...real,
    loadFeed: async (conversation: string, options?: { main?: boolean }) => {
      feedMock.loadFeedCalls.push({ conversation, main: options?.main });
    },
    loadToday: async () => {},
  };
});

const { ChatView } = await import("../shell/chat/ChatView");
const { getFeedState, receiveFeedItems } = await import("../../lib/feed");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const userItem = (id: string, seq: number, text: string, ts: string, causalSeq: number): Item => ({
  id, seq, role: "user", kind: "text", text, ts, causal_seq: causalSeq,
});
const notice = (id: string, conversation: string, at: string, text: string, causalSeq: number, after: string, epoch = 1): FeedItem => ({
  id, conversation, at, kind: "notice", body: { text },
  after_item_id: after, causal_seq: causalSeq, causal_epoch: epoch, turn_id: `turn-${causalSeq}`,
});

const settle = async () => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
};

async function renderRewindCase(conversation: string, changeHistoryAndEpoch: boolean) {
  const u1 = userItem("u1", 1, "U7 kept question", "2026-12-20T10:00:01Z", 1);
  const u2 = userItem("u2", 2, "U7 old branch question", "2026-12-20T10:00:03Z", 2);
  const u2b = userItem("u2b", 3, "U7 new branch question", "2026-12-20T10:00:03.500Z", 2);
  // Independent feed causal_seq values: f1 high and kept by its anchor; f2 low and retired by its anchor.
  const f1 = notice("f1", conversation, "2026-12-20T10:00:01.500Z", "U7 kept card", 99, "u1");
  const f2 = notice("f2", conversation, "2026-12-20T10:00:03.500Z", "U7 old branch card", 1, "u2");
  const f2b = notice("f2b", conversation, "2026-12-20T10:00:04Z", "U7 new branch card", 2, "u2b", 2);
  receiveFeedItems([f1, f2]);
  transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0 });
  upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
  act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
  await settle();
  const before = host.textContent ?? "";
  expect(before).toContain("U7 kept card");
  expect(before).toContain("U7 old branch card");
  expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1", "f2"]);
  const callsBefore = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;

  act(() => {
    receiveFeedItems([f2b]);
    transcriptState.update(changeHistoryAndEpoch
      ? { items: [u1, u2b], history: "h2", replaceEpoch: 1 }
      : { items: [u1, u2b] });
  });
  await settle();

  const after = host.textContent ?? "";
  expect(after).toContain("U7 kept card");
  expect(after).toContain("U7 new branch question");
  expect(after).toContain("U7 new branch card");
  expect(after).not.toContain("U7 old branch question");
  expect(after).not.toContain("U7 old branch card");
  expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1", "f2b"]);
  const callsAfter = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
  expect(callsAfter).toBeGreaterThan(callsBefore);
  expect(transcriptState.get().clearFloorSeq).toBeUndefined();
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
  localStorage.clear();
  transcriptState.clearListeners();
  feedMock.loadFeedCalls = [];
  Object.assign(getState(), {
    loaded: true,
    assistant: { machine_id: "m", main: "u7-main", conversations: [] },
  });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  transcriptState.clearListeners();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ChatView U7 branch rewind", () => {
  it("retires the old branch card on an ordinary rewrite with changed history and replace epoch", async () => {
    await renderRewindCase("u7-chat-rewind-meta", true);
  });

  it("retires the old branch card when only the transcript tail changes and clearFloorSeq is undefined", async () => {
    await renderRewindCase("u7-chat-rewind-tail", false);
  });

  // Turns 1 to `last` of a chat, a question and its card each.
  const T0 = Date.parse("2026-12-20T10:00:00Z");
  const turn = (n: number) => userItem(`t${n}`, n, `Question ${n}:`, new Date(T0 + n * 60_000).toISOString(), n);
  const turns = (from: number, last: number) => Array.from({ length: last - from + 1 }, (_, i) => turn(from + i));
  const cardOf = (conversation: string, n: number) => notice(`c${n}`, conversation, new Date(T0 + n * 60_000 + 1000).toISOString(), `Card ${n}!`, n, `t${n}`);
  const cardsShown = () => [...(host.textContent ?? "").matchAll(/Card (\d+)!/g)].map((m) => Number(m[1]));
  const kept = (conversation: string) => getFeedState().feeds[conversation]?.map((item) => item.id).join(" ");
  async function open(conversation: string, items: Item[], cards: FeedItem[]) {
    receiveFeedItems(cards);
    transcriptState.reset({ items, history: "h1", hasMore: true });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
  }
  const change = async (patch: Partial<Transcript>) => { act(() => transcriptState.update(patch)); await settle(); };

  it.each([[1, 4], [3, 6]])("keeps the cards of older turns when the newest page takes their place %i turns later", async (more, from) => {
    const sid = `went-on-${more}`;
    await open(sid, turns(1, 4), [1, 2, 3, 4].map((n) => cardOf(sid, n)));
    expect(cardsShown()).toEqual([1, 2, 3, 4]);
    await change({ items: turns(from, from + 1), replaceEpoch: 1 });
    expect(kept(sid)).toBe("c1 c2 c3 c4");
    await change({ items: turns(1, from + 1) }); // the reader went up
    expect(cardsShown()).toEqual([1, 2, 3, 4]);
  });

  it("takes only the cards of the turns that a rewind cut, not those of turns that are not loaded", async () => {
    const sid = "cut";
    await open(sid, turns(3, 6), [1, 2, 3, 4, 5, 6].map((n) => cardOf(sid, n)));
    await change({ items: turns(4, 4), history: "h2", replaceEpoch: 1 });
    expect(kept(sid)).toBe("c1 c2 c3 c4");
    await change({ items: turns(1, 4) });
    expect(cardsShown()).toEqual([1, 2, 3, 4]);
  });

  // Every turn of the main chat ends so: the Agent's record gives the live rows other ids, numbers and times.
  it("keeps the card of a turn that is recorded in other rows, and does not read the feed again for it", async () => {
    const sid = "recorded";
    const live = [turn(5), { ...turn(6), id: "live-reply", role: "assistant", text: "The answer" } as Item];
    await open(sid, [...turns(1, 4), ...live], [1, 2, 3, 4, 5].map((n) => cardOf(sid, n)));
    const reads = () => feedMock.loadFeedCalls.filter((call) => call.conversation === sid).length;
    const before = reads();
    const recorded = live.map((item) => ({ ...item, id: `rec-${item.id}`, seq: item.seq + 3, ts: new Date(Date.parse(item.ts!) + 2_000).toISOString() }));
    await change({ items: [...turns(1, 4), ...recorded], history: "h2", replaceEpoch: 1, hasMore: false });
    expect(reads()).toBe(before);
    expect(kept(sid)).toBe("c1 c2 c3 c4 c5");
    expect(cardsShown()).toEqual([1, 2, 3, 4, 5]);
  });

  it("gives a card back with its turn, after a rewritten history and after a rewind that did not happen", async () => {
    const sid = "back";
    await open(sid, turns(1, 4), [1, 2, 3, 4].map((n) => cardOf(sid, n)));
    await change({ items: turns(8, 9), history: "h2", replaceEpoch: 1 }); // nobody can tell what this is
    expect(cardsShown()).toEqual([]);
    await change({ items: turns(3, 9) });
    expect(cardsShown()).toEqual([3, 4]);
    await change({ items: turns(1, 9) });
    expect(cardsShown()).toEqual([1, 2, 3, 4]);
    expect(kept(sid)).toBe("c1 c2 c3 c4");
    await change({ items: turns(1, 2) }); // the page hides what the owner takes back before the computer has done it
    expect(cardsShown()).toEqual([1, 2]);
    act(() => receiveFeedItems([cardOf(sid, 3)])); // an answer from before the rewind does not bring one back
    await settle();
    expect(cardsShown()).toEqual([1, 2]);
    await change({ items: turns(1, 9) });
    expect(cardsShown()).toEqual([1, 2, 3, 4]);
  });
});
