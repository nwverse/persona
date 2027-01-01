// @vitest-environment jsdom
// Scroll offset observation: native scroll events coalesce to one read per animation frame with a real scrolling flag,
// the settle timer clears it, the registered synchronous read reports programmatic writes at once, and a synthetic
// scroll event stays synchronous.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { observeOffset, observeOffsetChanges, SCROLL_SETTLE_MS } from "./scroll-observer";

let el: HTMLDivElement;
let top: number;
let scrollListener: ((event: Event) => void) | undefined;

/** jsdom events are always untrusted; drive the captured native scroll listener with a trusted event instead. */
const nativeScroll = () => scrollListener?.({ isTrusted: true } as unknown as Event);

beforeEach(() => {
  vi.useFakeTimers();
  top = 0;
  scrollListener = undefined;
  el = document.createElement("div");
  Object.defineProperty(el, "scrollTop", { configurable: true, get: () => top, set: (value: number) => { top = value; } });
  vi.spyOn(el, "addEventListener").mockImplementation(function (this: HTMLDivElement, type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions) {
    if (type === "scroll" && typeof listener === "function") scrollListener = listener as (event: Event) => void;
    return EventTarget.prototype.addEventListener.call(this, type, listener, options);
  });
  document.body.append(el);
});

afterEach(() => {
  el.remove();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("observeOffset", () => {
  it("coalesces rapid native scroll events into one frame read and reports scrolling until it settles", () => {
    const calls: [number, boolean][] = [];
    let refresh: (() => void) | undefined;
    const stop = observeOffset({ scrollElement: el }, (offset, isScrolling) => calls.push([offset, isScrolling]), (read) => { refresh = read; });
    expect(calls).toEqual([[0, false]]);

    top = 10;
    nativeScroll();
    top = 20;
    nativeScroll();
    top = 30;
    nativeScroll();
    expect(calls).toEqual([[0, false]]); // nothing is read before the animation frame

    vi.advanceTimersByTime(17);
    expect(calls).toEqual([[0, false], [30, true]]);

    // A further frame inside the settle window reports the newer offset as still scrolling.
    top = 40;
    nativeScroll();
    vi.advanceTimersByTime(17);
    expect(calls.at(-1)).toEqual([40, true]);

    vi.advanceTimersByTime(SCROLL_SETTLE_MS + 17);
    expect(calls.at(-1)).toEqual([40, false]);

    // Programmatic writes still refresh synchronously before paint.
    top = 55;
    refresh?.();
    expect(calls.at(-1)).toEqual([55, false]);
    stop?.();
  });

  it("ignores native scroll events whose offset did not move and cancels pending work on cleanup", () => {
    const calls: [number, boolean][] = [];
    const stop = observeOffset({ scrollElement: el }, (offset, isScrolling) => calls.push([offset, isScrolling]));
    nativeScroll();
    vi.advanceTimersByTime(17);
    expect(calls).toEqual([[0, false]]);

    top = 80;
    nativeScroll();
    vi.advanceTimersByTime(17);
    expect(calls.at(-1)).toEqual([80, true]);
    stop?.();
    vi.advanceTimersByTime(SCROLL_SETTLE_MS * 3);
    expect(calls.at(-1)).toEqual([80, true]);
  });

  it("keeps a synthetic scroll event synchronous", () => {
    const calls: [number, boolean][] = [];
    const stop = observeOffset({ scrollElement: el }, (offset, isScrolling) => calls.push([offset, isScrolling]));
    top = 120;
    el.dispatchEvent(new Event("scroll"));
    expect(calls).toEqual([[0, false], [120, false]]);
    vi.advanceTimersByTime(SCROLL_SETTLE_MS * 2);
    expect(calls).toEqual([[0, false], [120, false]]);
    stop?.();
  });
});

describe("observeOffsetChanges", () => {
  it("forwards offset changes only and drops the settle transition at an unchanged offset", () => {
    const calls: [number, boolean][] = [];
    const stop = observeOffsetChanges({ scrollElement: el }, (offset, isScrolling) => calls.push([offset, isScrolling]));
    expect(calls).toEqual([[0, false]]);

    top = 10;
    nativeScroll();
    top = 20;
    nativeScroll();
    vi.advanceTimersByTime(17);
    expect(calls).toEqual([[0, false], [20, false]]);

    // The settle timer still runs inside observeOffset but must not reach the virtualizer.
    vi.advanceTimersByTime(SCROLL_SETTLE_MS * 2);
    expect(calls).toEqual([[0, false], [20, false]]);

    // A new gesture at the same offset and a later offset both behave as expected.
    nativeScroll();
    vi.advanceTimersByTime(17);
    vi.advanceTimersByTime(SCROLL_SETTLE_MS * 2);
    expect(calls).toEqual([[0, false], [20, false]]);

    top = 45;
    nativeScroll();
    vi.advanceTimersByTime(17);
    vi.advanceTimersByTime(SCROLL_SETTLE_MS * 2);
    expect(calls).toEqual([[0, false], [20, false], [45, false]]);
    stop?.();
  });
});
