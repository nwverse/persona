// Whether an overlay sits above a target such as an approval card, a decision row or a terminal. On a narrow screen
// the side panel is itself a modal dialog (#41388); what lives inside it must still answer its own keys, while a
// distinct dialog, menu or the palette above it (or a later portaled overlay) blocks them.
const OVERLAYS = '[role="dialog"], [role="alertdialog"], [role="menu"], [aria-modal="true"], dialog[open], [data-shortcut-layer]';
// Overlays that can host a target. The palette layer is always an overlay above, never a target's own container.
const HOSTING = '[role="dialog"], [role="alertdialog"], [role="menu"], [aria-modal="true"], dialog[open]';

function open(el: Element): boolean {
  return !el.closest("[data-closing], [inert], [hidden], .hidden");
}

/** Whether an open overlay sits above `subject`. With no `subject` any open overlay counts. With a `subject` inside
 *  a hosting dialog/menu, that container and overlays earlier in document order (the narrow sidebar drawer behind
 *  the panel) are ignored; only a distinct overlay inside it, or later in document order (a portaled menu, dialog or
 *  the palette), blocks the subject's own keys. */
export function overlayAbove(subject: Element | null | undefined, doc: Document = subject?.ownerDocument ?? document): boolean {
  const overlays = [...doc.querySelectorAll(OVERLAYS)].filter(open);
  if (!overlays.length) return false;
  const host = subject?.closest(HOSTING) ?? null;
  if (!host) return true;
  // A detached host cannot be ordered reliably against the live overlays: compareDocumentPosition for disconnected
  // nodes is implementation-specific in its direction (some engines return PRECEDING|DISCONNECTED, others
  // FOLLOWING|DISCONNECTED). Fail closed whenever any overlay is open rather than trusting that ordering.
  if (!host.isConnected) return true;
  return overlays.some((el) =>
    !el.contains(subject!) &&
    (host.contains(el) || Boolean(host.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING)));
}

/** Any open overlay on the page, used where the subject is the whole page (the Inbox's single keys). */
export function overlayOpen(doc: Document = document): boolean {
  return overlayAbove(null, doc);
}
