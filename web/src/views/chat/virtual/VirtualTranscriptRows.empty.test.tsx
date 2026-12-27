// @vitest-environment jsdom
// A row that draws nothing takes no room and no gap, however it came to that; one that has no height only for a moment
// keeps its place. jsdom has no layout, so a row's size is what `size` says and the observer is driven by `resize`.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { rowLoading } from "../../../ui/row-loading";
import { forgetMeasuredHeights } from "./height-cache";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./types";
import { TRANSCRIPT_ROW_GAP, VirtualTranscriptRows, type VirtualRowSizeChange } from "./VirtualTranscriptRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const CARD = 58, TALL = 152, ESTIMATE = 64, WIDTH = 800;
let size: Record<string, number>; // a row's height by key; CARD for one not named
let width: number;
let bucket: number;
let finger: boolean; // scrolls the text
let observers: { callback: ResizeObserverCallback; rows: Set<Element> }[];
let changes: Pick<VirtualRowSizeChange, "was" | "now">[];
let scroller: HTMLDivElement, root: Root;
const controller = { current: null as VirtualTranscriptController | null };

const heightOf = (el: Element) => size[(el as HTMLElement).dataset.virtualKey ?? ""] ?? CARD;

beforeEach(() => {
  vi.useFakeTimers();
  forgetMeasuredHeights();
  size = {}, width = WIDTH, bucket = 12, finger = false, observers = [], changes = [];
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

function draw(middle: React.ReactNode = <p>card</p>, keys = ["a", "b", "c"], heights?: ReadonlyMap<string, number>, estimate = ESTIMATE) {
  const rows: VirtualTranscriptRow[] = keys.map((key) => ({ key, lineId: key, kind: "feed", estimate: key === "b" ? estimate : ESTIMATE, node: key === "b" ? middle : <p>{key}</p> }));
  act(() => root.render(<VirtualTranscriptRows rows={rows} scroller={scroller} measurements={{ sessionKey: "mac/s1", widthBucket: bucket, heights }} holdRows={() => finger} controllerRef={controller}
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

  it("has no place from the start when that is known, and is a row all the same", () => {
    size.b = 0;
    draw(null, ["a", "b", "c"], undefined, 0);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
    changes = [];
    wait(1_100);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
    expect(changes).toEqual([]);
    expect(controller.current?.indexOfLine("b")).toBe(1);
    size.b = TALL;
    draw(<p>card</p>, ["a", "b", "c"], undefined, 0); // it draws something after all
    resize(TALL);
    expect(between()).toBe(place(TALL));
    expect(changes).toEqual([{ was: -TRANSCRIPT_ROW_GAP, now: TALL }]);
    changes = [];
    bucket = 13; // nor is it taken for an empty one at another width
    draw(<p>card</p>, ["a", "b", "c"], undefined, 0);
    expect(between()).toBe(place(TALL));
    expect(changes).not.toContainEqual({ was: -TRANSCRIPT_ROW_GAP, now: TALL });
  });

  it("keeps the place it was given until somebody sees it, however often that changes", () => {
    // Row b is far from what is on screen: nothing measures it, and above it nothing would put the text back.
    const far = ["a", "c", ...Array.from({ length: 40 }, (_, i) => `r${i}`), "b"];
    const room = () => { const { start, end } = controller.current!.rangeOfKey("b")!; return end - start; };
    for (const [first, then, kept] of [[ESTIMATE, 0, ESTIMATE], [0, ESTIMATE, -TRANSCRIPT_ROW_GAP]] as const) {
      act(() => root.unmount());
      root = createRoot(scroller.firstElementChild!);
      draw(null, far, undefined, first);
      expect(scroller.querySelector('[data-virtual-key="b"]')).toBeNull();
      expect(room()).toBe(kept);
      draw(null, far, undefined, then);
      expect(room()).toBe(kept);
    }
  });

  it("forgets the height of another visit when it is known to draw nothing now", () => {
    size.b = TALL;
    draw();
    expect(between()).toBe(place(TALL));
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    size.b = 0;
    draw(null, ["a", "b", "c"], undefined, 0);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("gives up the height it had as every row does when it is known only then", () => {
    size.b = TALL;
    draw();
    changes = [];
    finger = true;
    size.b = 0;
    draw(null, ["a", "b", "c"], undefined, 0);
    resize(0);
    wait(2_000);
    expect(between()).toBe(place(TALL)); // nobody could put the text back
    finger = false;
    wait(400);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
    expect(changes).toEqual([{ was: TALL, now: -TRANSCRIPT_ROW_GAP }]);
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

  it("stays empty at another width, seen or not", () => {
    size.b = 0;
    draw(null);
    wait(1_100);
    bucket = 9;
    draw(null);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    bucket = 6;
    draw(null);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("stays empty at a width it had a card at before", () => {
    size.b = TALL;
    draw();
    bucket = 9;
    draw();
    draw(null);
    resize(0);
    wait(400);
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    bucket = 12;
    draw(null);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("has its place at once when it got its content while the chat was drawn whole", () => {
    size.b = 0;
    draw(null);
    wait(1_100);
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    size.b = TALL;
    width = 0; // not measured yet: only what the whole chat measured tells
    draw(<p>card</p>, ["a", "b", "c"], new Map([["b", TALL]]));
    expect(between()).toBe(place(TALL));
    width = WIDTH;
    draw(<p>card</p>);
    expect(between()).toBe(place(TALL));
  });

  it("is the row it was when rows came before it meanwhile", () => {
    size.b = 0;
    draw(null);
    wait(500);
    draw(null, ["y", "z", "a", "b", "c"]);
    wait(600);
    const top = (key: string) => parseFloat(scroller.querySelector<HTMLElement>(`[data-virtual-key="${key}"]`)!.style.top);
    expect(top("c") - top("a")).toBe(CARD + TRANSCRIPT_ROW_GAP);
    expect(top("a") - top("z")).toBe(CARD + TRANSCRIPT_ROW_GAP);
  });

  it("does not use up the rows kept ready beyond the view", () => {
    const keys = Array.from({ length: 40 }, (_, i) => `r${i}`);
    for (const key of ["r9", "r10", "r11"]) size[key] = 0;
    // an empty row is known once it was mounted, and the window is worked out anew with each change of the chat
    for (let i = 0; i < 4; i++) {
      draw(null, keys);
      wait(1_100);
    }
    // what the window mounts after the last row in view: two rows that draw something, past the three that do not
    const mounted = [...scroller.querySelectorAll<HTMLElement>("[data-virtual-key]")].map((el) => el.dataset.virtualKey!);
    const drawn = mounted.filter((key) => size[key] !== 0);
    size = {};
    const all = keys.filter((key) => !["r9", "r10", "r11"].includes(key));
    forgetMeasuredHeights();
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    draw(null, all);
    wait(1_100);
    expect(drawn).toEqual([...scroller.querySelectorAll<HTMLElement>("[data-virtual-key]")].map((el) => el.dataset.virtualKey!));
  });

  it("leaves nothing behind when the chat is closed", () => {
    size.b = 0;
    draw(null);
    const before = vi.getTimerCount();
    expect(before).toBeGreaterThan(0);
    act(() => root.unmount());
    expect(vi.getTimerCount()).toBeLessThan(before);
    root = createRoot(scroller.firstElementChild!);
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
    act(() => root.unmount());
    root = createRoot(scroller.firstElementChild!);
    width = 0; // what is remembered, before anything is measured
    draw();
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

  it("while its code loads", () => {
    size.b = 0;
    draw(rowLoading);
    wait(10_000);
    expect(between()).toBe(place(ESTIMATE));
    draw(null); // and it draws nothing after all
    wait(1_100);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
  });

  it("while a finger scrolls the text, which nothing puts back then", () => {
    size.b = TALL;
    draw();
    finger = true;
    draw(null);
    resize(0);
    wait(10_000);
    expect(between()).toBe(place(TALL));
    expect(changes).not.toContainEqual(expect.objectContaining({ now: -TRANSCRIPT_ROW_GAP }));
    finger = false;
    wait(400);
    expect(between()).toBe(TRANSCRIPT_ROW_GAP);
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
