// @vitest-environment jsdom
import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { getQuotes, setQuotes, type CommentImagePicker } from "../../lib/drafts";
import {
  getMessagePins,
  pinMessage,
  registerPinJumper,
  resetMessagePinsForTests,
  type PinJumpTarget,
} from "../../lib/message-pins";
import { closePanel, getPanel, getPanelHistory, openPanel, SidePanelHeaderContext } from "../../lib/panel";
import { SidePanel } from "../SidePanel";
import {
  ChatActionsContext,
  registerChatActions,
  resetLiveChatActionsForTests,
  type ChatActions,
} from "./chat-actions";
import { preloadCommentBar } from "./CommentBarOverlay";
import { CommentMarks } from "./CommentMarks";
import PinnedMessagePanel, { type MessagePanel } from "./PinnedMessagePanel";
import type { openShareSelection } from "./share-image";

const toastSpy = vi.hoisted(() => vi.fn());
const openShareSelectionMock = vi.hoisted(() => vi.fn<typeof openShareSelection>(async () => {}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: toastSpy }));
vi.mock("./share-image", async (orig) => ({ ...(await orig<typeof import("./share-image")>()), openShareSelection: openShareSelectionMock }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeHighlight {
  ranges: AbstractRange[];
  constructor(...ranges: AbstractRange[]) {
    this.ranges = ranges;
  }
}

let host: HTMLDivElement;
let root: Root;
let highlightsMap: Map<string, FakeHighlight>;
let origCSSDesc: PropertyDescriptor | undefined;
let origHighlightDesc: PropertyDescriptor | undefined;
let origResizeObserverDesc: PropertyDescriptor | undefined;
let origGetClientRects: typeof Range.prototype.getClientRects;

function restoreGlobalProp(name: string, desc: PropertyDescriptor | undefined) {
  if (desc) Object.defineProperty(globalThis, name, desc);
  else Reflect.deleteProperty(globalThis, name);
}

const flushSelection = async () => {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 25));
  });
};

function makeLiveActions(overrides: Partial<ChatActions> = {}): ChatActions {
  return {
    draftKey: "m/s",
    title: "Architecture Chat",
    canCompose: true,
    source: { mid: "m", sid: "s" },
    speaker: "Persona",
    assistant: true,
    images: () => [],
    ...overrides,
  };
}

function highlightTexts(name: string): string[] {
  const h = highlightsMap.get(name);
  if (!h) return [];
  return h.ranges.map((r) => (r as Range).toString());
}

function selectTextIn(el: Element, needle: string): Range {
  const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  for (let node = walk.nextNode() as Text | null; node; node = walk.nextNode() as Text | null) {
    const idx = node.data.indexOf(needle);
    if (idx >= 0) {
      const range = document.createRange();
      range.setStart(node, idx);
      range.setEnd(node, idx + needle.length);
      const sel = document.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      return range;
    }
  }
  throw new Error(`Text "${needle}" not found`);
}

function setPaneRects(el: Element, rect = new DOMRect(600, 48, 560, 600)) {
  el.getBoundingClientRect = () => rect;
}

beforeEach(async () => {
  await initI18n("en");
  await preloadCommentBar();
  resetMessagePinsForTests();
  resetLiveChatActionsForTests();
  closePanel();
  setQuotes("m/s", []);
  toastSpy.mockClear();
  openShareSelectionMock.mockClear();

  highlightsMap = new Map();
  origCSSDesc = Object.getOwnPropertyDescriptor(globalThis, "CSS");
  origHighlightDesc = Object.getOwnPropertyDescriptor(globalThis, "Highlight");
  origResizeObserverDesc = Object.getOwnPropertyDescriptor(globalThis, "ResizeObserver");
  origGetClientRects = Range.prototype.getClientRects;

  Object.defineProperty(globalThis, "CSS", { configurable: true, writable: true, value: { highlights: highlightsMap } });
  Object.defineProperty(globalThis, "Highlight", { configurable: true, writable: true, value: FakeHighlight });
  Object.defineProperty(globalThis, "ResizeObserver", {
    configurable: true,
    writable: true,
    value: class FakeResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  });
  Range.prototype.getClientRects = function fakeRects() {
    const rect = { left: 640, top: 120, right: 780, bottom: 140, width: 140, height: 20, x: 640, y: 120, toJSON: () => ({}) } as DOMRect;
    return [rect] as unknown as DOMRectList;
  };

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.getSelection()?.removeAllRanges();
  closePanel();
  resetMessagePinsForTests();
  resetLiveChatActionsForTests();
  setQuotes("m/s", []);
  restoreGlobalProp("CSS", origCSSDesc);
  restoreGlobalProp("Highlight", origHighlightDesc);
  restoreGlobalProp("ResizeObserver", origResizeObserverDesc);
  Range.prototype.getClientRects = origGetClientRects;
  vi.restoreAllMocks();
});

describe("PinnedMessagePanel", () => {
  it("renders full Markdown (headings, table, code, list) from live pin store and switches among multiple pins", () => {
    const md1 = [
      "## Architecture Plan",
      "",
      "| Stage | Goal |",
      "| --- | --- |",
      "| Phase 1 | Core store |",
      "",
      "- Keep first screen light",
      "- Reuse semantic tokens",
      "",
      "```ts",
      "const ready = true;",
      "```",
    ].join("\n");

    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant", ts: "2026-12-07T10:15:00Z" }, md1, 10);
    pinMessage({ mid: "m", sid: "s", id: "a2#0", lineId: "seg:u2#0", role: "assistant", ts: "2026-12-07T10:20:00Z" }, "Second pinned explanation with details.", 20);

    const p1: MessagePanel = { kind: "message", mid: "m", sid: "s", id: "a1#0", speaker: "Persona" };
    openPanel({ kind: "link", url: "https://example.com" });
    openPanel(p1, { push: true });

    const onClose = vi.fn();
    const onBack = vi.fn();
    act(() => {
      root.render(
        <SidePanelHeaderContext.Provider value={{ back: onBack }}>
          <PinnedMessagePanel panel={p1} onClose={onClose} />
        </SidePanelHeaderContext.Provider>,
      );
    });

    // Full Markdown elements render cleanly.
    expect(host.querySelector("h2")?.textContent).toBe("Architecture Plan");
    expect(host.querySelector("table")).not.toBeNull();
    expect(host.querySelector("pre")).not.toBeNull();
    expect(host.querySelectorAll("li")).toHaveLength(2);
    // Matching transcript anchor attributes are present on the message body.
    expect(host.querySelector('[data-items="a1#0"][data-answer="true"]')).not.toBeNull();
    // Back from the side panel is wired through PanelHeader.
    const backBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidepanel.back")}"]`);
    expect(backBtn).not.toBeNull();
    act(() => backBtn!.click());
    expect(onBack).toHaveBeenCalledTimes(1);

    // Multi-pin switcher shows 1/2 and switches in place without pushing history.
    const switcher = host.querySelector<HTMLButtonElement>("[data-pinned-panel-switcher]")!;
    expect(switcher.textContent).toContain("1/2");
    act(() => switcher.click());

    const items = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
    expect(items).toHaveLength(2);
    act(() => items[1]!.click());

    const next = getPanel();
    expect(next).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a2#0" });
    expect(getPanelHistory()).toEqual([{ kind: "link", url: "https://example.com" }]);
  });

  it("locates original message in chat and toggles pin/unpin cleanly (preserving reading content on unpin)", () => {
    const jumped: PinJumpTarget[] = [];
    const unregister = registerPinJumper("m", "s", (target) => {
      jumped.push(target);
    });

    try {
      pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Keep reading even after unpinning.");
      const panel: MessagePanel = { kind: "message", mid: "m", sid: "s", id: "a1#0" };
      const onClose = vi.fn();

      act(() => {
        root.render(<PinnedMessagePanel panel={panel} onClose={onClose} />);
      });

      const locateBtn = host.querySelector<HTMLButtonElement>("[data-pinned-panel-locate]")!;
      expect(locateBtn).not.toBeNull();
      act(() => locateBtn.click());
      expect(jumped).toEqual([{ id: "a1#0", lineId: "seg:u1#0" }]);

      // Unpinning removes from store while keeping the current message readable in place.
      const pinBtn = host.querySelector<HTMLButtonElement>("[data-pinned-panel-pin]")!;
      expect(pinBtn.getAttribute("aria-pressed")).toBe("true");
      act(() => pinBtn.click());
      expect(getMessagePins("m", "s")).toHaveLength(0);
      expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
      expect(host.querySelector("[data-pinned-message-body]")?.textContent).toContain("Keep reading even after unpinning.");

      // Re-pinning restores it to the store.
      act(() => pinBtn.click());
      expect(getMessagePins("m", "s").map((p) => p.id)).toEqual(["a1#0"]);
      expect(pinBtn.getAttribute("aria-pressed")).toBe("true");
    } finally {
      unregister();
    }
  });

  it("renders unpinned message snapshot directly from panel payload and informs when at 3-pin cap", () => {
    pinMessage({ mid: "m", sid: "s", id: "p1", role: "assistant" }, "Pin 1");
    pinMessage({ mid: "m", sid: "s", id: "p2", role: "assistant" }, "Pin 2");
    pinMessage({ mid: "m", sid: "s", id: "p3", role: "assistant" }, "Pin 3");

    const panel: MessagePanel = {
      kind: "message",
      mid: "m",
      sid: "s",
      id: "u4",
      role: "user",
      text: "Snapshot message opened without pinning first.",
      excerpt: "Snapshot message opened without pinning first.",
    };

    act(() => {
      root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
    });

    expect(host.querySelector("[data-pinned-message-body]")?.textContent).toContain("Snapshot message opened without pinning first.");
    expect(host.querySelector('[data-items="u4"][data-user-bubble]')).not.toBeNull();
    expect(host.querySelector('[data-items="u4"][data-answer]')).toBeNull();
    const pinBtn = host.querySelector<HTMLButtonElement>("[data-pinned-panel-pin]")!;
    expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
    act(() => pinBtn.click());
    expect(toastSpy).toHaveBeenCalledWith(t("chat-messagepins.limit_reached", { max: 3 }), "info");
  });

  it("opens unified CommentBar in writable sessions (C shortcut, inline comment, side question, share image, comment images) without rendering the read-only selection bar", async () => {
    const sideQuestion = vi.fn();
    const shareSelection = vi.fn();
    const onAddCommentImages = vi.fn<CommentImagePicker>(async () => {});
    const unregister = registerChatActions("m", "s", {
      actions: makeLiveActions({ sideQuestion, shareSelection }),
      onAddCommentImages,
    });

    try {
      const panel: MessagePanel = {
        kind: "message",
        mid: "m",
        sid: "s",
        id: "a1#0",
        role: "assistant",
        speaker: "Persona",
        text: "Deterministic state transitions keep UI feedback immediate.",
      };

      act(() => {
        root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
      });
      const body = host.querySelector("[data-pinned-message-body]")!;
      setPaneRects(body);

      selectTextIn(body, "Deterministic state transitions");
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();

      const bar = document.querySelector("[data-comment-bar]");
      expect(bar).not.toBeNull();
      expect(document.querySelector("[data-pinned-selection-bar]")).toBeNull();
      expect(bar!.querySelector(`button[aria-label="${t("chat-comments.copy_selection")}"]`)).not.toBeNull();
      expect(bar!.querySelector(`button[aria-label="${t("chat-comments.share_image")}"]`)).not.toBeNull();
      expect(bar!.querySelector(`button[aria-label="${t("side-question.action")}"]`)).not.toBeNull();
      expect(bar!.querySelector(`button[aria-label="${t("chat-comments.add_images")}"]`)).not.toBeNull();
      expect(bar!.querySelector("[data-comment-shortcut]")?.textContent).toBe("C");

      // Pressing C focuses the inline comment input.
      act(() => {
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "c", bubbles: true, cancelable: true }));
      });
      const input = bar!.querySelector<HTMLTextAreaElement>("textarea")!;
      expect(document.activeElement).toBe(input);

      // Save an empty-note quick quote directly via ✓.
      act(() => {
        bar!.querySelector<HTMLButtonElement>("[data-comment-save]")!.click();
      });

      const quotes = getQuotes("m/s").list;
      expect(quotes).toHaveLength(1);
      expect(quotes[0]).toMatchObject({
        text: "Deterministic state transitions",
        comment: { body: "", anchor: { item: "a1#0" } },
      });
      expect(host.querySelector('[data-comment-pin="1"]')).not.toBeNull();
      expect(document.querySelector("[data-comment-bar]")).toBeNull();

      // Re-selecting and clicking Side question delegates to ChatActions.sideQuestion.
      selectTextIn(body, "UI feedback immediate");
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();
      const sideBtn = document.querySelector<HTMLButtonElement>(`[data-comment-bar] button[aria-label="${t("side-question.action")}"]`)!;
      act(() => sideBtn.click());
      expect(sideQuestion).toHaveBeenCalledWith(expect.objectContaining({
        text: "UI feedback immediate",
        source: { label: "Architecture Chat", url: "/s/m/s?at=a1%230" },
      }));

      // Re-selecting and clicking Share as image invokes ChatActions.shareSelection with a normalized snapshot.
      selectTextIn(body, "keep UI feedback");
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();
      const shareBtn = document.querySelector<HTMLButtonElement>(`[data-comment-bar] button[aria-label="${t("chat-comments.share_image")}"]`)!;
      await act(async () => {
        shareBtn.click();
        await vi.dynamicImportSettled();
      });
      await vi.waitFor(() => expect(shareSelection).toHaveBeenCalledTimes(1));
      expect(shareSelection.mock.calls[0]![0]).toMatchObject({
        role: "assistant",
        itemId: "a1#0",
        speaker: "Persona",
      });
      expect(shareSelection.mock.calls[0]![0].snapshot.plainText).toBe("keep UI feedback");
    } finally {
      unregister();
    }
  });

  it("keeps saved comment highlights and numbered pins live-synced across left transcript and PinnedMessagePanel with in-place edit and delete", async () => {
    const actions = makeLiveActions();
    const unregister = registerChatActions("m", "s", { actions });
    const fullText = "Single source of truth keeps both reading panes aligned.";

    function SplitView({ showPanel }: { showPanel: boolean }) {
      const leftScroller = useRef<HTMLDivElement | null>(null);
      return (
        <div>
          <ChatActionsContext.Provider value={actions}>
            <div ref={leftScroller} data-left-transcript style={{ position: "relative" }}>
              <div>
                <div data-items="a1#0" data-answer="true">
                  <p>{fullText}</p>
                </div>
              </div>
              <CommentMarks scroller={leftScroller} />
            </div>
          </ChatActionsContext.Provider>
          {showPanel && (
            <PinnedMessagePanel
              panel={{ kind: "message", mid: "m", sid: "s", id: "a1#0", role: "assistant", speaker: "Persona", text: fullText }}
              onClose={() => {}}
            />
          )}
        </div>
      );
    }

    try {
      act(() => {
        root.render(<SplitView showPanel />);
      });
      const rightBody = host.querySelector("[data-pinned-message-body]")!;
      setPaneRects(rightBody);

      // Select words in the right panel and save a comment with an inline note.
      selectTextIn(rightBody, "Single source of truth");
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();

      const input = document.querySelector<HTMLTextAreaElement>("[data-comment-bar] textarea")!;
      act(() => {
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
        setter.call(input, "Check consistency");
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      act(() => {
        document.querySelector<HTMLButtonElement>("[data-comment-bar] [data-comment-save]")!.click();
      });

      // Both left transcript and right panel render pin #1 and contribute ranges to CSS.highlights.
      const leftPin = host.querySelector<HTMLButtonElement>('[data-left-transcript] [data-comment-pin="1"]');
      const rightPin = host.querySelector<HTMLButtonElement>('[data-pinned-message-body] [data-comment-pin="1"]');
      expect(leftPin).not.toBeNull();
      expect(rightPin).not.toBeNull();
      expect(highlightTexts("persona-comment")).toEqual(["Single source of truth", "Single source of truth"]);
      expect(getQuotes("m/s").list[0]?.comment?.body).toBe("Check consistency");

      // Click the right panel's numbered pin to edit in place.
      rightPin!.getBoundingClientRect = () => new DOMRect(790, 120, 16, 16);
      act(() => rightPin!.click());
      const editInput = document.querySelector<HTMLTextAreaElement>("[data-comment-bar] textarea")!;
      expect(editInput.value).toBe("Check consistency");
      act(() => {
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
        setter.call(editInput, "Updated note");
        editInput.dispatchEvent(new Event("input", { bubbles: true }));
      });
      act(() => {
        document.querySelector<HTMLButtonElement>("[data-comment-bar] [data-comment-save]")!.click();
      });
      expect(getQuotes("m/s").list[0]?.comment?.body).toBe("Updated note");

      // Closing the right panel leaves the left transcript's highlight intact.
      act(() => {
        root.render(<SplitView showPanel={false} />);
      });
      expect(highlightTexts("persona-comment")).toEqual(["Single source of truth"]);

      // Reopening the right panel restores both highlights, then deleting via right pin removes from both panes.
      act(() => {
        root.render(<SplitView showPanel />);
      });
      expect(highlightTexts("persona-comment")).toEqual(["Single source of truth", "Single source of truth"]);
      const reopenedRightPin = host.querySelector<HTMLButtonElement>('[data-pinned-message-body] [data-comment-pin="1"]')!;
      reopenedRightPin.getBoundingClientRect = () => new DOMRect(790, 120, 16, 16);
      act(() => reopenedRightPin.click());
      act(() => {
        document.querySelector<HTMLButtonElement>("[data-comment-bar] [data-comment-delete]")!.click();
      });
      expect(getQuotes("m/s").list).toHaveLength(0);
      expect(host.querySelector('[data-left-transcript] [data-comment-pin="1"]')).toBeNull();
      expect(host.querySelector('[data-pinned-message-body] [data-comment-pin="1"]')).toBeNull();
      expect(highlightsMap.has("persona-comment")).toBe(false);
    } finally {
      unregister();
    }
  });

  it("degrades gracefully to copy + share-image selection bar when read-only (canCompose: false) or unmounted", async () => {
    const shareSelection = vi.fn();
    const unregister = registerChatActions("m", "s", {
      actions: makeLiveActions({ canCompose: false, shareSelection }),
    });

    try {
      const panel: MessagePanel = {
        kind: "message",
        mid: "m",
        sid: "s",
        id: "a1#0",
        role: "assistant",
        speaker: "Persona",
        ts: "2026-12-08T10:15:00Z",
        text: "Read-only archived content remains selectable for copying and sharing.",
      };

      act(() => {
        root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
      });
      const body = host.querySelector("[data-pinned-message-body]")!;
      setPaneRects(body);

      selectTextIn(body, "archived content");
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();

      // Must NOT open CommentBar or offer write/quote controls.
      expect(document.querySelector("[data-comment-bar]")).toBeNull();
      const roBar = document.querySelector("[data-pinned-selection-bar]");
      expect(roBar).not.toBeNull();
      expect(roBar!.querySelector("[data-pinned-quote-ask]")).toBeNull();
      expect(roBar!.querySelector("[data-pinned-selection-copy]")).not.toBeNull();
      const shareBtn = roBar!.querySelector<HTMLButtonElement>("[data-pinned-selection-share-image]")!;
      expect(shareBtn).not.toBeNull();

      await act(async () => {
        shareBtn.click();
        await vi.dynamicImportSettled();
      });
      await vi.waitFor(() => expect(shareSelection).toHaveBeenCalledTimes(1));
      expect(document.querySelector("[data-pinned-selection-bar]")).toBeNull();
      expect(shareSelection.mock.calls[0]![0].snapshot.plainText).toBe("archived content");
    } finally {
      unregister();
    }
  });

  it("shares a normalized selection snapshot as an image when no live ChatView is mounted (fallback path, #26108)", async () => {
    const panel: MessagePanel = {
      kind: "message",
      mid: "m",
      sid: "s",
      id: "a1#0",
      role: "assistant",
      speaker: "Persona",
      ts: "2026-12-08T10:15:00Z",
      text: "1. First step\n2. Second step\n3. Third step starts with backoff.\n4. Fourth step caps delay cleanly.",
    };

    act(() => {
      root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
    });

    const lis = host.querySelectorAll("[data-pinned-message-body] ol > li");
    expect(lis.length).toBe(4);
    const startText = lis[2]!.firstChild as Text;
    const endText = lis[3]!.firstChild as Text;
    const range = document.createRange();
    range.setStart(startText, startText.data.indexOf("starts with"));
    range.setEnd(endText, endText.data.indexOf(" cleanly."));
    const sel = document.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    act(() => {
      document.dispatchEvent(new Event("selectionchange"));
    });
    await flushSelection();

    expect(document.querySelector("[data-comment-bar]")).toBeNull();
    const shareBtn = document.querySelector<HTMLButtonElement>("[data-pinned-selection-share-image]");
    expect(shareBtn).not.toBeNull();
    expect(shareBtn?.getAttribute("aria-label")).toBe(t("chat-messagepins.share_image"));

    await act(async () => {
      shareBtn!.click();
      await vi.dynamicImportSettled();
    });

    await vi.waitFor(() => expect(openShareSelectionMock).toHaveBeenCalledTimes(1));
    expect(document.querySelector("[data-pinned-selection-bar]")).toBeNull();
    const [chatArg, inputArg] = openShareSelectionMock.mock.calls[0]!;
    expect(chatArg).toMatchObject({ mid: "m", sid: "s" });
    expect(inputArg).toMatchObject({
      role: "assistant",
      itemId: "a1#0",
      speaker: "Persona",
      ts: "2026-12-08T10:15:00Z",
    });
    expect(inputArg.snapshot.hasPartialEdges).toBe(true);
    expect(inputArg.snapshot.html).toContain('start="3"');
    expect(inputArg.snapshot.html).toContain("share-ellipsis");
    expect(inputArg.snapshot.expandedHtml).toContain('start="3"');
    expect(inputArg.snapshot.expandedHtml).not.toContain("share-ellipsis");
  });

  it("shares code blocks and Markdown tables directly from the side reading panel (#27075)", async () => {
    const panel: MessagePanel = {
      kind: "message",
      mid: "m",
      sid: "s",
      id: "a2#0",
      role: "assistant",
      speaker: "Persona",
      ts: "2026-12-09T11:00:00Z",
      text: "```ts\nconst ok = true;\n```\n\n| Metric | Value |\n| --- | --- |\n| Latency | 12ms |",
    };

    act(() => {
      root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
    });

    const codeShare = host.querySelector<HTMLButtonElement>("[data-code-share]");
    const tableShare = host.querySelector<HTMLButtonElement>("[data-table-share]");
    expect(codeShare).not.toBeNull();
    expect(tableShare).not.toBeNull();

    await act(async () => {
      codeShare!.click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => expect(openShareSelectionMock).toHaveBeenCalledTimes(1));

    await act(async () => {
      tableShare!.click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => expect(openShareSelectionMock).toHaveBeenCalledTimes(2));

    const [, codeInput] = openShareSelectionMock.mock.calls[0]!;
    expect(codeInput).toMatchObject({ role: "assistant", itemId: "a2#0", speaker: "Persona", ts: "2026-12-09T11:00:00Z" });
    expect(codeInput.snapshot.hasPartialEdges).toBe(false);
    expect(codeInput.snapshot.html).toContain("data-code-block");
    expect(codeInput.snapshot.html).toContain("ts");
    expect(codeInput.snapshot.html).not.toContain("<button");

    const [, tableInput] = openShareSelectionMock.mock.calls[1]!;
    expect(tableInput.snapshot.hasPartialEdges).toBe(false);
    expect(tableInput.snapshot.html).toContain("<thead>");
    expect(tableInput.snapshot.html).not.toContain("data-table-copy");
    expect(tableInput.snapshot.html).not.toContain("<button");
  });

  it("lazy-loads PinnedMessagePanel inside SidePanel when kind: message is opened", async () => {
    act(() => {
      openPanel({
        kind: "message",
        mid: "m",
        sid: "s",
        id: "a1#0",
        role: "assistant",
        text: "Lazy loaded side-by-side message body.",
      });
      root.render(<SidePanel />);
    });

    for (let i = 0; i < 40 && !host.querySelector('[data-pinned-message-panel="a1#0"]'); i++) {
      await act(async () => {
        await vi.dynamicImportSettled();
        await new Promise((r) => setTimeout(r, 15));
      });
    }

    expect(host.querySelector("aside")?.getAttribute("aria-label")).toBe(t("chat-messagepins.panel_title"));
    expect(host.querySelector('[data-pinned-message-panel="a1#0"]')?.textContent).toContain("Lazy loaded side-by-side message body.");
  });
});
