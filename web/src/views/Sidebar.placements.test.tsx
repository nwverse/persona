// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../lib/ui-placements-wire";

const placementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  narrow: false,
  assistant: undefined as Record<string, unknown> | undefined,
}));

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placementsState.value,
}));

vi.mock("../lib/viewport", async (original) => ({
  ...(await original<typeof import("../lib/viewport")>()),
  useMedia: (query: string) => (query === "(display-mode: standalone)" ? false : placementsState.narrow),
}));

const MOCK_MACHINES = [{ id: "m1", name: "Hub", online: true }] as never[];

vi.mock("../lib/store", async (original) => {
  const real = await original<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) =>
        sel({
          ...s,
          loaded: true,
          machines: MOCK_MACHINES,
          assistant: (placementsState.assistant ?? s.assistant) as never,
        }),
      ),
  };
});

import { initI18n, t } from "../i18n";
import { setRecentCount } from "../lib/sidebar-recent";
import { AssistantSwitcherMenu } from "./AssistantSwitcherMenu";
import { Sidebar, SidebarRail } from "./Sidebar";
import {
  NAV_CONVERSATION_CREATE,
  NAV_CONVERSATION_DISPLAY,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_THEME,
  SIDEBAR_CONVERSATIONS_REGION,
  SIDEBAR_HEADER_REGION,
  projectSidebarConversations,
  projectSidebarHeader,
} from "./sidebar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

const defaultHeaderBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
  entries: [
    webEntry(NAV_SEARCH_CHATS, "pinned"),
    webEntry(NAV_OPEN_SPLIT, "pinned"),
    webEntry(NAV_THEME, "pinned"),
    webEntry(NAV_FULLSCREEN, "hidden"),
  ],
};

const defaultConvBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
  limit: 5,
  entries: [
    webEntry(NAV_CONVERSATION_DISPLAY, "pinned"),
    webEntry(NAV_CONVERSATION_CREATE, "pinned"),
  ],
};

function makeSnapshot(overrides: UIPlacementBucket[] = []): PublicPlacements {
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline: [defaultHeaderBucket, defaultConvBucket],
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [defaultHeaderBucket, defaultConvBucket],
    },
  };
}

describe("sidebar placement pure projections", () => {
  it("matches bundled defaults and Option A per-client scope overrides for sidebar-header", () => {
    const bundled = projectSidebarHeader(undefined, "regular");
    expect(bundled.barOrder).toEqual([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT]);
    expect(bundled.showThemeInMenu).toBe(true);
    expect(bundled.showFullscreenInBar).toBe(false);

    const rec = projectSidebarHeader(makeSnapshot(), "regular");
    expect(rec.barOrder).toEqual([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT]);
    expect(rec.showThemeInMenu).toBe(true);
    expect(rec.showFullscreenInBar).toBe(false);
    expect(rec.showFullscreenInMenu).toBe(false);

    const scoped = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        order: [uIPlacementID(NAV_OPEN_SPLIT), uIPlacementID(NAV_SEARCH_CHATS)],
        entries: [
          { id: uIPlacementID(NAV_THEME), visibility: "hidden" },
          { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        entries: [{ id: uIPlacementID(NAV_OPEN_SPLIT), visibility: "hidden" }],
      },
    ]);

    const reg = projectSidebarHeader(scoped, "regular");
    expect(reg.barOrder).toEqual([NAV_OPEN_SPLIT, NAV_SEARCH_CHATS, NAV_FULLSCREEN]);
    expect(reg.showThemeInMenu).toBe(false);
    expect(reg.showFullscreenInBar).toBe(true);

    const cmp = projectSidebarHeader(scoped, "compact");
    expect(cmp.barOrder).toEqual([NAV_SEARCH_CHATS]);
    expect(cmp.showThemeInMenu).toBe(true);
    expect(cmp.showFullscreenInBar).toBe(false);
  });

  it("enforces Limit 5 default, explicit limit overrides, unlimited 0, and legacy local count preservation", () => {
    expect(projectSidebarConversations(makeSnapshot(), "regular", 5).recentLimit).toBe(5);
    // Existing user who had localStorage set to 10 keeps it until an explicit placement override is written.
    expect(projectSidebarConversations(makeSnapshot(), "regular", 10).recentLimit).toBe(10);

    const limit3 = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 3,
      },
    ]);
    expect(projectSidebarConversations(limit3, "regular", 10).recentLimit).toBe(3);
    expect(projectSidebarConversations(limit3, "compact", 5).recentLimit).toBe(5);

    const unlimited = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 0,
      },
    ]);
    expect(projectSidebarConversations(unlimited, "regular", 5).recentLimit).toBe(Number.MAX_SAFE_INTEGER);
  });
});

describe("Sidebar and AssistantSwitcherMenu runtime placement wiring", () => {
  let host: HTMLDivElement;
  let root: Root;

  const chats = Array.from({ length: 8 }, (_, idx) => ({
    machine_id: "m1",
    session_id: `chat-${idx + 1}`,
    title: `Chat ${idx + 1}`,
    cwd: "/work",
    status: "idle" as const,
    state: "idle" as const,
    assistant: true,
    updated_at: new Date(Date.UTC(2026, 11, 10, 12, 0, 50 - idx)).toISOString(),
  }));

  beforeEach(async () => {
    await initI18n("en");
    placementsState.value = undefined;
    placementsState.narrow = false;
    placementsState.assistant = {
      machine_id: "m1",
      main: "main-chat",
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        ...chats,
      ],
    };
    setRecentCount(5);
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    placementsState.value = undefined;
    placementsState.narrow = false;
    setRecentCount(5);
    Reflect.deleteProperty(document, "fullscreenEnabled");
    Reflect.deleteProperty(document, "exitFullscreen");
    Reflect.deleteProperty(document.documentElement, "requestFullscreen");
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("reorders, hides, and pins header controls while keeping AssistantSwitcher host-protected", () => {
    const enterFullscreen = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(document, "fullscreenEnabled", { configurable: true, value: true });
    Object.defineProperty(document, "exitFullscreen", { configurable: true, value: vi.fn().mockResolvedValue(undefined) });
    Object.defineProperty(document.documentElement, "requestFullscreen", { configurable: true, value: enterFullscreen });

    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        order: [uIPlacementID(NAV_OPEN_SPLIT), uIPlacementID(NAV_FULLSCREEN)],
        entries: [
          { id: uIPlacementID("core/navigation.switch-assistant"), visibility: "hidden" },
          { id: uIPlacementID(NAV_SEARCH_CHATS), visibility: "hidden" },
          { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned" },
        ],
      },
    ]);

    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });

    // AssistantSwitcher remains host-protected and visible even if layout tries to hide it.
    expect(host.querySelector('[data-ui-placement="core/navigation.switch-assistant"][data-ui-protected="true"]')).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SEARCH_CHATS}"]`)).toBeNull();
    const headerControls = [
      ...host.querySelectorAll<HTMLElement>(`[data-ui-placement="${NAV_OPEN_SPLIT}"], [data-ui-placement="${NAV_FULLSCREEN}"]`),
    ].map((el) => el.dataset.uiPlacement);
    expect(headerControls).toEqual([NAV_OPEN_SPLIT, NAV_FULLSCREEN]);

    const fsBtn = host.querySelector<HTMLButtonElement>("[data-sidebar-fullscreen-btn]")!;
    act(() => fsBtn.click());
    expect(enterFullscreen).toHaveBeenCalledOnce();
  });

  it("honors sidebar-conversations action visibility, order, and Recent list Limit (5 default -> 3 -> 0 unlimited)", () => {
    placementsState.value = makeSnapshot();
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    // Default Limit 5 shows 5 recent chats (chat-1..chat-5).
    expect(host.textContent).toContain("Chat 5");
    expect(host.textContent).not.toContain("Chat 6");

    // Reorder conversation-create before conversation-display and lower limit to 3.
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 3,
        order: [uIPlacementID(NAV_CONVERSATION_CREATE), uIPlacementID(NAV_CONVERSATION_DISPLAY)],
      },
    ]);
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.textContent).toContain("Chat 3");
    expect(host.textContent).not.toContain("Chat 4");
    const convButtons = [
      ...host.querySelectorAll<HTMLElement>(`[data-ui-placement="${NAV_CONVERSATION_CREATE}"], [data-ui-placement="${NAV_CONVERSATION_DISPLAY}"]`),
    ].map((el) => el.dataset.uiPlacement);
    expect(convButtons).toEqual([NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY]);

    // Limit 0 shows all 8 recent chats; hiding conversation-display removes its button.
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 0,
        entries: [{ id: uIPlacementID(NAV_CONVERSATION_DISPLAY), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.textContent).toContain("Chat 8");
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DISPLAY}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_CREATE}"]`)).not.toBeNull();
  });

  it("hides theme rows in AssistantSwitcherMenu when core/navigation.theme is hidden while keeping Settings reachable", () => {
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        entries: [{ id: uIPlacementID(NAV_THEME), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(
        <AssistantSwitcherMenu
          mode="sidebar"
          anchor={host}
          onClose={() => {}}
          hasAssistant
          roster={null}
          current=""
          badges={{}}
          now={0}
          onSwitch={() => {}}
          onShowCode={() => {}}
          onNewAssistant={() => {}}
          otherHubs={[]}
          settingsInSidebar={false}
          onDisconnect={() => {}}
        />,
      );
    });
    const menuText = document.querySelector('[role="menu"]')?.textContent ?? "";
    expect(menuText).not.toContain(t("sidebar.theme_light"));
    expect(menuText).not.toContain(t("sidebar.theme_dark"));
    // Settings and Disconnect remain reachable.
    expect(menuText).toContain(t("sidebar.nav_settings"));
    expect(menuText).toContain(t("sidebar.disconnect"));
  });

  it("hides search and new-chat in SidebarRail when hidden by placements", () => {
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        entries: [{ id: uIPlacementID(NAV_SEARCH_CHATS), visibility: "hidden" }],
      },
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [{ id: uIPlacementID(NAV_CONVERSATION_CREATE), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`button[aria-label="${t("sidebar.search_sessions")}"]`)).toBeNull();
    expect(host.querySelector(`a[aria-label="${t("sidebar.new_chat")}"]`)).toBeNull();
    // Main chat stays host-protected.
    expect(host.querySelector(`a[aria-label="${t("sidebar.main_chat")}"]`)).not.toBeNull();
  });
});
