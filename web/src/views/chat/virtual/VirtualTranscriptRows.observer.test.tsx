// @vitest-environment jsdom
// The transcript window's ResizeObserver subscriptions must stay bound to rows that remain mounted: a scroll render or
// a parent re-render with the same measurement identity must not unobserve and re-observe every visible row.
import { act, createRef, Profiler } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { forgetMeasuredHeights } from "./height-cache";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./types";
import { VirtualTranscriptRows } from "./VirtualTranscriptRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const measurements = { sessionKey: "mac/s1", widthBucket: 20 };

function rows(count = 60): VirtualTranscriptRow[] {
  return Array.from({ length: count }, (_, index) => {
    const identity = `seg${index}#0`;
    return {
      key: identity,
      lineId: identity,
      kind: "segment",
      estimate: 120,
      segment: {
        identity,
        seg: { id: identity, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] },
        live: false,
      },
      node: <div data-test-row={identity}>row {index}</div>,
    };
  });
}

let scroller: HTMLDivElement;
let host: HTMLDivElement;
let root: Root;
let observers: { callback: ResizeObserverCallback; rows: Set<Element> }[];
let observed: Map<Element, number>;
let unobserved: Map<Element, number>;

const isRow = (el: Element) => el.hasAttribute("data-virtual-row");
const rowCount = (map: Map<Element, number>, el: Element) => map.get(el) ?? 0;
const mounted = () => [...host.querySelectorAll<HTMLElement>("[data-virtual-row]")];
const bump = (map: Map<Element, number>, el: Element) => map.set(el, (map.get(el) ?? 0) + 1);

beforeEach(() => {
  forgetMeasuredHeights();
  observers = [];
  observed = new Map();
  unobserved = new Map();
  vi.stubGlobal("ResizeObserver", class {
    rows = new Set<Element>();
    constructor(callback: ResizeObserverCallback) { observers.push({ callback, rows: this.rows }); }
    observe(el: Element) { if (isRow(el)) bump(observed, el); this.rows.add(el); }
    unobserve(el: Element) { if (isRow(el)) bump(unobserved, el); this.rows.delete(el); }
    disconnect() { this.rows.clear(); }
  });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    return DOMRect.fromRect({ width: 800, height: this.dataset.virtualKey ? 120 : 0 });
  });
  scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 800 });
  scroller.scrollTop = 0;
  host = document.createElement("div");
  scroller.append(host);
  document.body.append(scroller);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  scroller.remove();
  document.body.innerHTML = "";
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const settle = () => act(async () => {
  await new Promise((resolve) => requestAnimationFrame(() => resolve(undefined)));
  await new Promise((resolve) => setTimeout(resolve, 0));
});

async function draw(list = rows(), options: typeof measurements = measurements) {
  const controller = createRef<VirtualTranscriptController>();
  await act(async () => root.render(<VirtualTranscriptRows measurements={options} rows={list} scroller={scroller} controllerRef={controller} />));
  await settle();
  return controller;
}

const scrollTo = async (top: number) => {
  scroller.scrollTop = top;
  await act(async () => scroller.dispatchEvent(new Event("scroll")));
  await settle();
};

describe("transcript row ResizeObserver subscriptions", () => {
  it("observes each mounted row once and leaves already-mounted rows alone across scrolls", async () => {
    await draw();
    const initial = mounted();
    expect(initial.length).toBeGreaterThan(0);
    // The first paint settles the viewport height, so baseline what the settled window holds.
    observed.clear();
    unobserved.clear();
    for (const el of initial) expect(rowCount(observed, el)).toBe(0);

    // Scroll enough that rows enter and leave the window, keeping the middle rows mounted.
    await scrollTo(700);
    const after = mounted();
    const stayed = initial.filter((el) => after.includes(el));
    expect(stayed.length).toBeGreaterThan(0);
    for (const el of stayed) {
      expect(rowCount(observed, el)).toBe(0);
      expect(rowCount(unobserved, el)).toBe(0);
    }
    const left = initial.filter((el) => !after.includes(el));
    expect(left.length).toBeGreaterThan(0);
    for (const el of left) expect(rowCount(unobserved, el)).toBe(1);
    const entered = after.filter((el) => !initial.includes(el));
    expect(entered.length).toBeGreaterThan(0);
    for (const el of entered) expect(rowCount(observed, el)).toBe(1);

    // Back up: rows that stayed mounted in the second window keep their single subscription too.
    const beforeBackObserved = new Map(observed);
    const beforeBackUnobserved = new Map(unobserved);
    await scrollTo(620);
    const back = mounted();
    const stayedAgain = after.filter((node) => back.includes(node));
    expect(stayedAgain.length).toBeGreaterThan(0);
    for (const el of stayedAgain) {
      expect(rowCount(observed, el)).toBe(rowCount(beforeBackObserved, el));
      expect(rowCount(unobserved, el)).toBe(rowCount(beforeBackUnobserved, el));
    }
  });

  it("does not re-subscribe mounted rows when the parent re-renders with an equal measurements object", async () => {
    const list = rows();
    await draw(list);
    const before = mounted();
    const totalObserved = [...observed.values()].reduce((sum, count) => sum + count, 0);
    const totalUnobserved = [...unobserved.values()].reduce((sum, count) => sum + count, 0);

    // A fresh wrapper object with the same session, width bucket and scope is what a parent re-render hands over.
    await act(async () => root.render(
      <VirtualTranscriptRows measurements={{ ...measurements }} rows={list} scroller={scroller} />,
    ));
    await settle();
    await act(async () => root.render(
      <VirtualTranscriptRows measurements={{ sessionKey: "mac/s1", widthBucket: 20 }} rows={list} scroller={scroller} />,
    ));
    await settle();

    expect(mounted()).toEqual(before);
    expect([...observed.values()].reduce((sum, count) => sum + count, 0)).toBe(totalObserved);
    expect([...unobserved.values()].reduce((sum, count) => sum + count, 0)).toBe(totalUnobserved);
  });

  it("applies a ResizeObserver height report to the row that moved to another index", async () => {
    await draw();
    await scrollTo(2_000);
    const target = mounted().find((el) => el.dataset.virtualKey === "seg15#0");
    expect(target).toBeTruthy();
    const rowObserver = observers.find((entry) => entry.rows.has(target!));
    expect(rowObserver).toBeTruthy();
    const before = parseFloat(host.querySelector<HTMLElement>("[data-virtual-transcript]")!.style.height);

    await act(async () => {
      rowObserver!.callback([{
        target,
        borderBoxSize: [{ inlineSize: 800, blockSize: 400 }],
        contentRect: DOMRect.fromRect({ width: 800, height: 400 }),
      } as unknown as ResizeObserverEntry], {} as ResizeObserver);
    });
    await settle();

    const after = parseFloat(host.querySelector<HTMLElement>("[data-virtual-transcript]")!.style.height);
    expect(after).toBeGreaterThan(before + 200);
    expect(rowCount(observed, target!)).toBe(1);
  });

  it("does not re-render when a native scroll gesture settles at an unchanged offset", async () => {
    let scrollListener: ((event: Event) => void) | undefined;
    const add = scroller.addEventListener.bind(scroller);
    vi.spyOn(scroller, "addEventListener").mockImplementation((type, listener, options) => {
      if (type === "scroll" && typeof listener === "function") scrollListener = listener as (event: Event) => void;
      return add(type, listener as EventListenerOrEventListenerObject, options);
    });
    let commits = 0;
    const list = rows();
    await act(async () => root.render(
      <Profiler id="rows" onRender={() => { commits += 1; }}>
        <VirtualTranscriptRows measurements={measurements} rows={list} scroller={scroller} />
      </Profiler>,
    ));
    await settle();
    expect(scrollListener).toBeTruthy();
    const before = commits;

    scroller.scrollTop = 2_000;
    await act(async () => { scrollListener!({ isTrusted: true } as unknown as Event); });
    await settle();
    expect(commits).toBeGreaterThan(before);
    const afterScroll = commits;

    // Past SCROLL_SETTLE_MS: the settle report carries the same offset and must not commit again.
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 400)); });
    expect(commits).toBe(afterScroll);
  });

  it("takes the first-measurement path when a row's measurement key changes", async () => {
    let rowHeight = 150;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      return DOMRect.fromRect({ width: 800, height: this.dataset.virtualKey ? rowHeight : 0 });
    });
    const changes: { index: number; was: number; now: number }[] = [];
    const list = rows();
    const render = async (widthBucket: number) => {
      await act(async () => root.render(
        <VirtualTranscriptRows
          measurements={{ sessionKey: "mac/s1", widthBucket }}
          rows={list}
          scroller={scroller}
          onRowSizeChange={(change) => changes.push(change)}
        />,
      ));
      await settle();
    };

    // The first measurement caches the row height under the first key (estimate 120, measured 150).
    await render(20);
    expect(changes.some((change) => change.was === 120 && change.now === 150)).toBe(true);

    // A width bucket change gives the row a new measurement key and a new estimate slot. Its first measurement
    // under the new key must report the slot-to-actual delta (120 -> 200), not the old key's height (150 -> 200).
    changes.length = 0;
    rowHeight = 200;
    await render(21);
    const reported = changes.find((change) => change.now === 200);
    expect(reported).toBeTruthy();
    expect(reported!.was).toBe(120);
    expect(changes.some((change) => change.was === 150)).toBe(false);
  });
});
