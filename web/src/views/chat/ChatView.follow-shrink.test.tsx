// @vitest-environment jsdom
// Regression: a reader pinned to the end stays pinned when the content shrinks under them. A press on the view itself
// (its scroll bar, the side margin) often gets no release event (a scroll bar press, pointercancel, a release outside
// the window), so `dragging` stayed set; the browser clamping the offset when the content got shorter (a work group
// folding, the live line ending) then read as a scroll bar drag up and ended following, and the next message left the
// view where it was: the reader had to press "back to bottom". The size observer runs in the frame the content
// shrank, before that clamped scroll event is dispatched, as browsers order them.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.CSS ??= { escape: (s: string) => s.replace(/["\\]/g, "\\$&") };
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  const observers: Array<(entries: ResizeObserverEntry[]) => void> = [];
  g.__resizeObservers = observers;
  g.ResizeObserver = class {
    constructor(cb: (entries: ResizeObserverEntry[]) => void) { observers.push(cb); }
    observe() {} unobserve() {} disconnect() {}
  };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../shell/chat/Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  history: "" as string | undefined,
  replaceEpoch: 0,
  replacing: false,
  loading: false,
  error: "",
  hasMore: true,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  streamEnded: false,
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("./NavRail", async (importOriginal) => ({
  ...await importOriginal<typeof import("./NavRail")>(),
  NavRail: () => null,
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("./InboxBack", () => ({ InboxBack: () => null }));

import { jumpLabel } from "../../lib/disclosure";
import { applyCompleteSessions, reset } from "../../lib/store";
const { ChatView } = await import("../shell/chat/ChatView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

/** The size observers' callbacks, as the browser runs them after layout in the frame the content changed size. */
const sizesChanged = () => {
  for (const cb of (globalThis as unknown as { __resizeObservers: Array<(entries: ResizeObserverEntry[]) => void> }).__resizeObservers) cb([]);
};

let host: HTMLDivElement;
let root: Root;
let size = { scrollHeight: 0, clientHeight: 0 };
let top = 0;

// Opening at a message loads these two on demand. A first load can outlast a case's own wait on a busy host (#52631).
beforeAll(async () => {
  await Promise.all([import("./land-message"), import("../../lib/chat-search-history")]);
}, 60_000);

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200 }))));
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(() => size.scrollHeight);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(() => size.clientHeight);
  top = 0;
  vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation((v: number) => {
    top = Math.max(0, Math.min(v, Math.max(0, size.scrollHeight - size.clientHeight)));
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => {
    for (let i = 0; i < 4; i++) await Promise.resolve();
    root.unmount();
  });
  host.remove();
  reset();
  vi.restoreAllMocks();
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  await Promise.resolve();
});

const row = { machine_id: "mac", session_id: "s1", title: "s1", cwd: "/code", status: "idle", state: "idle" } as Session;

const currentItems: Item[] = [
  { id: "u2#0", seq: 20, ts: "2026-11-21T08:02:00Z", role: "user", kind: "text", text: "current turn" },
  { id: "a2#0", seq: 21, ts: "2026-11-21T08:02:10Z", role: "assistant", kind: "text", text: "current reply" },
];

describe("ChatView stays at the end while content shrinks", () => {
  const render = () => act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
  const openAtEnd = () => {
    size = { scrollHeight: 2000, clientHeight: 800 };
    Object.assign(transcript, {
      items: [], history: "h1", replaceEpoch: 0, replacing: false, loading: true, hasMore: false,
      loadingEarlier: false, earlierPage: undefined, streaming: "", streamEnded: false, loadEarlier: () => Promise.resolve(undefined),
    });
    act(() => applyCompleteSessions([row]));
    render();
    Object.assign(transcript, { items: currentItems, loading: false });
    render();
    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    expect(scroller.scrollTop).toBe(1200);
    act(() => scroller.dispatchEvent(new Event("scroll"))); // the browser's event for the pin itself
    return scroller;
  };

  it.each(["pointercancel", "no release event"])("keeps following after a press on the view that never released (%s) and a clamped scroll", (how) => {
    const scroller = openAtEnd();
    act(() => { scroller.dispatchEvent(new Event("pointerdown", { bubbles: true })); });
    if (how === "pointercancel") act(() => { scroller.dispatchEvent(new Event("pointercancel", { bubbles: true })); });

    // Content gets shorter (a work block folds, the live line ends): the browser clamps scrollTop to the new end, the
    // size observer runs in that frame, and the clamp's scroll event comes after it.
    size = { scrollHeight: 1700, clientHeight: 800 };
    scroller.scrollTop = 900;
    act(() => sizesChanged());
    act(() => scroller.dispatchEvent(new Event("scroll")));

    // New content arrives: the view is still following and moves with it.
    size = { scrollHeight: 2500, clientHeight: 800 };
    Object.assign(transcript, { items: [...currentItems, { id: "a3#0", seq: 22, ts: "2026-11-21T08:03:00Z", role: "assistant", kind: "text", text: "newer" } as Item] });
    render();
    expect(scroller.scrollTop).toBe(1700);
  });

  it("still leaves the end when the scroll bar is really dragged up", () => {
    const scroller = openAtEnd();
    act(() => { scroller.dispatchEvent(new Event("pointerdown", { bubbles: true })); });
    scroller.scrollTop = 900;
    act(() => scroller.dispatchEvent(new Event("scroll")));
    size = { scrollHeight: 2500, clientHeight: 800 };
    Object.assign(transcript, { items: [...currentItems, { id: "a3#0", seq: 22, ts: "2026-11-21T08:03:00Z", role: "assistant", kind: "text", text: "newer" } as Item] });
    render();
    expect(scroller.scrollTop).toBe(900);
  });

  it("keeps the ended reply mounted when the session needs input before its item arrives", async () => {
    const scroller = openAtEnd();
    Object.assign(transcript, { items: [currentItems[0]], streaming: "Reply awaiting its saved item." });
    await act(async () => applyCompleteSessions([{ ...row, state: "working" }]));
    const preview = scroller.querySelector("[data-answer]");
    expect(preview?.textContent).toContain(transcript.streaming);

    await act(async () => applyCompleteSessions([{ ...row, state: "needs_you" }]));
    expect(scroller.querySelector("[data-answer]")).toBe(preview);
    expect(preview?.textContent).toContain(transcript.streaming);

    transcript.streamEnded = true;
    render();
    expect(scroller.querySelector("[data-answer]")).toBe(preview);
    expect(scroller.querySelector("[data-jump-pill]")).toBeNull();
  });

  it("pins before resize delivery when the end marker changes the reply layout", async () => {
    const scroller = openAtEnd();
    Object.assign(transcript, { items: [currentItems[0]], streaming: "The last streamed paragraph." });
    await act(async () => applyCompleteSessions([{ ...row, state: "working" }]));
    expect(scroller.querySelector("[data-answer]")?.textContent).toContain(transcript.streaming);

    // The end marker changes the reply layout without a new item or new words.
    size.scrollHeight += 120;
    transcript.streamEnded = true;
    render();
    expect(scroller.scrollTop).toBe(1320);
    expect(scroller.querySelector("[data-jump-pill]")).toBeNull();
  });

  it("anchors the visible paragraph when work shrinks inside its exchange", async () => {
    const scroller = openAtEnd();
    Object.assign(transcript, { items: [currentItems[0]], streaming: "First paragraph.\n\nReading paragraph.\n\nLast paragraph." });
    const { loadMarkdown } = await import("../../ui/MarkdownOnDemand");
    await loadMarkdown();
    await act(async () => applyCompleteSessions([{ ...row, state: "working" }]));

    let workHeight = 360;
    const paragraph = () => [...scroller.querySelectorAll("[data-answer] p")].find((p) => p.textContent === "Reading paragraph.");
    expect(paragraph()).toBeTruthy();
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this.matches("[data-segment]")) return new DOMRect(0, 400 - top, 800, 1600);
      if (this.matches("[data-answer] p")) {
        const index = [...scroller.querySelectorAll("[data-answer] p")].indexOf(this);
        return new DOMRect(0, 400 + workHeight + index * 280 - top, 800, 40);
      }
      return new DOMRect();
    });
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scroller.scrollTop = 1000;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const before = paragraph()!.getBoundingClientRect().top;
    expect(before).toBe(40);

    workHeight -= 240;
    size.scrollHeight -= 240;
    // Chromium clamps the old scroll position before the layout effect or observer can compensate it.
    scroller.scrollTop = scroller.scrollTop;
    expect(scroller.scrollTop).toBe(960);
    transcript.streamEnded = true;
    render();
    expect(paragraph()!.getBoundingClientRect().top).toBe(before);

    // Geometry can also change asynchronously when rich content finishes loading above the paragraph.
    workHeight += 30;
    size.scrollHeight += 30;
    act(() => sizesChanged());
    expect(paragraph()!.getBoundingClientRect().top).toBe(before);
  });

  it("anchors [data-agent-embed='ready'] on persona:html-card-resize instead of snapping to the bottom", () => {
    const scroller = openAtEnd();
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    const inner = document.createElement("iframe");
    embed.append(inner);
    scroller.append(embed);

    let embedTop = 180;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this === embed) return new DOMRect(0, embedTop, 800, 320);
      return new DOMRect();
    });

    // While pinned at the bottom (atEnd = true, scrollTop = 1200), an AgentEmbed grows by +400px on a tab switch.
    act(() => {
      inner.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2400;
    act(() => sizesChanged());
    // Must stay anchored at 1200 rather than jumping to the new bottom (1600).
    expect(scroller.scrollTop).toBe(1200);

    // If layout shifts the embed top edge downward by +30px during resize, anchor compensation keeps it pinned at 180.
    embedTop = 210;
    act(() => sizesChanged());
    expect(scroller.scrollTop).toBe(1230);

    // On subsequent shrink (-300px) with embed still anchored, ChatView does not snap back to the end.
    embedTop = 180;
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2100;
    act(() => sizesChanged());
    expect(scroller.scrollTop).toBe(1230);

    // After UNFOLD_PAUSE, because the resize left the viewport away from the end (gap = 2600 - 1230 - 800 = 570 > REPIN_NEAR),
    // ChatView exits following via follow(false) and exposes the return-to-bottom jump pill.
    size.scrollHeight = 2600;
    act(() => {
      vi.advanceTimersByTime(350);
    });
    expect(host.textContent).toContain(jumpLabel(false));
  });

  it("keeps scrollTop anchored with 0px drift after UNFOLD_PAUSE and quiet timers on small AgentEmbed growth near the bottom, and silently resumes following when collapsed back to the end", () => {
    const scroller = openAtEnd();
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    scroller.append(embed);

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this === embed) return new DOMRect(0, 180, 800, 320);
      return new DOMRect();
    });

    // Small +90px growth at the bottom (gap = 90 <= REPIN_NEAR 100): must stay anchored at 1200 through 300ms, 600ms, and 1000ms.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2090;
    act(() => sizesChanged());
    expect(scroller.scrollTop).toBe(1200);

    // After UNFOLD_PAUSE (300ms), compensate quiet (600ms), and anchor quiet (1000ms): 0px scrollTop drift and Jump-to-bottom pill visible.
    for (const stepMs of [350, 300, 500]) {
      act(() => {
        vi.advanceTimersByTime(stepMs);
      });
      expect(scroller.scrollTop).toBe(1200);
    }
    expect(host.textContent).toContain(jumpLabel(false));

    // Expanding a second small section (+84px) also keeps scrollTop anchored with 0px drift.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2174;
    act(() => sizesChanged());
    act(() => {
      vi.advanceTimersByTime(1200);
    });
    expect(scroller.scrollTop).toBe(1200);
    expect(host.textContent).toContain(jumpLabel(false));

    // Collapsing both sections back to the original bottom (gap = 0 <= REPIN_AT_BOTTOM) silently resumes following without jumping.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2000;
    act(() => sizesChanged());
    act(() => {
      vi.advanceTimersByTime(350);
    });
    expect(scroller.scrollTop).toBe(1200);
    expect(host.textContent).not.toContain(jumpLabel(false));

    // Once back in following mode, subsequent streaming growth tracks the end naturally.
    size.scrollHeight = 2300;
    act(() => sizesChanged());
    expect(scroller.scrollTop).toBe(1500);
  });

  it("does not snap scrollTop or hijack following when compensate quiet timer fires after a small embedded resize", () => {
    const scroller = openAtEnd();
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    scroller.append(embed);

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this === embed) return new DOMRect(0, 180, 800, 320);
      return new DOMRect();
    });

    // Small +40px growth triggers resize + repeated ResizeObserver ticks that push the 600ms quiet timer past UNFOLD_PAUSE.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2040;
    act(() => sizesChanged());
    act(() => {
      vi.advanceTimersByTime(150);
    });
    // Another layout tick while anchored keeps the 600ms quiet timer armed.
    act(() => sizesChanged());
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(scroller.scrollTop).toBe(1200);
    expect(host.textContent).toContain(jumpLabel(false));
  });

  it("does not let a pending embedded-resize settle timer hijack a navigation started during UNFOLD_PAUSE", () => {
    const scroller = openAtEnd();
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    scroller.append(embed);

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this === embed) return new DOMRect(0, 180, 800, 320);
      return new DOMRect();
    });

    // Start an embedded resize at the bottom (gap = 0), arming UNFOLD_PAUSE (300ms) and quiet (1000ms) timers.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    // Before 300ms elapses, user scrolls up to history and stays away from the bottom.
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scroller.scrollTop = 200;
      scroller.dispatchEvent(new Event("scroll"));
    });
    // Even if timers fire later, scrollTop stays at 200 and Jump-to-bottom stays visible.
    act(() => {
      vi.advanceTimersByTime(1200);
    });
    expect(scroller.scrollTop).toBe(200);
    expect(host.textContent).toContain(jumpLabel(false));
  });

  it("ignores persona:html-card-resize from an off-screen AgentEmbed above the viewport and preserves atEnd following and shiftAbove compensation", () => {
    const scroller = openAtEnd();
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    scroller.append(embed);
    const seg = document.createElement("div");
    seg.setAttribute("data-segment", "");
    scroller.append(seg);

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      // Completely above the scroll container viewport (bottom = -200 <= scRect.top = 0).
      if (this === embed) return new DOMRect(0, -500, 800, 300);
      if (this === seg) return new DOMRect(0, -500, 800, 600);
      return new DOMRect();
    });

    // 1) While following at the bottom (atEnd = true), an off-screen embed resize must NOT clear atEnd or set a disclosure anchor.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2400;
    act(() => sizesChanged());
    expect(scroller.scrollTop).toBe(1600);

    // 2) While scrolled up reading (atEnd = false), an off-screen resize above the viewport must leave normal shiftAbove compensation intact.
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      scroller.scrollTop = 900;
      scroller.dispatchEvent(new Event("scroll"));
    });
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    size.scrollHeight = 2700;
    const observers = (globalThis as unknown as { __resizeObservers: Array<(entries: ResizeObserverEntry[]) => void> }).__resizeObservers;
    act(() => {
      for (const cb of observers) cb([{ target: seg, borderBoxSize: [{ blockSize: 300 }], contentRect: new DOMRect(0, 0, 800, 300) } as unknown as ResizeObserverEntry]);
    });
    act(() => {
      for (const cb of observers) cb([{ target: seg, borderBoxSize: [{ blockSize: 600 }], contentRect: new DOMRect(0, 0, 800, 600) } as unknown as ResizeObserverEntry]);
    });
    expect(scroller.scrollTop).toBe(1200);
  });

  it("ignores persona:html-card-resize while a Jump-to-bottom navigation is active", () => {
    const scroller = openAtEnd();
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    scroller.append(embed);

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this === embed) return new DOMRect(0, 180, 800, 320);
      return new DOMRect();
    });

    // Leave the end so the Jump-to-bottom pill is shown.
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
      scroller.scrollTop = 200;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const jumpBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(jumpLabel(false)));
    expect(jumpBtn).toBeTruthy();

    // Start a jump-to-bottom glide (non-reduced motion uses glide).
    act(() => {
      jumpBtn!.click();
    });

    // An embed resize firing mid-navigation must not abort the jump or clear its target.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });
    // The jump-to-bottom pill stays dismissed (navigation was not aborted back to reading/away).
    expect(host.textContent).not.toContain(jumpLabel(false));
  });

  it("does not abort an in-flight async target navigation (?at= / history fetch) when persona:html-card-resize fires", async () => {
    size = { scrollHeight: 2000, clientHeight: 800 };
    let resolveEarlier!: (page: symbol | undefined) => void;
    let loadEarlierCalls = 0;
    const olderItem: Item = { id: "u1#0", seq: 10, ts: "2026-11-21T08:00:00Z", role: "user", kind: "text", text: "earlier target message" };
    Object.assign(transcript, {
      items: currentItems,
      history: "h1",
      replaceEpoch: 0,
      replacing: false,
      loading: false,
      firstRead: true,
      hasMore: true,
      loadingEarlier: false,
      earlierPage: undefined,
      streaming: "",
      streamEnded: false,
      loadEarlier: () => {
        loadEarlierCalls += 1;
        return new Promise<symbol | undefined>((resolve) => {
          resolveEarlier = resolve;
        });
      },
    });
    act(() => applyCompleteSessions([row]));
    // Open with a deep-link target `landAt="u1#0"` that is not yet in `currentItems`, triggering async history paging.
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage landAt="u1#0" />));

    // Flush lazy module imports (`land-message`, `chat-search-history`) so `loadEarlier` starts.
    vi.useRealTimers();
    for (let i = 0; i < 15 && loadEarlierCalls === 0; i++) {
      await act(async () => {
        await new Promise((r) => setTimeout(r, 10));
      });
    }
    expect(loadEarlierCalls).toBe(1);

    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const embed = document.createElement("div");
    embed.setAttribute("data-agent-embed", "ready");
    scroller.append(embed);
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === scroller) return new DOMRect(0, 0, 800, size.clientHeight);
      if (this === embed) return new DOMRect(0, 180, 800, 320);
      return new DOMRect(0, 200, 800, 40);
    });

    // While the async navigation is still awaiting earlier history, a visible AgentEmbed resizes:
    // this must NOT cancel the navigation epoch or abort the pending target landing.
    act(() => {
      embed.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
    });

    // Deliver the earlier page containing `u1#0` and finish the navigation.
    const origScrollIntoView = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = vi.fn();
    try {
      const page = Symbol("earlier-page");
      Object.assign(transcript, { items: [olderItem, ...currentItems], hasMore: false, earlierPage: page });
      act(() => root.render(<ChatView mid="mac" sid="s1" inPage landAt="u1#0" />));
      await act(async () => {
        resolveEarlier(page);
      });
      for (let i = 0; i < 25 && !scroller.querySelector("[data-search-hit]"); i++) {
        await act(async () => {
          await new Promise((r) => setTimeout(r, 20));
        });
      }

      // The target row was still reached and highlighted (`data-search-hit`), proving navigation was not aborted.
      expect(scroller.querySelector("[data-search-hit]")).not.toBeNull();
    } finally {
      Element.prototype.scrollIntoView = origScrollIntoView;
    }
  });
});
