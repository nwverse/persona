import { getShortcutPrefs } from "../../lib/shortcuts";

/** Cmd+F (Mac) / Ctrl+F opens Search in chat while the chat is on screen: not behind the terminal view or another dialog.
 *  ChatView listens only while the panel is closed, so a second press reaches the browser's own find; so does every press
 *  with Settings › Shortcuts › Enable shortcuts off, and one in a panel beside the chat, which may have a find of its own. */
export function listenForSearch(scroller: () => HTMLElement | null, open: () => void, signal: AbortSignal) {
  if (signal.aborted) return;
  window.addEventListener("keydown", (e) => {
    if (e.defaultPrevented || e.key.toLowerCase() !== "f" || e.shiftKey || e.altKey || e.metaKey === e.ctrlKey) return;
    if (e.metaKey !== /Mac|iPhone|iPad/.test(navigator.platform)) return;
    const chat = scroller();
    // the terminal view keeps the chat laid out under it, hidden (session/ViewLayer.tsx)
    if (!chat?.offsetParent || getComputedStyle(chat).visibility === "hidden" || getShortcutPrefs().off) return;
    const beside = document.activeElement?.closest("aside");
    if (beside && !beside.contains(chat)) return;
    if (document.querySelector('[role="dialog"][aria-modal="true"]') || (e.target instanceof Element && e.target.closest(".xterm"))) return;
    e.preventDefault();
    open();
  }, { signal });
}
