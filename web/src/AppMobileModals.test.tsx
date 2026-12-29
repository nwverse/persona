// @vitest-environment jsdom
// Narrow screens show the sidebar drawer and the side panel as two overlays of the same page. Only one modal may be
// open at a time: opening the drawer or the side panel closes the other (including via Meta+B and locateInSidebar),
// Escape always closes the visible overlay, and <main> stays inert exactly while one is open.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const viewport = vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
  const narrowQueries = new Set(["(max-width: 1023px)", "(max-width: 767px)", "(max-width: 639px)"]);
  const state = { narrow: true };
  const listeners = new Set<() => void>();
  const mql = (query: string) => ({
    get matches() { return state.narrow && narrowQueries.has(query); },
    media: query,
    onchange: null,
    addEventListener(_type: string, listener: () => void) { listeners.add(listener); },
    removeEventListener(_type: string, listener: () => void) { listeners.delete(listener); },
    addListener(listener: () => void) { listeners.add(listener); },
    removeListener(listener: () => void) { listeners.delete(listener); },
    dispatchEvent: () => false,
  });
  window.matchMedia = mql as unknown as typeof window.matchMedia;
  return {
    state,
    mql,
    setNarrow(narrow: boolean) {
      state.narrow = narrow;
      for (const listener of [...listeners]) listener();
    },
  };
});
vi.mock("./views/shell/navigation/Sidebar", () => ({
  Sidebar: () => <button type="button" data-sidebar-item>Sidebar item</button>,
  SidebarRail: () => null,
}));
vi.mock("./views/Home", () => ({ Home: () => <div data-home /> }));
vi.mock("./views/shell/chat/ChatView", () => ({ ChatView: () => null }));
vi.mock("./views/session/FilesPanel", () => ({
  FilesPanel: ({ onClose }: { onClose: () => void }) => (
    <div data-files-panel>
      <button type="button" onClick={onClose}>Close files</button>
      <button type="button">Files action</button>
    </div>
  ),
}));
vi.mock("./views/UsagePopover", () => ({
  UsagePopover: () => null,
  UsagePanel: () => <div data-usage-panel><button type="button">Usage action</button></div>,
}));
vi.mock("./views/shell/overlays/Palette", () => ({ Palette: () => null }));
vi.mock("./views/NewAgent", () => ({ NewAgent: () => null }));
vi.mock("./pages/staged-new-agent/StagedNewAgentPage", () => ({
  StagedNewAgentPage: () => null,
  StagedNewAgentRoute: () => null,
}));
vi.mock("./views/shell/overlays/NewWorktreeHost", () => ({ NewWorktreeHost: () => null }));
vi.mock("./views/shell/overlays/SplitStage", () => ({ SplitStage: () => null }));
vi.mock("./views/shell/overlays/ShortcutHelp", () => ({ ShortcutHelp: () => null }));
vi.mock("./lib/error-hook", async (load) => ({
  ...(await load<typeof import("./lib/error-hook")>()),
  reportBoundary: () => {},
}));
vi.mock("./lib/store", async (load) => ({
  ...(await load<typeof import("./lib/store")>()),
  connect: () => {},
  disconnect: () => {},
}));
const shortcuts = vi.hoisted(() => ({ platform: "mac" as "mac" | "other" }));
vi.mock("./lib/platform", async (load) => ({
  ...(await load<typeof import("./lib/platform")>()),
  currentPlatform: () => shortcuts.platform,
}));
import { App } from "./App";
import { setToken } from "./lib/api";
import { closePanel } from "./lib/panel";
import { clearSidebarLocate, locateInSidebar } from "./lib/sidebar-api";
import { refresh, reset } from "./lib/store";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const until = async (check: () => void) => {
  for (let i = 0; i < 500; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
    try {
      return check();
    } catch {
      // not yet
    }
  }
  check();
};
const main = () => host.querySelector<HTMLElement>("[data-app-shell] > main")!;
// React writes inert as the boolean attribute; jsdom does not reflect it as a property, so assert the real attribute.
const mainInert = () => main().hasAttribute("inert");
const drawer = () => host.querySelector<HTMLElement>("[data-sidebar-column]");
const drawerOpen = () =>
  drawer()?.getAttribute("role") === "dialog" &&
  drawer()?.getAttribute("aria-modal") === "true" &&
  drawer()?.classList.contains("translate-x-0") === true;
const panel = () => host.querySelector<HTMLElement>("aside[data-side-panel]");
const panelOpen = () => Boolean(panel());

async function press(key: string, mods: { mod?: boolean; alt?: boolean } = {}) {
  const mac = shortcuts.platform === "mac";
  const event = new KeyboardEvent("keydown", {
    key,
    code: `Key${key.toUpperCase()}`,
    metaKey: Boolean(mods.mod) && mac,
    ctrlKey: Boolean(mods.mod) && !mac,
    altKey: Boolean(mods.alt),
    bubbles: true,
    cancelable: true,
  });
  await act(async () => { window.dispatchEvent(event); });
  return event;
}
async function pressEscape() {
  const event = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  await act(async () => { (document.activeElement ?? document.body).dispatchEvent(event); });
  return event;
}

beforeEach(() => {
  viewport.state.narrow = true;
  localStorage.clear();
  sessionStorage.clear();
  setToken("tok");
  history.replaceState(null, "", "/s/mac/s1");
  // jsdom lays nothing out; make focus queries treat shown controls as laid out.
  vi.spyOn(Element.prototype, "getClientRects").mockImplementation(function (this: Element) {
    return (this.matches(".hidden") ? [] : [{}]) as unknown as DOMRectList;
  });
  const answers: Record<string, unknown> = {
    "/api/v1/machines": { machines: [{ id: "mac", name: "Mac", online: true }] },
    "/api/v1/sessions": {
      sessions: [{ machine_id: "mac", session_id: "s1", title: "Agent", state: "working", status: "working", cwd: "/demo", updated_at: "2026-11-28T08:00:00Z" }],
    },
    "/api/v1/assistant": { machine_id: "mac", main: "main", conversations: [], tasks: [], memory: [] },
    "/api/v1/todos": { todos: [] },
    "/api/v1/workspaces": { workspaces: [] },
    "/api/v1/extensions/ui": { slots: [] },
  };
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(answers[new URL(url, "http://x").pathname] ?? {}), { headers: { "Content-Type": "application/json" } }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  clearSidebarLocate();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function start() {
  await act(() => refresh());
  await act(async () => root.render(<App />));
  await flush();
  await until(() => expect(main()).not.toBeNull());
}

describe("narrow sidebar drawer and side panel coordination", () => {
  it("drawer + Meta+B: opening the side panel closes the drawer, Escape closes the panel and <main> inert tracks the modal", async () => {
    await start();
    expect(mainInert()).toBe(false);
    expect(drawerOpen()).toBe(false);
    expect(panelOpen()).toBe(false);

    await press("b", { mod: true, alt: true }); // Mod+Alt+B opens the sidebar drawer
    await until(() => expect(drawerOpen()).toBe(true));
    expect(mainInert()).toBe(true);

    await press("b", { mod: true }); // Mod+B opens the side panel over the page
    await until(() => expect(panelOpen()).toBe(true));
    await until(() => expect(drawerOpen()).toBe(false));
    expect(panel()!.getAttribute("role")).toBe("dialog");
    expect(panel()!.getAttribute("aria-modal")).toBe("true");
    expect(panel()!.contains(document.activeElement)).toBe(true);
    expect(mainInert()).toBe(true);

    await pressEscape();
    await until(() => expect(panelOpen()).toBe(false));
    await until(() => expect(mainInert()).toBe(false));
    expect(drawerOpen()).toBe(false);
  });

  it("side panel then locateInSidebar: the panel closes, the drawer opens and <main> stays inert without a stale unlock", async () => {
    await start();
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    expect(mainInert()).toBe(true);

    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    await until(() => expect(drawerOpen()).toBe(false));
    expect(mainInert()).toBe(true);

    // The desktop "locate in sidebar" path opens the narrow drawer while the side panel is still open.
    act(() => void locateInSidebar({ key: "j:s1", session: { machineId: "mac", sessionId: "s1" } }));
    await until(() => expect(drawerOpen()).toBe(true));
    await until(() => expect(panelOpen()).toBe(false));
    expect(drawer()!.contains(document.activeElement)).toBe(true);
    expect(mainInert()).toBe(true); // drawer open => page inert; never rewritten false by a closing panel

    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    await until(() => expect(mainInert()).toBe(false));
  });

  it("Mod+B closes the narrow side panel and Mod+Alt+B switches it to the drawer", async () => {
    await start();
    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    expect(panel()!.getAttribute("role")).toBe("dialog");
    expect(mainInert()).toBe(true);

    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(false));
    await until(() => expect(mainInert()).toBe(false));

    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    await until(() => expect(panelOpen()).toBe(false));
    expect(mainInert()).toBe(true);

    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    await until(() => expect(mainInert()).toBe(false));
  });

  it("keeps Mod+B and Mod+Alt+B blocked while a dialog, menu or palette stands above the panel", async () => {
    await start();
    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    for (const markup of [
      '<div role="dialog" aria-modal="true" aria-label="Confirm"></div>',
      '<div role="menu"></div>',
      '<div data-shortcut-layer></div>',
    ]) {
      document.body.insertAdjacentHTML("beforeend", markup);
      const above = document.body.lastElementChild!;
      try {
        await press("b", { mod: true });
        await press("b", { mod: true, alt: true });
        expect(panelOpen(), markup).toBe(true);
        expect(drawerOpen(), markup).toBe(false);
      } finally {
        above.remove();
      }
    }
    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(false));
  });

  it("side panel -> locateInSidebar -> drawer -> Escape restores focus to the original page opener", async () => {
    await start();
    const opener = document.createElement("button");
    opener.type = "button";
    opener.textContent = "Original page opener";
    main().prepend(opener);
    act(() => opener.focus());
    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));

    act(() => void locateInSidebar({ key: "j:s1", session: { machineId: "mac", sessionId: "s1" } }));
    await until(() => expect(drawerOpen()).toBe(true));
    await until(() => expect(panelOpen()).toBe(false));
    expect(drawer()!.contains(document.activeElement)).toBe(true);
    expect(mainInert()).toBe(true);

    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    expect(document.activeElement).toBe(opener);
    expect(mainInert()).toBe(false);
  });

  it("drawer -> Mod+B panel handoff restores the drawer's original page opener when the panel closes", async () => {
    await start();
    const opener = document.createElement("button");
    opener.type = "button";
    opener.textContent = "Original page opener";
    main().prepend(opener);
    act(() => opener.focus());
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    expect(drawer()!.contains(document.activeElement)).toBe(true);

    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    await until(() => expect(drawerOpen()).toBe(false));
    expect(drawer()!.contains(document.activeElement)).toBe(false);

    await pressEscape();
    await until(() => expect(panelOpen()).toBe(false));
    expect(document.activeElement).toBe(opener);
  });

  it("restores a non-first page opener across direct drawer, panel-to-drawer and drawer-to-panel handoffs", async () => {
    await start();
    const leading = document.createElement("button");
    leading.type = "button";
    leading.textContent = "Leading page action";
    const opener = document.createElement("button");
    opener.type = "button";
    opener.textContent = "Non-first page opener";
    main().prepend(leading, opener);
    const order = [...main().querySelectorAll("button")];
    expect(order.indexOf(leading)).toBeGreaterThanOrEqual(0);
    expect(order.indexOf(opener)).toBeGreaterThan(order.indexOf(leading));

    // Direct drawer open -> Escape.
    act(() => opener.focus());
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    expect(document.activeElement).toBe(opener);

    // Drawer -> Mod+B panel -> Escape.
    act(() => opener.focus());
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    await until(() => expect(drawerOpen()).toBe(false));
    await pressEscape();
    await until(() => expect(panelOpen()).toBe(false));
    expect(document.activeElement).toBe(opener);

    // Drawer already open: a repeated locateInSidebar must not overwrite the saved opener.
    act(() => opener.focus());
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));
    act(() => void locateInSidebar({ key: "j:s1", session: { machineId: "mac", sessionId: "s1" } }));
    await flush();
    expect(drawerOpen()).toBe(true);
    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    expect(document.activeElement).toBe(opener);

    // Panel -> locateInSidebar -> drawer -> Escape, with the same locate requested again in the same event loop.
    act(() => opener.focus());
    await press("b", { mod: true });
    await until(() => expect(panelOpen()).toBe(true));
    act(() => {
      const target = { key: "j:s1", session: { machineId: "mac", sessionId: "s1" } } as const;
      void locateInSidebar(target);
      void locateInSidebar(target);
    });
    await until(() => expect(drawerOpen()).toBe(true));
    await until(() => expect(panelOpen()).toBe(false));
    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    expect(document.activeElement).toBe(opener);
    expect(document.activeElement).not.toBe(leading);
  });

  it("closing the drawer without a connected opener focuses a visible non-text page control, not body", async () => {
    await start();
    const input = document.createElement("input");
    input.setAttribute("aria-label", "Search");
    const fallback = document.createElement("button");
    fallback.type = "button";
    fallback.textContent = "Page action";
    main().append(input, fallback);
    const opener = document.createElement("button");
    opener.type = "button";
    opener.textContent = "Gone opener";
    main().prepend(opener);
    act(() => opener.focus());
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));

    opener.remove();
    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement).not.toBe(input);
    expect(main().contains(document.activeElement)).toBe(true);
    expect((document.activeElement as HTMLElement).matches("button, a[href], [role=button]")).toBe(true);
    expect(fallback.isConnected).toBe(true);
  });

  it.each(["disabled", "hidden"] as const)("closing the drawer with a connected %s opener falls back to a visible non-text page control, not body", async (state) => {
    await start();
    const input = document.createElement("input");
    input.setAttribute("aria-label", "Search");
    const fallback = document.createElement("button");
    fallback.type = "button";
    fallback.textContent = "Page action";
    main().append(input, fallback);
    const opener = document.createElement("button");
    opener.type = "button";
    opener.textContent = "Opener";
    main().prepend(opener);
    act(() => opener.focus());
    await press("b", { mod: true, alt: true });
    await until(() => expect(drawerOpen()).toBe(true));

    if (state === "disabled") opener.disabled = true;
    else opener.hidden = true;
    await pressEscape();
    await until(() => expect(drawerOpen()).toBe(false));
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement).not.toBe(opener);
    expect(document.activeElement).not.toBe(input);
    expect(main().contains(document.activeElement)).toBe(true);
    expect((document.activeElement as HTMLElement).matches("button, a[href], [role=button]")).toBe(true);
  });

  it("keeps first-load focus on body and leaves main without tabindex when narrow mounts with the drawer closed", async () => {
    await start();
    expect(document.activeElement).toBe(document.body);
    expect(main().hasAttribute("tabindex")).toBe(false);
    expect(drawerOpen()).toBe(false);
    expect(panelOpen()).toBe(false);
  });

  it("keeps body focus and main tabindex untouched when resizing wide to narrow with the drawer never opened", async () => {
    act(() => viewport.setNarrow(false));
    await start();
    expect(document.activeElement).toBe(document.body);
    expect(drawerOpen()).toBe(false);
    expect(panelOpen()).toBe(false);

    act(() => viewport.setNarrow(true));
    await flush();
    expect(document.activeElement).toBe(document.body);
    expect(main().hasAttribute("tabindex")).toBe(false);
    expect(drawerOpen()).toBe(false);
    expect(panelOpen()).toBe(false);

    // An existing focused page control is left where it was by the same resize.
    act(() => viewport.setNarrow(false));
    await flush();
    const pageControl = document.createElement("button");
    pageControl.type = "button";
    pageControl.textContent = "Focused page control";
    main().prepend(pageControl);
    act(() => pageControl.focus());
    act(() => viewport.setNarrow(true));
    await flush();
    expect(document.activeElement).toBe(pageControl);
    expect(main().hasAttribute("tabindex")).toBe(false);
    expect(drawerOpen()).toBe(false);
    expect(panelOpen()).toBe(false);
  });

  it("repeated alternation keeps <main> inert bound to the actual open modal", async () => {
    await start();
    for (let step = 0; step < 2; step++) {
      await press("b", { mod: true, alt: true });
      await until(() => expect(drawerOpen()).toBe(true));
      expect(mainInert()).toBe(true);

      await press("b", { mod: true });
      await until(() => expect(panelOpen()).toBe(true));
      await until(() => expect(drawerOpen()).toBe(false));
      expect(mainInert()).toBe(true);

      await pressEscape();
      await until(() => expect(panelOpen()).toBe(false));
      expect(mainInert()).toBe(false);
    }
  });
});
