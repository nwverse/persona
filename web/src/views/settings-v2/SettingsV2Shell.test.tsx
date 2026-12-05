// @vitest-environment jsdom
// Settings v2 Shell, SSOT Right-Rail TOC, default-OFF Continuous Scroll Mode,
// polished Appearance (+ ?safe_ui=1) & Shortcuts, Modules subpage, and Mobile back stack (#23352).
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false, reduced: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query === "(prefers-reduced-motion: reduce)") return mediaState.reduced;
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { registerModule, resetModulesForTest } from "../../core/module-host";
import { initI18n } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { readSettingsScrollMode, writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { categoryLabel, groupLabel, V2_CATEGORIES, V2_GROUPS } from "./registry";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  await initI18n("en");
  installMockObservers(1052);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({}))));

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  resetModulesForTest();
  localStorage.clear();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 information architecture", () => {
  it.each(["en", "zh-Hans", "ja"])("keeps 4 balanced groups x 16 concise categories with zero compound labels or collisions in %s", async (lang) => {
    await initI18n(lang);
    expect(V2_GROUPS).toHaveLength(4);
    expect(V2_CATEGORIES).toHaveLength(16);

    const groupNames = new Set(V2_GROUPS.map((g) => groupLabel(g)));
    expect(groupNames.size).toBe(4);

    const catNames = new Set<string>();
    for (const cat of V2_CATEGORIES) {
      const label = categoryLabel(cat);
      expect(label).not.toMatch(/[&与]/);
      expect(groupNames.has(label), `collision with group name: ${label}`).toBe(false);
      expect(catNames.has(label), `duplicate category name: ${label}`).toBe(false);
      catNames.add(label);
    }
  });
});

describe("Settings v2 shell behavior", () => {
  it("sets data-settings-focused on [data-app-shell] while mounted and cleans up on unmount", async () => {
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(appShell.hasAttribute("data-settings-focused")).toBe(true);
    expect(host.querySelectorAll("[data-settings-nav-group]")).toHaveLength(4);
    expect(host.querySelectorAll("[data-settings-v2-tab]")).toHaveLength(16);
    expect(host.querySelector("[data-settings-back-home]")).not.toBeNull();
    expect(host.querySelector("[data-settings-search-input]")).not.toBeNull();
    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Appearance");

    act(() => root.unmount());
    expect(appShell.hasAttribute("data-settings-focused")).toBe(false);
    // Re-create root so afterEach unmount stays clean.
    root = createRoot(host);
  });

  it("renders polished Appearance controls, auto-registers SSOT right-rail TOC, and supports ?safe_ui=1", async () => {
    history.replaceState(null, "", "/settings?tab=appearance&safe_ui=1");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Native Appearance controls
    expect(host.querySelector('[data-settings-row="theme"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="tone"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="theme-color"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="surface-style"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="font"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="sidebar-pages"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="turn-loading-icon"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="scroll-mode"]')).not.toBeNull();

    // Safe UI banner & disabled static presets
    expect(host.querySelector("[data-safe-ui-banner]")).not.toBeNull();
    const presetBtn = host.querySelector<HTMLButtonElement>('[data-ui-preset-option="compact"]');
    expect(presetBtn?.disabled).toBe(true);

    // SSOT right-rail TOC populated directly from top-level <Group title> cards (>= 4)
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems.length).toBeGreaterThanOrEqual(6);
    expect(tocItems).toContain("Appearance");
    expect(tocItems).toContain("Text & Fonts");
    expect(tocItems).toContain("Safe UI");
  });

  it("renders Shortcuts with key recorder and supports live cross-page search & Modified filter", async () => {
    localStorage.setItem("persona.theme", "dark");
    history.replaceState(null, "", "/settings?tab=shortcuts");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="shortcuts-terminal"]')).not.toBeNull();

    // Cmd+K focuses search input
    const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true }));
    });
    expect(document.activeElement).toBe(input);

    // Modified-only filter narrows sidebar categories
    const filterBtn = host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!;
    expect(filterBtn.getAttribute("aria-pressed")).toBe("false");
    await act(async () => filterBtn.click());
    expect(filterBtn.getAttribute("aria-pressed")).toBe("true");
    const filteredTabs = [...host.querySelectorAll<HTMLElement>("[data-settings-v2-tab]")].map((el) => el.dataset.settingsV2Tab);
    expect(filteredTabs).toContain("appearance");
    expect(filteredTabs.length).toBeLessThan(16);
  });

  it("defaults to paginated mode and lazily mounts sections in optional continuous-scroll mode", async () => {
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Default OFF: paginated view, no stream DOM
    expect(readSettingsScrollMode()).toBe(false);
    expect(host.querySelector("[data-settings-v2-stream]")).toBeNull();

    // Toggle continuous scroll ON
    const toggle = host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!;
    expect(toggle.getAttribute("aria-pressed")).toBe("false");
    await act(async () => toggle.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(readSettingsScrollMode()).toBe(true);
    const stream = host.querySelector("[data-settings-v2-stream]");
    expect(stream).not.toBeNull();
    expect(host.querySelectorAll("[data-settings-v2-stream-group]")).toHaveLength(4);
    expect(host.querySelectorAll("[data-settings-v2-stream-section]")).toHaveLength(16);

    // Progressive mounting: only initial category ('appearance') is mounted; off-screen 'shortcuts' stays placeholder
    expect(host.querySelector('[data-settings-v2-stream-section="appearance"]')?.getAttribute("data-settings-v2-mounted")).toBe("true");
    expect(host.querySelector('[data-settings-v2-stream-section="shortcuts"]')?.getAttribute("data-settings-v2-mounted")).toBe("false");

    // Clicking 'shortcuts' in the left sidebar mounts & jumps to it
    const shortcutsTab = host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="shortcuts"]')!;
    await act(async () => shortcutsTab.click());
    await flush();
    expect(host.querySelector('[data-settings-v2-stream-section="shortcuts"]')?.getAttribute("data-settings-v2-mounted")).toBe("true");
    expect(shortcutsTab.getAttribute("aria-current")).toBe("page");

    // Toggle back to paginated mode
    const streamToggle = host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!;
    await act(async () => streamToggle.click());
    await flush();
    expect(readSettingsScrollMode()).toBe(false);
    expect(host.querySelector("[data-settings-v2-stream]")).toBeNull();
  });

  it("opens enabled module subpages in-place under Modules with a Back to Modules button", async () => {
    registerModule({
      id: "weekly-review",
      title: () => "Weekly Review",
      description: () => "Weekly review module",
      settingsTabs: [
        {
          key: "weekly-review",
          label: () => "Weekly Review",
          hint: () => "Weekly review schedule",
          icon: "book",
          group: "assistant",
        },
      ],
      load: async () => ({
        settings: {
          "weekly-review": () => <div data-testid="weekly-review-subpage">Weekly review settings</div>,
        },
      }),
    });

    history.replaceState(null, "", "/settings?tab=modules");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const entry = host.querySelector<HTMLButtonElement>('[data-settings-row="module-entry-weekly-review"]');
    expect(entry).not.toBeNull();
    await act(async () => entry!.click());
    await flush();

    expect(host.querySelector("[data-settings-subpage-back]")).not.toBeNull();
    expect(host.querySelector('[data-testid="weekly-review-subpage"]')).not.toBeNull();

    // Back button returns to Modules root
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-subpage-back]")!.click());
    await flush();
    expect(host.querySelector("[data-settings-subpage-back]")).toBeNull();
    expect(host.querySelector('[data-settings-row="module-entry-weekly-review"]')).not.toBeNull();
  });

  it("renders crisp mobile category list and detail back stack on narrow viewports", async () => {
    mediaState.phone = true;
    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Bare /settings on mobile shows category list, no desktop sidebar
    expect(host.querySelector("[data-settings-v2-sidebar]")).toBeNull();
    expect(host.querySelector("[data-settings-v2-mobile-list]")).not.toBeNull();

    // Tapping Shortcuts opens detail page with back button
    const buttons = [...host.querySelectorAll<HTMLButtonElement>("[data-settings-v2-mobile-list] button")];
    const shortcutsBtn = buttons.find((b) => b.textContent?.includes("Shortcuts"));
    expect(shortcutsBtn).not.toBeUndefined();
    await act(async () => shortcutsBtn!.click());
    await flush();

    expect(host.querySelector("[data-settings-v2-mobile-list]")).toBeNull();
    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
    const header = host.querySelector("header");
    expect(header?.className).toContain("h-14");
  });
});
