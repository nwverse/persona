// Parts drawn only in rare states, off the first screen in one chunk that app-after-render.ts asks for right after
// the first render (preloadAfterPaint), so they draw at once when their moment comes. Not loaded at idle
// (lib/lazy-page.ts `idle`): the chunk counts in neither FIRST_SCREEN_BUDGET nor IDLE_TIER_BUDGET. Each part is a
// lazyOverlay: a chunk that cannot be had leaves the page as it was (OverlayBoundary) and is asked for again the
// next time the part is drawn.
import { lazyOverlay } from "./LazyOverlay";

/** Where a session dragged over a single chat can be dropped to split the view (App.tsx SingleChatSplitDropDock). */
export const SplitDropZones = lazyOverlay(() => import("./SplitDropZones").then((m) => m.SplitDropZones));

/** Loads every part above now, once; a failed load is asked again when a part is drawn. */
export function preloadAfterPaint(): Promise<unknown> {
  return Promise.all([SplitDropZones.preload()]);
}
