// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Markdown } from "./Markdown";
import { PIN_DELAY } from "./table-scrollbar";

// A wide table's scrollbar pinned to the chat's bottom edge (#30164). jsdom has no layout: each table's widths are
// set by hand, the ResizeObserver reports when the test says so, and the IntersectionObserver whose root is the chat's
// bottom edge reports a table crossing that edge (isIntersecting) or not.

class FakeResize {
  static all: FakeResize[] = [];
  targets: Element[] = [];
  constructor(readonly report: ResizeObserverCallback) {
    FakeResize.all.push(this);
  }
  observe(el: Element) {
    this.targets.push(el);
  }
  unobserve() {}
  disconnect() {
    this.targets = [];
  }
}

class FakeIntersection {
  static all: FakeIntersection[] = [];
  targets: Element[] = [];
  disconnected = false;
  constructor(
    readonly report: IntersectionObserverCallback,
    readonly options: IntersectionObserverInit,
  ) {
    FakeIntersection.all.push(this);
  }
  observe(el: Element) {
    this.targets.push(el);
  }
  unobserve() {}
  disconnect() {
    this.disconnected = true;
  }
}

const wideTable = ["| Path | Finding | Link |", "| --- | --- | --- |", "| a | b | c |", "| d | e | f |"].join("\n");

let host: HTMLDivElement;
let chat: HTMLDivElement;
let root: Root;
let finePointer = true;

beforeEach(() => {
  vi.useFakeTimers();
  FakeResize.all = [];
  FakeIntersection.all = [];
  vi.stubGlobal("ResizeObserver", FakeResize);
  vi.stubGlobal("IntersectionObserver", FakeIntersection);
  finePointer = true;
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query === "(pointer: fine)" && finePointer,
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }));
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  host.style.position = "relative";
  chat = document.createElement("div");
  chat.setAttribute("data-chat-scroll", "");
  host.append(chat);
  document.body.append(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function render(text: string, into: Element = chat) {
  const content = document.createElement("div");
  content.setAttribute("data-chat-content", "");
  into.append(content);
  root = createRoot(content);
  act(() => root.render(createElement(Markdown, { text })));
  return [...content.querySelectorAll("table")];
}

function size(table: HTMLTableElement, scrollWidth: number, clientWidth: number) {
  Object.defineProperty(table, "scrollWidth", { configurable: true, get: () => scrollWidth });
  Object.defineProperty(table, "clientWidth", { configurable: true, get: () => clientWidth });
}

/** The tables' ResizeObserver report (TableBlock's, one for every table), after layout, naming this table. */
function laidOut(table: HTMLTableElement) {
  const obs = FakeResize.all.find((o) => o.targets.includes(table));
  expect(obs).toBeDefined();
  act(() => obs!.report([{ target: table } as unknown as ResizeObserverEntry], obs as unknown as ResizeObserver));
}

function watcher(table: HTMLTableElement) {
  return FakeIntersection.all.find((o) => o.targets.includes(table) && !o.disconnected);
}

function crossing(table: HTMLTableElement, on: boolean) {
  const io = watcher(table);
  expect(io).toBeDefined();
  act(() => io!.report([{ isIntersecting: on, target: table } as unknown as IntersectionObserverEntry], io as unknown as IntersectionObserver));
}

/** The bars showing (between showings a chat's bar stays in it, hidden). */
const bars = () => [...document.querySelectorAll<HTMLElement>("[data-table-scrollbar]")].filter((b) => !(b.parentElement as HTMLElement).hidden);

describe("pinned table scrollbar", () => {
  it("adds nothing for a table that fits its column", () => {
    const [table] = render(wideTable);
    size(table, 400, 400);
    laidOut(table);
    expect(FakeIntersection.all).toHaveLength(0);
    expect(bars()).toHaveLength(0);
  });

  it("watches a wide table against the chat's bottom edge, with no layout read as it mounts (#2905)", () => {
    const rect = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect");
    const [table] = render(wideTable);
    expect(FakeIntersection.all).toHaveLength(0);
    size(table, 1200, 600);
    laidOut(table);
    const io = watcher(table)!;
    expect(io.options.root).toBe(chat);
    // the root is the chat's box with its top moved down its whole height: its bottom edge
    expect(io.options.rootMargin).toBe("-100% 0px 0px 0px");
    expect(rect).not.toHaveBeenCalled();
  });

  it("shows the bar while the table crosses the bottom edge, and removes it once the table's own bar is on screen", () => {
    // the chat sits on a page or panel of its own color; the scroll box itself is see-through
    host.style.backgroundColor = "rgb(247, 247, 249)";
    const [table] = render(wideTable);
    size(table, 1200, 600);
    laidOut(table);
    crossing(table, true);
    expect(bars()).toHaveLength(0);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    const [bar] = bars();
    expect(bar).toBeDefined();
    // in the chat's scroll box after the messages, on a sticky line: never in a message (copy, share image, export)
    expect(bar.closest("[data-chat-content]")).toBeNull();
    expect(bar.closest(".md-table")).toBeNull();
    expect(bar.parentElement?.parentElement).toBe(chat);
    expect(bar.parentElement?.className).toContain("sticky");
    expect(bar.parentElement?.className).toContain("bottom-0");
    // as wide as the table's scrollport, scrolling as far as the table
    expect(bar.style.width).toBe("600px");
    expect((bar.firstElementChild as HTMLElement).style.width).toBe("1200px");
    expect(bar.className).toContain("overflow-x-auto");
    // its band hides the cut-off row under the thumb, in the color behind the chat
    expect(bar.style.backgroundColor).toBe("rgb(247, 247, 249)");
    // a pointer aid only: hidden from screen readers, out of the tab order
    expect(bar.getAttribute("aria-hidden")).toBe("true");
    expect(bar.tabIndex).toBe(-1);

    crossing(table, false);
    expect(bars()).toHaveLength(0);
    expect((bar.parentElement as HTMLElement).hidden).toBe(true);
  });

  it("shows nothing for a crossing shorter than the delay (a streaming table before the chat follows it)", () => {
    const [table] = render(wideTable);
    size(table, 1200, 600);
    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY / 2));
    crossing(table, false);
    act(() => vi.advanceTimersByTime(PIN_DELAY * 4));
    expect(bars()).toHaveLength(0);
  });

  it("scrolls the table when the bar is dragged, and follows the table scrolled by itself", () => {
    const [table] = render(wideTable);
    size(table, 1200, 600);
    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    const [bar] = bars();

    bar.scrollLeft = 300;
    bar.dispatchEvent(new Event("scroll"));
    expect(table.scrollLeft).toBe(300);

    // a trackpad or Shift+wheel on the table
    table.scrollLeft = 120;
    table.dispatchEvent(new Event("scroll"));
    expect(bar.scrollLeft).toBe(120);

    // a press on the bar leaves the focus where it was
    const press = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    bar.dispatchEvent(press);
    expect(press.defaultPrevented).toBe(true);
  });

  it("starts at the table's current scroll", () => {
    const [table] = render(wideTable);
    size(table, 1200, 600);
    table.scrollLeft = 250;
    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    expect(bars()[0].scrollLeft).toBe(250);
  });

  it("shows one bar in a chat with several wide tables: the one crossing the bottom edge", () => {
    const [first, second] = render(`${wideTable}\n\nbetween\n\n${wideTable}`);
    size(first, 1200, 600);
    size(second, 900, 500);
    laidOut(first);
    laidOut(second);
    expect(watcher(first)).toBeDefined();
    expect(watcher(second)).toBeDefined();

    crossing(first, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    expect(bars().map((b) => b.style.width)).toEqual(["600px"]);

    // scrolled on: the first table's bottom edge comes up, the second crosses the edge
    crossing(first, false);
    crossing(second, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    expect(bars().map((b) => b.style.width)).toEqual(["500px"]);

    // two crossing at once (a table in another's cell): still one bar, the latest
    crossing(first, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    expect(bars().map((b) => b.style.width)).toEqual(["600px"]);
  });

  it("puts its line in the chat once, as a table is first found wide, then only shows and hides it", () => {
    // A child added to or taken from the chat's scroll box changes its last child, and the browser restyles every message
    // under it: in a long chat a frame or more, each time the bar came or went mid-scroll (#30164).
    const [first, second] = render(`${wideTable}\n\nbetween\n\n${wideTable}`);
    size(first, 1200, 600);
    size(second, 900, 500);
    laidOut(first);
    laidOut(second);
    const lines = [...chat.children].filter((el) => el.querySelector("[data-table-scrollbar]"));
    expect(lines).toHaveLength(1);
    expect((lines[0] as HTMLElement).hidden).toBe(true);
    const moves = new MutationObserver(() => {});
    moves.observe(chat, { childList: true });

    crossing(first, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    crossing(first, false);
    crossing(second, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    // the first takes the bar over again: the second, leaving the edge after that, does not hide it
    crossing(first, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    crossing(second, false);
    const [bar] = bars();
    expect(bar.style.width).toBe("600px");
    // and the bar drives the first table only
    bar.scrollLeft = 200;
    bar.dispatchEvent(new Event("scroll"));
    expect(first.scrollLeft).toBe(200);
    expect(second.scrollLeft).toBe(0);
    crossing(first, false);
    expect(bars()).toHaveLength(0);
    expect(moves.takeRecords()).toEqual([]);
    moves.disconnect();
  });

  it("removes the bar when the table stops overflowing or goes away", () => {
    const [table] = render(wideTable);
    size(table, 1200, 600);
    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    expect(bars()).toHaveLength(1);

    // the chat got wider: the table fits now
    const io = watcher(table)!;
    size(table, 1200, 1200);
    laidOut(table);
    expect(bars()).toHaveLength(0);
    expect(io.disconnected).toBe(true);

    size(table, 1200, 600);
    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    expect(bars()).toHaveLength(1);
    act(() => root.unmount());
    expect(bars()).toHaveLength(0);
  });

  it("places the bar again when the chat is resized", () => {
    const [table] = render(wideTable);
    size(table, 1200, 600);
    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    // the bar's own watch on the chat; the tables' one watches it too, for a tall table's header (table-head.test.tsx)
    const chatSize = FakeResize.all.find((o) => o.targets.includes(chat) && !o.targets.includes(table));
    expect(chatSize).toBeDefined();
    size(table, 1200, 700);
    act(() => chatSize!.report([], chatSize as unknown as ResizeObserver));
    expect(bars()[0].style.width).toBe("700px");
  });

  it("adds nothing under a touch screen, which swipes the table itself", () => {
    finePointer = false;
    const [table] = render(wideTable);
    size(table, 1200, 600);
    laidOut(table);
    expect(FakeIntersection.all).toHaveLength(0);
  });

  it("leaves tables outside a chat, and in a box of their own inside one, alone", () => {
    const page = document.createElement("div");
    document.body.append(page);
    const [doc] = render(wideTable, page);
    size(doc, 1200, 600);
    laidOut(doc);
    act(() => root.unmount());
    page.remove();

    const fold = document.createElement("div");
    fold.setAttribute("data-fold-scroll", "");
    chat.append(fold);
    const [folded] = render(wideTable, fold);
    size(folded, 1200, 600);
    laidOut(folded);
    expect(FakeIntersection.all).toHaveLength(0);
  });

  it("ignores ancestor WAAPI translateX during SidePanel close and clears transient transform on settlement", async () => {
    const [table] = render(wideTable);
    const content = table.closest<HTMLElement>("[data-chat-content]")!;
    size(table, 1200, 974);
    Object.defineProperty(table, "clientLeft", { configurable: true, get: () => 1 });
    let lineLeft = 353;
    let layoutTableLeft = 385;
    let shift = 0;
    table.getBoundingClientRect = () => new DOMRect(layoutTableLeft + shift, 0, 976, 400);

    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    const [bar] = bars();
    const line = bar.parentElement as HTMLElement;
    line.getBoundingClientRect = () => new DOMRect(lineLeft, 800, 1152, 0);

    // SidePanel closes: chat widens immediately so mx-auto adds 56px, while [data-chat-content] animates -56px -> none.
    layoutTableLeft = 441;
    shift = -56;
    content.style.transform = "matrix(1, 0, 0, 1, -56, 0)";
    let resolveFinished!: () => void;
    const anim = {
      playState: "running" as AnimationPlayState,
      finished: new Promise<Animation>((resolve) => {
        resolveFinished = () => resolve(anim as unknown as Animation);
      }),
    };
    content.getAnimations = () => [anim as unknown as Animation];

    const chatSize = FakeResize.all.find((o) => o.targets.includes(chat) && !o.targets.includes(table))!;
    act(() => chatSize.report([], chatSize as unknown as ResizeObserver));

    // Layout left strips the -56px ancestor transform (441 + 1 - 353 = 89px) instead of pinning the poisoned 33px,
    // while transiently mirroring -56px so the bar tracks the table during the animation.
    expect(bar.style.left).toBe("89px");
    expect(bar.style.transform).toBe("translateX(-56.00px)");

    // Animation finishes and cancels: transform clears and final left remains exact without another ResizeObserver event.
    shift = 0;
    content.style.transform = "none";
    anim.playState = "finished";
    await act(async () => {
      resolveFinished();
      await Promise.resolve();
    });
    expect(bar.style.left).toBe("89px");
    expect(bar.style.transform).toBe("");
  });

  it("stays aligned across Sidebar collapse and SidePanel open WAAPI animations even when cancelled", async () => {
    const [table] = render(wideTable);
    const content = table.closest<HTMLElement>("[data-chat-content]")!;
    size(table, 1200, 974);
    Object.defineProperty(table, "clientLeft", { configurable: true, get: () => 1 });
    let lineLeft = 285;
    let layoutTableLeft = 407;
    let shift = 0;
    table.getBoundingClientRect = () => new DOMRect(layoutTableLeft + shift, 0, 976, 400);

    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    const [bar] = bars();
    const line = bar.parentElement as HTMLElement;
    line.getBoundingClientRect = () => new DOMRect(lineLeft, 800, 1448, 0);

    const chatSize = FakeResize.all.find((o) => o.targets.includes(chat) && !o.targets.includes(table))!;

    // Sidebar collapses: chat shifts left to 57 and [data-chat-content] animates +114px -> none.
    lineLeft = 57;
    layoutTableLeft = 293;
    shift = 114;
    content.style.transform = "matrix(1, 0, 0, 1, 114, 0)";
    let rejectCollapse!: (err: unknown) => void;
    const collapseAnim = {
      playState: "running" as AnimationPlayState,
      finished: new Promise<Animation>((_resolve, reject) => {
        rejectCollapse = reject;
      }),
    };
    content.getAnimations = () => [collapseAnim as unknown as Animation];

    act(() => chatSize.report([], chatSize as unknown as ResizeObserver));
    expect(bar.style.left).toBe("237px");
    expect(bar.style.transform).toBe("translateX(114.00px)");

    // Animation is cancelled at commit: bar settles cleanly to 237px with no residual transform.
    shift = 0;
    content.style.transform = "none";
    collapseAnim.playState = "idle";
    await act(async () => {
      rejectCollapse(new Error("cancelled"));
      await Promise.resolve();
    });
    expect(bar.style.left).toBe("237px");
    expect(bar.style.transform).toBe("");

    // SidePanel opens (or reverses) mid-motion with an active negative shift, then cancels into narrowed layout.
    lineLeft = 285;
    layoutTableLeft = 317;
    shift = -45;
    content.style.transform = "translate(-45px, 0px)";
    let rejectOpen!: (err: unknown) => void;
    const openAnim = {
      playState: "running" as AnimationPlayState,
      finished: new Promise<Animation>((_resolve, reject) => {
        rejectOpen = reject;
      }),
    };
    content.getAnimations = () => [openAnim as unknown as Animation];
    size(table, 1200, 548);
    act(() => chatSize.report([], chatSize as unknown as ResizeObserver));
    expect(bar.style.left).toBe("33px");
    expect(bar.style.width).toBe("548px");
    expect(bar.style.transform).toBe("translateX(-45.00px)");

    shift = 0;
    content.style.transform = "none";
    openAnim.playState = "idle";
    await act(async () => {
      rejectOpen(new Error("cancelled"));
      await Promise.resolve();
    });
    expect(bar.style.left).toBe("33px");
    expect(bar.style.transform).toBe("");
  });

  it("does not capture a stale transform when show() triggers mid-animation after PIN_DELAY", async () => {
    const [table] = render(wideTable);
    const content = table.closest<HTMLElement>("[data-chat-content]")!;
    size(table, 1200, 974);
    Object.defineProperty(table, "clientLeft", { configurable: true, get: () => 1 });
    let shift = -42;
    table.getBoundingClientRect = () => new DOMRect(441 + shift, 0, 976, 400);

    laidOut(table);
    const line = [...chat.children].find((el) => el.querySelector("[data-table-scrollbar]")) as HTMLElement;
    line.getBoundingClientRect = () => new DOMRect(353, 800, 1152, 0);

    // Table starts crossing, and PIN_DELAY fires while [data-chat-content] is halfway through translateX(-42px).
    content.style.transform = "translateX(-42px)";
    let resolveFinished!: () => void;
    const anim = {
      playState: "running" as AnimationPlayState,
      finished: new Promise<Animation>((resolve) => {
        resolveFinished = () => resolve(anim as unknown as Animation);
      }),
    };
    content.getAnimations = () => [anim as unknown as Animation];

    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    const [bar] = bars();
    expect(bar.style.left).toBe("89px");
    expect(bar.style.transform).toBe("translateX(-42.00px)");

    shift = 0;
    content.style.transform = "none";
    anim.playState = "finished";
    await act(async () => {
      resolveFinished();
      await Promise.resolve();
    });
    expect(bar.style.left).toBe("89px");
    expect(bar.style.transform).toBe("");
  });

  it("re-places when [data-chat-content] resizes and clears transient transform on hide()", async () => {
    const [table] = render(wideTable);
    const content = table.closest<HTMLElement>("[data-chat-content]")!;
    size(table, 1200, 600);
    let tableLeft = 408;
    table.getBoundingClientRect = () => new DOMRect(tableLeft, 0, 600, 400);

    laidOut(table);
    crossing(table, true);
    act(() => vi.advanceTimersByTime(PIN_DELAY));
    const [bar] = bars();
    const line = bar.parentElement as HTMLElement;
    line.getBoundingClientRect = () => new DOMRect(285, 800, 1220, 0);

    const observer = FakeResize.all.find((o) => o.targets.includes(chat) && !o.targets.includes(table))!;
    expect(observer.targets).toContain(content);

    // Reading width switches to focus: [data-chat-content] narrows and centers further right without chat resizing.
    tableLeft = 548;
    act(() => observer.report([{ target: content } as unknown as ResizeObserverEntry], observer as unknown as ResizeObserver));
    expect(bar.style.left).toBe("263px");

    // Hiding mid-animation clears transform immediately and ignores late settlement.
    content.style.transform = "translateX(-30px)";
    let resolveFinished!: () => void;
    const anim = {
      playState: "running" as AnimationPlayState,
      finished: new Promise<Animation>((resolve) => {
        resolveFinished = () => resolve(anim as unknown as Animation);
      }),
    };
    content.getAnimations = () => [anim as unknown as Animation];
    act(() => observer.report([], observer as unknown as ResizeObserver));
    expect(bar.style.transform).toBe("translateX(-30.00px)");

    crossing(table, false);
    expect(bar.style.transform).toBe("");
    await act(async () => {
      resolveFinished();
      await Promise.resolve();
    });
    expect(bars()).toHaveLength(0);
    expect(bar.style.transform).toBe("");
  });
});
