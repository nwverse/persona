// @vitest-environment jsdom
// The part of a direction chat from before it was cleared, opened again: its messages are there, with their cards.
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

// Opens a window onto older rows, as a jump to a message does.
const jump = vi.hoisted(() => ({ open: undefined as ((page: InputWindow, changed: () => void) => void) | undefined }));
vi.mock("./useTranscriptWindow", async (orig) => {
  const real = await orig<typeof import("./useTranscriptWindow")>();
  return {
    useTranscriptWindow: (...args: Parameters<typeof real.useTranscriptWindow>) => {
      const shown = real.useTranscriptWindow(...args);
      jump.open = shown.open;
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
  return {
    ...real,
    loadFeed: async () => {},
    loadToday: async () => {},
  };
});

const { ChatView } = await import("../shell/chat/ChatView");
const { receiveFeedItems } = await import("../../lib/feed");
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

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
  localStorage.clear();
  transcriptState.clearListeners();
  Object.assign(getState(), {
    loaded: true,
    assistant: { machine_id: "m", main: "other", conversations: [] },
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

describe("a chat that was cleared", () => {
  let sid = "", runs = 0;
  beforeEach(() => { sid = `cleared-${++runs}`; }); // a chat of its own each time
  const rows: Item[] = [
    userItem("u1", 11, "Question one", "2026-12-20T10:00:00Z", 11), { ...userItem("a1", 12, "Answer one", "2026-12-20T10:00:10Z", 12), role: "assistant" },
    userItem("u2", 13, "Question two", "2026-12-20T11:00:00Z", 13), { ...userItem("a2", 14, "Answer two", "2026-12-20T11:00:10Z", 14), role: "assistant" },
  ];
  const cards = () => [notice("n1", sid, "2026-12-20T10:00:20Z", "Notice one", 1, "u1"), { ...notice("t1", sid, "2026-12-20T10:00:30Z", "Card one", 2, ""), after_item_id: undefined, turn_id: undefined }];
  // what is on the page, from top to bottom
  const shown = () => [...(host.textContent ?? "").matchAll(/(?:Question|Answer|Notice|Card) (?:one|two)/g)].map(([words]) => words);

  async function open(patch: Partial<Transcript>, before: FeedItem[]) {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => new Response(JSON.stringify(String(url).includes("before_clear=1") ? { items: before, clear_floor_at: "2026-12-20T10:30:00Z", clear_floor_seq: 12 } : {}),
      { status: 200, headers: { "Content-Type": "application/json" } })));
    transcriptState.reset({ items: rows, history: "h1", clearFloorSeq: 12, ...patch });
    upsertSession({ machine_id: "m", session_id: sid, title: "Direction", status: "idle", state: "idle", assistant: true, clear_floor_seq: 12 } as Session);
    act(() => root.render(<ChatView mid="m" sid={sid} assistant />));
    for (let i = 0; i < 5; i++) await settle();
  }

  it("shows the messages from before the clear once they are opened, with or without a notice about one of them", async () => {
    await open({ beforeClear: true }, []);
    expect(shown()).toEqual(["Question one", "Answer one", "Question two", "Answer two"]);
    act(() => root.unmount());
    root = createRoot(host);
    await open({ beforeClear: true }, cards());
    expect(shown()).toEqual(["Question one", "Answer one", "Notice one", "Card one", "Question two", "Answer two"]);
  });

  it("shows them in a window onto that part, which a jump to an older message opens", async () => {
    await open({ items: rows.slice(2) }, []);
    act(() => jump.open!({ items: rows.slice(0, 2), history: "h1", beforeClear: true }, () => {}));
    act(() => receiveFeedItems([notice("n0", sid, "2026-12-20T10:00:05Z", "Notice one", 1, "u1")]));
    await settle();
    expect(shown()).toEqual(["Question one", "Answer one", "Notice one"]);
  });

  it("leaves them out of a window onto a message after the clear", async () => {
    await open({ items: rows.slice(2) }, []);
    act(() => jump.open!({ items: rows, history: "h1", beforeClear: false }, () => {}));
    act(() => receiveFeedItems([notice("n2", sid, "2026-12-20T11:00:05Z", "Notice two", 3, "u2")]));
    await settle();
    expect(shown()).toEqual(["Question two", "Answer two", "Notice two"]);
  });

  it("leaves them out until then, also where they are still loaded", async () => {
    await open({}, []);
    act(() => receiveFeedItems([notice("n2", sid, "2026-12-20T11:00:20Z", "Notice two", 3, "u2")]));
    await settle();
    expect(shown()).toEqual(["Question two", "Answer two", "Notice two"]);
  });

  it("leaves them out also when no card names a row", async () => {
    await open({}, []);
    act(() => receiveFeedItems([{ ...cards()[1]!, id: "t2", at: "2026-12-20T11:00:20Z" }]));
    await settle();
    expect(shown()).toEqual(["Question two", "Answer two", "Card one"]);
  });
});
