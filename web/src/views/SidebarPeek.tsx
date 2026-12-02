// The sidebar over the page while it is folded to the rail (the owner, 2026-12-02): resting a mouse or a pen on the rail
// opens the whole sidebar beside it as a floating panel, the page staying where it is; it closes once the pointer is on
// neither (not while a menu or dialog the panel opened is under it, nor while you type in one of its fields), on a
// press outside, and on Esc. Beside the rail, not over it: the rail's icons stay where the pointer found them, so a
// click meant for one never lands on a different row of the panel. The panel's expand button (⌘⌥B) unfolds the column
// for good. Loaded off the first screen (App.tsx), the rail asks for it (SidebarRail `onPeek`).
import { useEffect, useRef, useState, type ReactNode } from "react";
import { getSidebarWidth } from "../lib/layout";
import { EASE } from "../ui/atoms";
import { prefersReducedMotion } from "../ui/stream/motion";

/** How long the pointer rests on the rail before the panel opens (a pass on the way to an icon opens nothing). */
export const PEEK_OPEN_MS = 250;
/** How long the pointer may be off both before the panel closes (a slip past its edge keeps it). */
export const PEEK_CLOSE_MS = 200;
/** What the pointer may be over and keep the panel: the rail, and the menus and dialogs the panel opens (portals). */
const KEEPS = '[data-sidebar-rail], [data-sidebar-peek], [role="menu"], [role="dialog"], [role="listbox"]';
const typing = (el: Element | null) => Boolean(el && (el.matches("input, textarea, [contenteditable='true']")));

export default function SidebarPeek({ onClose, children }: { onClose: () => void; children: (shown: boolean) => ReactNode }) {
  const panel = useRef<HTMLDivElement>(null);
  const [shown, setShown] = useState(false);
  const close = useRef(onClose);
  close.current = onClose;
  useEffect(() => {
    let open = false,
      leaving = false,
      later = 0;
    const motion = !prefersReducedMotion();
    const opening = window.setTimeout(() => {
      open = true;
      setShown(true);
    }, PEEK_OPEN_MS);
    const end = () => {
      if (leaving) return;
      leaving = true;
      const el = panel.current;
      if (!open || !el?.animate || !motion) return close.current();
      el.style.pointerEvents = "none";
      el.animate([{ opacity: 1, transform: "none" }, { opacity: 0, transform: "translateX(-6px)" }], { duration: 140, easing: "ease-in", fill: "forwards" }).finished.then(() => close.current(), () => close.current());
    };
    const keeps = (t: EventTarget | null) => t instanceof Element && Boolean(t.closest(KEEPS));
    const move = (e: PointerEvent) => {
      if (e.pointerType === "touch") return;
      if (keeps(e.target)) {
        window.clearTimeout(later);
        later = 0;
      } else if (!open) end(); // left the rail before the panel opened: nothing opens
      else if (!later && !(panel.current?.contains(document.activeElement) && typing(document.activeElement))) later = window.setTimeout(end, PEEK_CLOSE_MS);
    };
    const press = (e: PointerEvent) => {
      if (!keeps(e.target)) end();
    };
    const key = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented || !open || document.querySelector('[role="menu"], [role="dialog"]')) return;
      // the chat's Esc (Interrupt) must not take this one too
      e.preventDefault();
      e.stopImmediatePropagation();
      if (panel.current?.contains(document.activeElement)) document.querySelector<HTMLElement>("[data-sidebar-rail] button")?.focus();
      end();
    };
    document.addEventListener("pointermove", move, { passive: true });
    document.addEventListener("pointerdown", press, true);
    window.addEventListener("keydown", key, true);
    return () => {
      window.clearTimeout(opening);
      window.clearTimeout(later);
      document.removeEventListener("pointermove", move);
      document.removeEventListener("pointerdown", press, true);
      window.removeEventListener("keydown", key, true);
    };
  }, []);
  useEffect(() => {
    if (shown && !prefersReducedMotion()) panel.current?.animate?.([{ opacity: 0, transform: "translateX(-6px)" }, { opacity: 1, transform: "none" }], { duration: 180, easing: EASE });
  }, [shown]);
  return (
    <div
      ref={panel}
      data-sidebar-peek
      className="overflow-hidden rounded-card bg-canvas shadow-overlay"
      // beside the rail (the column, 56 px), as tall as the window less a margin, as wide as the unfolded sidebar
      style={{ position: "absolute", top: 8, bottom: 8, left: "calc(100% + 6px)", zIndex: 30, width: `var(--sidebar-w, ${getSidebarWidth()}px)`, visibility: shown ? undefined : "hidden" }}
    >
      {children(shown)}
    </div>
  );
}
