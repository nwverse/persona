// Shared keyboard focus helpers for the narrow-screen overlays that cover the page (the sidebar drawer and the side
// panel): the controls Tab can reach, text-field detection, the connected page control that opened an overlay, and a
// visible non-text page fallback so closing an overlay never strands focus on <body>.
import { focusables } from "../ui/overlay";

const NON_TEXT_INPUT = new Set(["checkbox", "radio", "button", "submit", "reset", "range", "file", "image", "color"]);

export function isTextField(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  if (target instanceof HTMLInputElement) return !NON_TEXT_INPUT.has(target.type);
  if (target.closest("textarea, select")) return true;
  const ce = target.closest("[contenteditable]");
  return ce ? ce.getAttribute("contenteditable") !== "false" : Boolean((target as HTMLElement).isContentEditable);
}

/** The controls Tab can reach in `root`, in document order: shown (not display:none or visibility:hidden), not inert and
 *  not taken out of the tab order. Used by the narrow overlay's modal focus trap and the close fallback. */
export function visibleFocusables(root: HTMLElement): HTMLElement[] {
  return focusables(root).filter((el) => {
    if (el.tabIndex < 0) return false;
    for (let node: HTMLElement | null = el; node && node !== root.parentElement; node = node.parentElement) {
      const cs = getComputedStyle(node);
      if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse") return false;
    }
    return true;
  });
}

export interface PageOpenerOptions {
  /** The app shell's `<main>`, temporarily inert while one of its own overlays is open or handing off. An opener
   *  inside it stays valid unless it is itself inert or inside another inert/hidden subtree. */
  ignoreInertRoot?: Element | null;
}

/** The connected page control to return focus to after an overlay closes: never body/document, and never inside
 *  either narrow overlay (the side panel or the sidebar drawer) or another dialog or menu. Disabled, hidden and
 *  inert controls are rejected; only `ignoreInertRoot` (the shell main during a handoff) is exempt from the inert
 *  ancestor check. */
export function pageOpener(el: Element | null | undefined, options: PageOpenerOptions = {}): HTMLElement | null {
  if (!(el instanceof HTMLElement) || !el.isConnected) return null;
  const doc = el.ownerDocument;
  if (el === doc.body || el === doc.documentElement) return null;
  if (el.matches(":disabled, [hidden], [inert]") || el.closest("[hidden]")) return null;
  const inert = el.closest("[inert]");
  if (inert && inert !== options.ignoreInertRoot) return null;
  if (inert && inert === options.ignoreInertRoot && inert.parentElement?.closest("[inert]")) return null;
  if (el.closest("[data-side-panel], [data-sidebar-column], [role=dialog], [role=alertdialog], [role=menu]")) return null;
  return el;
}

/** A phone-safe focus target when the overlay's opener is gone: the first visible page control that does not bring up
 *  the keyboard and actually takes focus, else the page itself with a temporary tabindex removed on blur, so closing
 *  the modal never leaves focus lost on the body. */
export function focusPageFallback(doc: Document = document): void {
  const main = doc.querySelector<HTMLElement>("[data-app-shell] > main");
  if (!main) return;
  for (const candidate of visibleFocusables(main)) {
    if (isTextField(candidate)) continue;
    candidate.focus({ preventScroll: true });
    if (doc.activeElement === candidate) return;
  }
  const hadTabIndex = main.hasAttribute("tabindex");
  if (!hadTabIndex) main.setAttribute("tabindex", "-1");
  main.focus({ preventScroll: true });
  if (doc.activeElement !== main) {
    if (!hadTabIndex) main.removeAttribute("tabindex");
  } else if (!hadTabIndex) {
    main.addEventListener("blur", () => main.removeAttribute("tabindex"), { once: true });
  }
}
