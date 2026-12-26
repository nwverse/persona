// @vitest-environment jsdom
// A row that draws nothing takes no room and no gap, however it came to that; one that has no height only for a moment
// keeps its place. jsdom has no layout, so a row's size is what `size` says and the observer is driven by `resize`.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { forgetMeasuredHeights } from "./height-cache";
import type { VirtualTranscriptRow } from "./types";
import { TRANSCRIPT_ROW_GAP, VirtualTranscriptRows, type VirtualRowSizeChange } from "./VirtualTranscriptRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const CARD = 58, TALL = 152, ESTIMATE = 64, WIDTH = 800;
let size: Record<string, number>; // a row's height by key; CARD for one not named
let width: number;
let observers: { callback: ResizeObserverCallback; rows: Set<Element> }[];
let changes: Pick<VirtualRowSizeChange, "was" | "now">[];
let scroller: HTMLDivElement, root: Root;

const heightOf = (el: Element) => size[(el as HTMLElement).dataset.virtualKey ?? ""] ?? CARD;

beforeEach(() => {
  vi.useFakeTimers();
  forgetMeasuredHeights();
  size = {}, width = WIDTH, observers = [], changes = [];
  vi.stubGlobal("ResizeObserver", class {
    rows = new Set<Element>();
    constructor(callback: ResizeObserverCallback) { observers.push({ callback, rows: this.rows }); }
    observe(el: Element) { this.rows.add(el); }
    unobserve(el: Element) { this.rows.delete(el); }
    disconnect() { this.rows.clear(); }
  });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    return DOMRect.fromRect({ width, height: width && this.dataset.virtualKey ? heightOf(this) : 0 });
  });
  scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, value: WIDTH });
  document.body.append(scroller);
  root = createRoot(scroller.appendChild(document.createElement("div")));
});

afterEach(() => {
  act(() => root.unmount());
  scroller.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

function draw(middle: React.ReactNode = <p>card</p>) {
  const rows: VirtualTranscriptRow[] = ["a", "b", "c"].map((key) => ({ key, kind: "feed", estimate: ESTIMATE, node: key === "b" ? middle : <p>{key}</p> }));
  act(() => root.render(<VirtualTranscriptRows rows={rows} scroller={scroller} measurements={{ sessionKey: "mac/s1", widthBucket: 12 }}
    onRowSizeChange={({ was, now }) => changes.push({ was, now })} />));
}

/** Row b has this height now, as the browser reports it. */
function resize(height: number) {
  size.b = height;
  act(() => {
    for (const { callback, rows } of observers) {
      for (const target of rows) {
        if ((target as HTMLElement).dataset.virtualKey !== "b") continue;
        const box = [{ inlineSize: width, blockSize: width ? height : 0 }];
        callback([{ target, borderBoxSize: box, contentRect: DOMRect.fromRect({ width, height }) } as unknown as ResizeObserverEntry], {} as ResizeObserver);
      }
    }
  });
}
const wait = (ms: number) => act(() => { vi.advanceTimersByTime(ms); });
/** What is between the first card and the last: a gap when nothing is there, else two gaps and the row's place. */
const between = () => parseFloat(scroller.querySelector<HTMLElement>('[data-virtual-key="c"]')!.style.top) - CARD;
const place = (height: number) => TRANSCRIPT_ROW_GAP + height + TRANSCRIPT_ROW_GAP;

describe("a row that draws nothing", () => {
  it("gives up its place and its gap when its card goes away", () => {
    size.b = TALL;
    draw();
    expect(between()).toBe(place(TALL));
    draw(null);
    resize(0);
    wait(400);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
    const list = scroller.querySelector<HTMLElement>("[data-virtual-transcript]")!;
    expect(parseFloat(list.style.height)).toBe(CARD + TRANSCRIPT_ROW_GAP + CARD);
    // the reader's place is corrected by all of what went
    expect(changes.at(-1)).toEqual({ was: TALL, now: -TRANSCRIPT_ROW_GAP });
  });

  it("gives up its estimate when it never drew anything", () => {
    size.b = 0;
    draw(null);
    expect(between()).toBe(place(ESTIMATE));
    wait(1_100);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("is still known to be empty when the chat is opened again", () => {
    size.b = 0;
    draw(null);
    wait(1_100);
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    draw(null);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("gets a place again with its content", () => {
    size.b = TALL;
    draw();
    draw(null);
    resize(0);
    wait(400);
    draw();
    resize(CARD);
    expect(between()).toBe(place(CARD));
    wait(5_000);
    expect(between()).toBe(place(CARD));
  });
});

describe("a row without a height yet keeps its place", () => {
  it("while the card that replaces another one loads", () => {
    size.b = TALL;
    draw();
    draw(null);
    resize(0);
    wait(200);
    expect(between()).toBe(place(TALL));
    draw(<p>its successor</p>);
    resize(CARD);
    wait(5_000);
    expect(between()).toBe(place(CARD));
    expect(changes).not.toContainEqual(expect.objectContaining({ now: -TRANSCRIPT_ROW_GAP }));
  });

  it("while it is drawn for the first time", () => {
    size.b = 0;
    draw(null);
    wait(800);
    expect(between()).toBe(place(ESTIMATE));
    draw(<p>card</p>);
    resize(TALL);
    wait(5_000);
    expect(between()).toBe(place(TALL));
  });

  it("while a picture is on its way", () => {
    size.b = 0;
    let complete = false;
    vi.spyOn(HTMLImageElement.prototype, "complete", "get").mockImplementation(() => complete);
    draw(<img alt="" src="/picture.png" />);
    wait(10_000);
    expect(between()).toBe(place(ESTIMATE));
    complete = true; // and it has no height after all
    wait(1_100);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("while a fold in it opens", () => {
    size.b = CARD;
    draw();
    const row = scroller.querySelector<HTMLElement>('[data-virtual-key="b"]')!;
    let playState: AnimationPlayState = "running";
    row.getAnimations = () => [{ get playState() { return playState; } } as Animation];
    resize(0);
    wait(2_000);
    expect(between()).toBe(place(CARD));
    playState = "finished";
    wait(400);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("while a part of it says it is busy", () => {
    size.b = 0;
    draw(<div aria-busy="true" />);
    wait(10_000);
    expect(between()).toBe(place(ESTIMATE));
  });

  it("while the whole chat is hidden", () => {
    size.b = TALL;
    draw();
    width = 0;
    resize(0);
    wait(10_000);
    width = WIDTH;
    draw();
    expect(between()).toBe(place(TALL));
  });
});
