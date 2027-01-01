// @vitest-environment jsdom
// A direction chat that was cleared, in the real chat view (#42548). Once the part before the clear is opened, in place or
// in a window a jump opens onto it, its messages and the cards about them show. A window onto the part after the clear,
// and the live chat until that part is opened, keep it out even when a card is placed by its row.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Item, Session } from "../../lib/types";
import type { InputWindow } from "./input-navigation";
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
    tailBranches: [],
    beforeClear: false,
    clearFloorSeq: undefined,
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
    clearListeners() {
      listeners.clear();
    },
  };
});

// The real window hook, with its open and close handed to the test the way a jump to an older message uses them.
const jump = vi.hoisted(() => ({
  open: undefined as ((page: InputWindow, historyChanged: () => void) => void) | undefined,
  close: undefined as (() => boolean) | undefined,
}));
vi.mock("./useTranscriptWindow", async (orig) => {
  const real = await orig<typeof import("./useTranscriptWindow")>();
  return {
    useTranscriptWindow: (...args: Parameters<typeof real.useTranscriptWindow>) => {
      const shown = real.useTranscriptWindow(...args);
      jump.open = shown.open;
      jump.close = shown.close;
      return shown;
    },
  };
});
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
  // The live feed is seeded by the test; the feed of the part before the clear is read for real (before_clear=1).
  return { ...real, loadFeed: async () => {}, loadToday: async () => {} };
});

const { ChatView } = await import("../shell/chat/ChatView");
const { preloadAssistantTasks } = await import("../assistant/TasksLazy");
await preloadAssistantTasks();
const { receiveFeedItems, setFeedClearBoundary } = await import("../../lib/feed");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let feedReads: string[];

// Feed memory (clear fences, card stores) outlives a test, so each test reads its own conversation.
let sid = "";
let run = 0;
const clearFloorSeq = 14;
const said = (id: string, seq: number, role: "user" | "assistant", text: string, ts: string): Item => ({
  id, seq, role, kind: "text", text, ts, causal_seq: seq,
});
const clearedAt = "2026-12-20T10:00:00Z";
// The hub moves causal_epoch on at each clear: cards from before it carry epoch 1, cards after it epoch 2.
const notice = (id: string, text: string, at: string, after: string, causalSeq: number, epoch: number): FeedItem => ({
  id, conversation: sid, at, kind: "notice", body: { text }, after_item_id: after, causal_seq: causalSeq, causal_epoch: epoch,
});
// Two turns before the clear (rows 11 to 14) and one after it (rows 21 and 22).
const beforeRows = [
  said("u1", 11, "user", "Question one", "2026-12-20T09:00:00Z"),
  said("a1", 12, "assistant", "Answer one", "2026-12-20T09:00:10Z"),
  said("u2", 13, "user", "Question two", "2026-12-20T09:30:00Z"),
  said("a2", 14, "assistant", "Answer two", "2026-12-20T09:30:10Z"),
];
const afterRows = [
  said("u3", 21, "user", "Question three", "2026-12-20T11:00:00Z"),
  said("a3", 22, "assistant", "Answer three", "2026-12-20T11:00:10Z"),
];
// A notice about a turn before the clear (from the feed of that part) and one about the turn after it (the live feed).
const missingReply = () => notice("n-before", "Reply one went missing", "2026-12-20T09:00:05Z", "u1", 11, 1);
const restart = () => notice("n-after", "The assistant restarted", "2026-12-20T11:00:05Z", "u3", 21, 2);
const words = ["Question one", "Answer one", "Reply one went missing", "Question two", "Answer two", "Question three", "The assistant restarted", "Answer three"];
const shown = () => words.filter((w) => host.textContent?.includes(w));

const settle = async () => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
};

async function render(patch: Partial<Transcript>) {
  transcriptState.reset({ history: "h1", clearFloorSeq, ...patch });
  upsertSession({ machine_id: "m", session_id: sid, title: "Direction", status: "idle", state: "idle", assistant: true } as Session);
  act(() => root.render(<ChatView mid="m" sid={sid} assistant />));
  for (let i = 0; i < 3; i++) await settle();
}

async function openWindow(page: InputWindow) {
  act(() => jump.open!(page, () => {}));
  for (let i = 0; i < 3; i++) await settle();
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
  localStorage.clear();
  transcriptState.clearListeners();
  jump.open = undefined;
  jump.close = undefined;
  feedReads = [];
  sid = `cleared-direction-${++run}`;
  Object.assign(getState(), {
    loaded: true,
    assistant: { machine_id: "m", main: "other", conversations: [] },
  });
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    const path = String(url);
    if (path.includes("/feed")) feedReads.push(path);
    const body = path.includes("before_clear=1") ? { items: [missingReply()], clear_floor_at: clearedAt, clear_floor_seq: clearFloorSeq } : {};
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  }));
  // The live feed knows the clear, then a card placed by its row arrives: that card switches the chat to clipping by
  // the clear floor.
  setFeedClearBoundary(sid, { at: clearedAt, seq: clearFloorSeq });
  receiveFeedItems([restart()]);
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

const readsBeforeClear = () => feedReads.some((path) => path.includes("before_clear=1"));

describe("a window onto a direction chat that was cleared (#42548)", () => {
  it("shows the messages before the clear and the notice about one of them once a jump opens a window onto that part", async () => {
    await render({ items: afterRows });
    expect(shown()).toEqual(["Question three", "The assistant restarted", "Answer three"]);
    expect(readsBeforeClear()).toBe(false);

    await openWindow({ items: beforeRows, history: "h1", beforeClear: true });
    expect(readsBeforeClear()).toBe(true);
    expect(shown()).toEqual(["Question one", "Answer one", "Reply one went missing", "Question two", "Answer two"]);

    // Back in the live chat, the part before the clear is out again.
    act(() => { jump.close!(); });
    for (let i = 0; i < 3; i++) await settle();
    expect(shown()).toEqual(["Question three", "The assistant restarted", "Answer three"]);
  });

  it("keeps the part before the clear out of a window onto the part after it, even where its rows are in the window", async () => {
    await render({ items: afterRows });
    // The rows around a target after the clear can reach back over it.
    await openWindow({ items: [...beforeRows.slice(2), ...afterRows], history: "h1" });
    expect(shown()).toEqual(["Question three", "The assistant restarted", "Answer three"]);
    expect(readsBeforeClear()).toBe(false);
  });

  it("keeps a window onto the part after the clear clipped while the live chat has the part before it open", async () => {
    await render({ items: [...beforeRows, ...afterRows], beforeClear: true });
    expect(shown()).toEqual(words);

    await openWindow({ items: [...beforeRows.slice(2), ...afterRows], history: "h1" });
    expect(shown()).toEqual(["Question three", "The assistant restarted", "Answer three"]);
  });
});

describe("the live chat around a clear", () => {
  it("shows the part before the clear and its notices once it is opened in place", async () => {
    await render({ items: [...beforeRows, ...afterRows], beforeClear: true });
    expect(readsBeforeClear()).toBe(true);
    expect(shown()).toEqual(words);
  });

  it("leaves the part before the clear out until then, also where its rows are still loaded", async () => {
    await render({ items: [...beforeRows, ...afterRows] });
    expect(shown()).toEqual(["Question three", "The assistant restarted", "Answer three"]);
    expect(readsBeforeClear()).toBe(false);
  });
});
