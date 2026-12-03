// The page taking its new layout once a panel has moved (ui/panel-motion.ts, lib/sidebar-motion.ts): where the browser
// has View Transitions, the change is cross-faded over RELAYOUT_MS instead of drawn at once, so a chat column the panel
// narrows (or widens) does not jump to its new line wrap: the page's old picture fades into its new one, and what lies
// over the page (the panel, the sidebar) is drawn above both. Loaded with those motions, never on the first screen.
import { prefersReducedMotion } from "./stream/motion";

/** How long the page's old picture takes to fade into its new layout. */
export const RELAYOUT_MS = 180;

const PAGE = "persona-relayout-page";
let styled = false;

function style() {
  if (styled) return;
  styled = true;
  const el = document.createElement("style");
  el.dataset.relayout = "";
  // the rest of the window does not change: no fade of it; the page's pictures keep their own size and corner (its
  // lines are not stretched while its box changes width)
  el.textContent = `::view-transition-old(root),::view-transition-new(root){animation:none}
::view-transition-group(*){animation-duration:${RELAYOUT_MS}ms;animation-timing-function:ease-out}
::view-transition-old(${PAGE}),::view-transition-new(${PAGE}){height:100%;width:auto;object-fit:none;object-position:left top;animation-duration:${RELAYOUT_MS}ms}`;
  document.head.append(el);
}

/**
 * Runs `change` (which lays `page` out anew) as a cross-fade of the page's pictures, `over` drawn above it; at once where
 * there are no View Transitions or the reader asked for less motion.
 */
export function relayout(page: HTMLElement | null, over: (HTMLElement | null)[], change: () => void) {
  const start = (document as Document & { startViewTransition?: (update: () => void) => { finished: Promise<void> } }).startViewTransition;
  if (!page || typeof start !== "function" || prefersReducedMotion()) {
    change();
    return;
  }
  style();
  const named = [page, ...over.filter((el): el is HTMLElement => Boolean(el))];
  named.forEach((el, i) => { el.style.setProperty("view-transition-name", i ? `${PAGE}-over-${i}` : PAGE); });
  const done = () => named.forEach((el) => el.style.removeProperty("view-transition-name"));
  try {
    start.call(document, change).finished.then(done, done);
  } catch {
    done();
    change();
  }
}
