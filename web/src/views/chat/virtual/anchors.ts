// Semantic reading anchors for virtualized history: the row (segment identity) and transcript item under the view's
// top, plus the offset into that item. Unlike a raw scrollTop (which changes when older pages are prepended or rows
// above are measured/unmounted), the pair stays meaningful across virtual row recycling, search reveals, glide jumps
// and fold toggles.

export interface SemanticAnchor {
  sessionKey: string;
  /** Line/segment id (`[data-line]`, `data-segment-identity`); undefined only when no row is in view. */
  segmentId?: string;
  /** Transcript item id (`[data-items]`) under the view's top when one is there. */
  itemId?: string;
  /** Offset from the anchor element's top to the viewport top, in px (negative when the top is scrolled past). */
  offset: number;
  /** Offset from the segment's top to the anchor element's top, in px (what is kept when the row remounts). */
  intraOffset: number;
  /** The scroller's scrollTop when captured (fallback for an empty viewport). */
  scrollTop: number;
}

export interface AnchorLocator {
  /** Content-coordinate top (px from the scroller's content start) of a row (mounted or not): the virtualizer's
   *  slot cache, which stays accurate while DOM transforms lag a measurement commit. */
  offsetOfLine?: (lineId: string) => number | undefined;
  /** Estimated intra-row offset for an item inside that row (defaults to the saved intraOffset). */
  intraOffsetOfItem?: (lineId: string, itemId: string) => number | undefined;
}

function escapeSelector(value: string): string {
  return typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(value) : value.replace(/["\\]/g, "\\$&");
}

/** The first element in the scroller whose bottom is below `top`. */
function firstVisibleIntersection(scroller: HTMLElement, selector: string, top: number): HTMLElement | undefined {
  for (const el of scroller.querySelectorAll<HTMLElement>(selector)) {
    const rect = el.getBoundingClientRect();
    if (rect.height > 0 && rect.bottom > top) return el;
  }
  return undefined;
}

export function captureSemanticAnchor(scroller: HTMLElement, sessionKey: string, viewTop = scroller.getBoundingClientRect().top, locator?: AnchorLocator): SemanticAnchor {
  const scrollTop = scroller.scrollTop;
  // A row's content top: the virtualizer's slot cache when it knows the row (current even while the row's DOM
  // transform lags a measurement commit), otherwise the DOM rect. All other values below are derived in the same
  // content coordinates so cache and DOM never disagree.
  const rowTop = (el: HTMLElement): number => {
    const line = el.dataset.line;
    const slot = line !== undefined ? locator?.offsetOfLine?.(line) : undefined;
    return slot ?? el.getBoundingClientRect().top - viewTop + scrollTop;
  };
  let row: HTMLElement | undefined;
  let contentTop: number | undefined;
  for (const el of scroller.querySelectorAll<HTMLElement>("[data-line]")) {
    const rect = el.getBoundingClientRect();
    if (!(rect.height > 0)) continue;
    const slot = locator && el.dataset.line !== undefined ? locator.offsetOfLine?.(el.dataset.line) : undefined;
    // With a locator (windowed rows) a row whose slot is not yet known is skipped: its DOM transform can lag.
    if (locator && slot === undefined) continue;
    const top = slot ?? el.getBoundingClientRect().top - viewTop + scrollTop;
    if (top + rect.height > scrollTop + 0.5) {
      row = el;
      contentTop = top;
      break;
    }
  }
  if (!row && !locator) {
    row = firstVisibleIntersection(scroller, "section[data-segment]", viewTop);
    contentTop = row ? rowTop(row) : undefined;
  }
  const segmentId = row?.dataset.line ?? row?.dataset.segmentIdentity;
  if (!row || contentTop === undefined) return { sessionKey, offset: 0, intraOffset: 0, scrollTop };
  const domTop = row.getBoundingClientRect().top - viewTop + scrollTop;
  const shift = contentTop - domTop;
  let item: { el: HTMLElement; top: number } | undefined;
  for (const el of row.querySelectorAll<HTMLElement>("[data-items]")) {
    const r = el.getBoundingClientRect();
    if (r.bottom - viewTop + shift <= 0) continue;
    const top = r.top - viewTop + scrollTop + shift;
    item ??= { el, top };
    if (top <= scrollTop) {
      item = { el, top };
      break;
    }
  }
  const anchorTop = item ? item.top : contentTop;
  return {
    sessionKey,
    segmentId,
    itemId: item?.el.dataset.items?.split(/\s+/)[0],
    offset: anchorTop - scrollTop,
    intraOffset: item ? item.top - contentTop : 0,
    scrollTop,
  };
}

/** Where the content top of the anchor is now. Looks in the live DOM first, then asks the virtualizer for the
 *  unmounted row's slot; undefined when neither can place it. */
export function anchorContentTop(scroller: HTMLElement, anchor: SemanticAnchor, locator?: AnchorLocator): number | undefined {
  const viewTop = scroller.getBoundingClientRect().top;
  if (anchor.segmentId) {
    const row = scroller.querySelector<HTMLElement>(`[data-line="${escapeSelector(anchor.segmentId)}"]`)
      ?? scroller.querySelector<HTMLElement>(`[data-segment-identity="${escapeSelector(anchor.segmentId)}"]`);
    // The virtualizer's slot cache is the source of truth for where a row sits in the content: the DOM transforms
    // lag one commit behind when rows are being measured, so a mounted row's rect can still show its old slot.
    const slot = locator?.offsetOfLine?.(anchor.segmentId);
    if (slot !== undefined) {
      let intra = anchor.itemId !== undefined
        ? (locator?.intraOffsetOfItem?.(anchor.segmentId, anchor.itemId) ?? anchor.intraOffset)
        : anchor.intraOffset;
      if (row && anchor.itemId) {
        const item = [...row.querySelectorAll<HTMLElement>("[data-items]")].find((el) => el.dataset.items?.split(/\s+/).includes(anchor.itemId!));
        // The offset inside the row is layout-local and stays accurate even when the row's transform is stale.
        if (item) intra = item.getBoundingClientRect().top - row.getBoundingClientRect().top;
      }
      return slot + intra;
    }
    if (row) {
      if (anchor.itemId) {
        const item = [...row.querySelectorAll<HTMLElement>("[data-items]")].find((el) => el.dataset.items?.split(/\s+/).includes(anchor.itemId!));
        if (item) return item.getBoundingClientRect().top - viewTop + scroller.scrollTop;
      }
      return row.getBoundingClientRect().top - viewTop + scroller.scrollTop + anchor.intraOffset;
    }
  }
  return undefined;
}

/** Restores the anchor to its captured viewport offset after layout moved its content, while keeping any scroll the
 *  reader made since capture (compensation only absorbs the layout delta, never undoes the reader's scroll). Returns
 *  whether a scrollTop write happened. */
export function restoreSemanticAnchor(scroller: HTMLElement, anchor: SemanticAnchor, locator?: AnchorLocator, write?: (top: number) => void): boolean {
  const contentTop = anchorContentTop(scroller, anchor, locator);
  if (contentTop === undefined) return false;
  // anchorContentTop is a content coordinate (px from the scroller's content start); the item's offset under the
  // view's top is that minus scrollTop.
  const currentViewportOffset = contentTop - scroller.scrollTop;
  // Where the anchor should sit now: its captured offset, moved only by whatever the reader scrolled since capture.
  const expected = anchor.offset - (scroller.scrollTop - anchor.scrollTop);
  const delta = currentViewportOffset - expected;
  const next = Math.max(0, scroller.scrollTop + delta);
  if (Math.abs(delta) >= 0.5) {
    if (write) write(next);
    else scroller.scrollTop = next;
  }
  // A following compensation counts from here: the layout is absorbed and the reader's movement is the new baseline.
  anchor.scrollTop = scroller.scrollTop;
  anchor.offset = expected;
  return Math.abs(delta) >= 0.5;
}
