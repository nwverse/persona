// Shared scroll-element observers for the transcript and long-reply virtualizers. jsdom has no layout: a zero-sized
// viewport falls back to a desktop-sized window so unit tests can still exercise the visible range.
export interface ViewportRect { width: number; height: number }
export const DEFAULT_VIRTUAL_VIEW = { width: 800, height: 900 };

/** How long after the last coalesced scroll frame the offset is reported as settled (`isScrolling` false). */
export const SCROLL_SETTLE_MS = 120;

export const observeViewport = (instance: { scrollElement: Element | Window | null }, cb: (rect: ViewportRect) => void) => {
  const el = instance.scrollElement;
  if (!el || !("clientWidth" in el)) return;
  const target = el as HTMLElement;
  const read = () => {
    const width = target.clientWidth || DEFAULT_VIRTUAL_VIEW.width;
    const height = target.clientHeight || DEFAULT_VIRTUAL_VIEW.height;
    cb({ width: Math.round(width), height: Math.round(height) });
  };
  read();
  const win = target.ownerDocument?.defaultView;
  if (win && typeof win.ResizeObserver !== "undefined") {
    const ro = new win.ResizeObserver(read);
    ro.observe(target);
    return () => ro.disconnect();
  }
  return undefined;
};

/** Watches the scroller's offset. Native scroll events are coalesced to at most one read per animation frame and
 *  reported with `isScrolling: true` until a short settle timer fires; a synthetic scroll event and `register(read)`
 *  stay synchronous so a programmatic write (scroll compensation, reveal, a dispatched event) can push the new offset
 *  before paint with `isScrolling: false`. */
export const observeOffset = (instance: { scrollElement: Element | Window | null }, cb: (offset: number, isScrolling: boolean) => void, register?: (read?: () => void) => void) => {
  const el = instance.scrollElement;
  if (!el || !("scrollTop" in el)) return;
  const target = el as HTMLElement;
  const win = target.ownerDocument?.defaultView;
  const raf = win?.requestAnimationFrame?.bind(win) ?? (typeof requestAnimationFrame === "function" ? requestAnimationFrame : undefined);
  const caf = win?.cancelAnimationFrame?.bind(win) ?? (typeof cancelAnimationFrame === "function" ? cancelAnimationFrame : undefined);
  const scheduleFrame = raf ?? ((fn: FrameRequestCallback) => setTimeout(() => fn(0), 16) as unknown as number);
  const cancelFrame = caf ?? ((id: number) => clearTimeout(id));
  let last = Number.NaN;
  let scrolling = false;
  let frame = 0;
  let settleTimer: ReturnType<typeof setTimeout> | undefined;

  const report = (top: number, isScrolling: boolean) => {
    if (top === last && isScrolling === scrolling) return;
    last = top;
    scrolling = isScrolling;
    cb(top, isScrolling);
  };
  /** Synchronous read for programmatic writes and layout effects: never waits for a frame. */
  const read = () => {
    report(target.scrollTop, false);
  };
  const settle = () => {
    settleTimer = undefined;
    if (!scrolling) return;
    report(target.scrollTop, false);
  };
  const armSettle = () => {
    if (settleTimer !== undefined) clearTimeout(settleTimer);
    settleTimer = setTimeout(settle, SCROLL_SETTLE_MS);
  };
  const flush = () => {
    frame = 0;
    const top = target.scrollTop;
    if (top !== last) report(top, true);
    if (scrolling) armSettle();
  };
  const onScroll = (event: Event) => {
    // A synthetic scroll event (dispatchEvent) is not part of a native scroll burst: keep its read synchronous so
    // programmatic and test dispatches observe the new offset at once.
    if (!event.isTrusted) {
      read();
      return;
    }
    if (frame) return;
    frame = scheduleFrame(flush);
  };
  read();
  register?.(read);
  target.addEventListener("scroll", onScroll, { passive: true });
  return () => {
    register?.();
    target.removeEventListener("scroll", onScroll);
    if (frame) cancelFrame(frame);
    frame = 0;
    if (settleTimer !== undefined) clearTimeout(settleTimer);
    settleTimer = undefined;
  };
};

/** Offset-only view for the virtualizers: their notifier re-renders on an `isScrolling` flip even when the visible
 *  range is unchanged, so the settle transition (true to false at the same offset) is not forwarded. */
export const observeOffsetChanges = (instance: { scrollElement: Element | Window | null }, cb: (offset: number, isScrolling: boolean) => void, register?: (read?: () => void) => void) => {
  let last = Number.NaN;
  return observeOffset(instance, (offset) => {
    if (offset === last) return;
    last = offset;
    cb(offset, false);
  }, register);
};
