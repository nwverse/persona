// @vitest-environment jsdom
// Overlay gating for the shell's shortcuts: while the narrow side panel is the active modal overlay, Mod+B closes it
// and Mod+Alt+B hands off to the drawer; every other command waits, and a palette, dialog or menu above the panel
// blocks even those two toggles.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { closePanel, getPanel, openPanel } from "./panel";
import { currentPlatform } from "./shortcuts";
import { overlayState, SIDEBAR_LABEL, useShortcuts } from "./use-shortcuts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function Shell({ narrow = true, toggleDrawer }: { narrow?: boolean; toggleDrawer: () => void }) {
  useShortcuts({ route: { name: "session", mid: "mac", sid: "s1" }, narrow, toggleDrawer });
  return null;
}

const PANEL = '<aside data-side-panel role="dialog" aria-modal="true" aria-label="Files"></aside>';

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  closePanel();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  document.body.innerHTML = "";
});

function press(key: string, alt = false) {
  const mac = currentPlatform() === "mac";
  const event = new KeyboardEvent("keydown", {
    key,
    code: `Key${key.toUpperCase()}`,
    metaKey: mac,
    ctrlKey: !mac,
    altKey: alt,
    bubbles: true,
    cancelable: true,
  });
  act(() => void window.dispatchEvent(event));
  return event;
}

describe("overlayState", () => {
  it("distinguishes no overlay, the sidebar drawer, the narrow side panel and a blocking overlay", () => {
    expect(overlayState()).toBe("none");

    document.body.innerHTML = `<div role="dialog" aria-modal="true" aria-label="${SIDEBAR_LABEL}"></div>`;
    expect(overlayState()).toBe("drawer");

    document.body.innerHTML = PANEL;
    expect(overlayState()).toBe("panel");

    document.body.innerHTML = PANEL + '<div role="dialog" aria-modal="true" aria-label="Confirm"></div>';
    expect(overlayState()).toBe("blocked");

    document.body.innerHTML = PANEL + '<div role="menu"></div>';
    expect(overlayState()).toBe("blocked");

    document.body.innerHTML = PANEL + '<dialog open></dialog><div role="alertdialog"></div>';
    expect(overlayState()).toBe("blocked");

    document.body.innerHTML = PANEL + '<div data-shortcut-layer></div>';
    expect(overlayState()).toBe("blocked");

    document.body.innerHTML = '<aside data-side-panel role="dialog" aria-modal="true" inert aria-label="Files"></aside>';
    expect(overlayState()).toBe("none");
  });
});

describe("shortcuts over the narrow side panel", () => {
  it("runs Mod+B and Mod+Alt+B while the narrow panel is the active overlay", () => {
    document.body.insertAdjacentHTML("beforeend", PANEL);
    const toggleDrawer = vi.fn();
    act(() => root.render(<Shell narrow toggleDrawer={toggleDrawer} />));
    openPanel({ kind: "usage" });

    expect(press("b").defaultPrevented).toBe(true);
    expect(getPanel()).toBeNull();

    openPanel({ kind: "usage" });
    expect(press("b", true).defaultPrevented).toBe(true);
    expect(toggleDrawer).toHaveBeenCalledTimes(1);
    expect(getPanel()).not.toBeNull();
  });

  it("still blocks other commands over the narrow panel", () => {
    document.body.insertAdjacentHTML("beforeend", PANEL);
    const toggleDrawer = vi.fn();
    act(() => root.render(<Shell narrow toggleDrawer={toggleDrawer} />));
    openPanel({ kind: "usage" });

    // Mod+E (group the sidebar) is not exempt: the panel overlay holds it off.
    const groups = press("e");
    expect(groups.defaultPrevented).toBe(false);
    expect(getPanel()).not.toBeNull();
  });

  it("keeps both toggles blocked while a dialog, menu or palette stands above the panel", () => {
    document.body.insertAdjacentHTML("beforeend", PANEL);
    const toggleDrawer = vi.fn();
    act(() => root.render(<Shell narrow toggleDrawer={toggleDrawer} />));
    for (const above of [
      '<div role="dialog" aria-modal="true" aria-label="Confirm"></div>',
      '<div role="menu"></div>',
      '<div data-shortcut-layer></div>',
    ]) {
      openPanel({ kind: "usage" });
      document.body.insertAdjacentHTML("beforeend", above);
      expect(press("b").defaultPrevented, above).toBe(false);
      expect(press("b", true).defaultPrevented, above).toBe(false);
      expect(toggleDrawer, above).not.toHaveBeenCalled();
      expect(getPanel(), above).not.toBeNull();
      document.body.lastElementChild!.remove();
      closePanel();
    }
  });
});
