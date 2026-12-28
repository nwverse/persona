// @vitest-environment jsdom
// A terminal living in the narrow side panel must still count as unobstructed by the panel's own modal dialog; a
// distinct dialog or menu above the panel still blocks its automatic refocus.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { focusFacts } from "./focus";

let shell: HTMLDivElement;
let panel: HTMLElement;
let terminal: HTMLElement;

beforeEach(() => {
  vi.spyOn(Element.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
  shell = document.createElement("div");
  panel = document.createElement("aside");
  panel.setAttribute("data-side-panel", "");
  panel.setAttribute("role", "dialog");
  panel.setAttribute("aria-modal", "true");
  panel.setAttribute("aria-label", "Terminal");
  terminal = document.createElement("div");
  terminal.className = "xterm";
  panel.append(terminal);
  shell.append(panel);
  document.body.append(shell);
});

afterEach(() => {
  shell.remove();
  vi.restoreAllMocks();
});

describe("terminal overlay facts", () => {
  it("ignores the hosting narrow side panel dialog", () => {
    expect(focusFacts(terminal, false, false).overlayOpen).toBe(false);
  });

  it("counts a dialog or menu above the panel and earlier overlays do not block", () => {
    const drawer = document.createElement("div");
    drawer.setAttribute("role", "dialog");
    drawer.setAttribute("aria-modal", "true");
    drawer.setAttribute("aria-label", "Sidebar");
    shell.before(drawer);
    try {
      expect(focusFacts(terminal, false, false).overlayOpen).toBe(false);
      for (const markup of ['<div role="dialog" aria-modal="true"></div>', '<div role="menu"></div>']) {
        document.body.insertAdjacentHTML("beforeend", markup);
        expect(focusFacts(terminal, false, false).overlayOpen, markup).toBe(true);
        document.body.lastElementChild!.remove();
      }
    } finally {
      drawer.remove();
    }
  });
});
