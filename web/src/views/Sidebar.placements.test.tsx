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
  features: [] as string[],
  pins: undefined as { sessions: string[]; spaces: string[]; directories: string[] } | undefined,
  sessions: undefined as Record<string, unknown[]> | undefined,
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
  publicPlacementsSnapshot: () => placementsState.value,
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
          features: placementsState.features,
          pins: (placementsState.pins ?? s.pins) as never,
          sessions: (placementsState.sessions ?? s.sessions) as never,
          assistant: (placementsState.assistant ?? s.assistant) as never,
        }),
      ),
  };
});

import { initI18n, t } from "../i18n";
import { applyLeadersEvent, resetDirectionNames } from "../lib/direction-names";
import { setRecentCount } from "../lib/sidebar-recent";
import { HOME_FEATURE, setShellEntry } from "../lib/shell-entry";
import { AssistantSwitcherMenu } from "./AssistantSwitcherMenu";
import { Sidebar, SidebarRail } from "./Sidebar";
import { SidebarRowHoverHost } from "./SidebarRowHover";
import { UsageBars } from "./UsageBars";
import {
  NAV_CONVERSATION_CREATE,
  NAV_CONVERSATION_DISPLAY,
  NAV_CONVERSATION_HOVER_CARD,
  NAV_CONVERSATION_STATUS_COUNTS,
  NAV_CONVERSATION_VIEW_ALL,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_SIDEBAR_AGENTS_ADD,
  NAV_SIDEBAR_AGENTS_COUNTS,
  NAV_SIDEBAR_AGENTS_DISPLAY,
  NAV_SIDEBAR_AGENTS_PINNED_CHIP,
  NAV_SIDEBAR_AGENTS_SECTION,
  NAV_SIDEBAR_HISTORY,
  NAV_SIDEBAR_SPACES,
  NAV_SIDEBAR_TERMINAL,
  NAV_SIDEBAR_USAGE,
  NAV_THEME,
  SIDEBAR_AGENTS_REGION,
  SIDEBAR_CONVERSATIONS_REGION,
  SIDEBAR_FOOTER_REGION,
  SIDEBAR_HEADER_REGION,
  projectSidebarAgents,
  projectSidebarConversations,
  projectSidebarFooter,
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

const defaultAgentsBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
  entries: [
    webEntry(NAV_SIDEBAR_AGENTS_SECTION, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_COUNTS, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_PINNED_CHIP, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_DISPLAY, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_ADD, "pinned"),
    webEntry(NAV_SIDEBAR_HISTORY, "pinned"),
    webEntry(NAV_SIDEBAR_TERMINAL, "pinned"),
  ],
};

const defaultFooterBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
  entries: [
    webEntry(NAV_SIDEBAR_SPACES, "pinned"),
    webEntry(NAV_SIDEBAR_USAGE, "pinned"),
  ],
};

function makeSnapshot(overrides: UIPlacementBucket[] = [], opts?: { includePhase7?: boolean }): PublicPlacements {
  const convBucket: UIPlacementBucket = opts?.includePhase7
    ? {
        ...defaultConvBucket,
        entries: [
          ...(defaultConvBucket.entries ?? []),
          webEntry(NAV_CONVERSATION_STATUS_COUNTS, "pinned"),
          webEntry(NAV_CONVERSATION_HOVER_CARD, "pinned"),
          webEntry(NAV_CONVERSATION_VIEW_ALL, "pinned"),
        ],
      }
    : defaultConvBucket;
  const baseline = opts?.includePhase7
    ? [defaultHeaderBucket, convBucket, defaultAgentsBucket, defaultFooterBucket]
    : [defaultHeaderBucket, defaultConvBucket];
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [
        defaultHeaderBucket,
        {
          ...defaultConvBucket,
          entries: [
            ...(defaultConvBucket.entries ?? []),
            webEntry(NAV_CONVERSATION_STATUS_COUNTS, "pinned"),
            webEntry(NAV_CONVERSATION_HOVER_CARD, "pinned"),
            webEntry(NAV_CONVERSATION_VIEW_ALL, "pinned"),
          ],
        },
        defaultAgentsBucket,
        defaultFooterBucket,
      ],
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

  it("falls back to pinned for unadopted Phase 7-0 entries and honors per-scope hidden overrides across all 12 controls", () => {
    // Unadopted pre-Phase-7 baseline (sidebar-conversations lacks the 3 new entries; sidebar-agents and sidebar-footer buckets absent).
    const prePhase7 = makeSnapshot();
    const convUnadopted = projectSidebarConversations(prePhase7, "regular", 5);
    expect(convUnadopted.showStatusCounts).toBe(true);
    expect(convUnadopted.showHoverCard).toBe(true);
    expect(convUnadopted.showViewAll).toBe(true);
    expect(projectSidebarAgents(prePhase7, "regular")).toEqual({
      showSection: true,
      showCounts: true,
      showPinnedChip: true,
      showDisplay: true,
      showAdd: true,
      showHistory: true,
      showTerminal: true,
    });
    expect(projectSidebarFooter(prePhase7, "regular")).toEqual({
      showSpaces: true,
      showUsage: true,
    });

    // Adopted snapshot with web:regular overrides hiding all 12 Phase 7-0 controls while web:compact stays pinned.
    const hiddenRegular = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_STATUS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_HOVER_CARD), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_VIEW_ALL), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_PINNED_CHIP), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_DISPLAY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_ADD), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_HISTORY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_TERMINAL), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_SPACES), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_USAGE), visibility: "hidden" },
          ],
        },
      ],
      { includePhase7: true },
    );

    const convReg = projectSidebarConversations(hiddenRegular, "regular", 5);
    expect(convReg.showStatusCounts).toBe(false);
    expect(convReg.showHoverCard).toBe(false);
    expect(convReg.showViewAll).toBe(false);
    expect(projectSidebarAgents(hiddenRegular, "regular")).toEqual({
      showSection: false,
      showCounts: false,
      showPinnedChip: false,
      showDisplay: false,
      showAdd: false,
      showHistory: false,
      showTerminal: false,
    });
    expect(projectSidebarFooter(hiddenRegular, "regular")).toEqual({
      showSpaces: false,
      showUsage: false,
    });

    // Compact scope remains unaffected (pinned).
    const convCompact = projectSidebarConversations(hiddenRegular, "compact", 5);
    expect(convCompact.showStatusCounts).toBe(true);
    expect(convCompact.showHoverCard).toBe(true);
    expect(convCompact.showViewAll).toBe(true);
    expect(projectSidebarAgents(hiddenRegular, "compact").showSection).toBe(true);
    expect(projectSidebarFooter(hiddenRegular, "compact")).toEqual({ showSpaces: true, showUsage: true });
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
    placementsState.features = [];
    placementsState.pins = undefined;
    placementsState.sessions = undefined;
    resetDirectionNames();
    setShellEntry(true);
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

  it("wires Phase 7-0 conversation-status-counts, conversation-view-all, conversation-hover-card, sidebar-agents, history, terminal, spaces, and usage runtime controls", async () => {
    placementsState.features = [HOME_FEATURE];
    setShellEntry(true);
    placementsState.assistant = {
      machine_id: "m1",
      main: "main-chat",
      leaders: ["leader-1"],
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        { machine_id: "m1", session_id: "leader-1", title: "Project Alpha", cwd: "/work", status: "idle", state: "idle", assistant: true },
        ...chats,
      ],
    };
    applyLeadersEvent([
      { id: "leader-1", name: "Project Alpha", counts: { working: 1, needs_you: 2, user_check: 3 }, running: true } as never,
    ]);
    placementsState.pins = {
      sessions: ["m1/agent-1"],
      spaces: [],
      directories: [],
    };
    placementsState.sessions = {
      m1: [
        { machine_id: "m1", session_id: "agent-1", title: "Worker 1", cwd: "/work", status: "needs_you", state: "needs_you", kind: "agent" },
      ],
    };

    // 1. Default / unadopted snapshot keeps status counts, View all chats, hover card, Agents section, pinned chip, options menu, add button, History, and Terminal visible.
    placementsState.value = makeSnapshot();
    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />
          <SidebarRowHoverHost />
        </>,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_STATUS_COUNTS}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)).not.toBeNull();
    expect(host.querySelector<HTMLElement>("[data-sidebar-root]")?.dataset.sidebarHoverCard).toBeUndefined();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_PINNED_CHIP}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_DISPLAY}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_ADD}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_HISTORY}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).not.toBeNull();
    // CollapseButton stays host-protected.
    expect(host.querySelector("[data-sidebar-collapse]")).not.toBeNull();

    // Folding Agents reveals the Agents header status counts (sidebar-agents-counts).
    const agentsFoldBtn = host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"] button[aria-expanded]`);
    expect(agentsFoldBtn).not.toBeNull();
    act(() => agentsFoldBtn!.click());
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_COUNTS}"]`)).not.toBeNull();

    // 2. Hiding status-counts, view-all, hover-card, agents counts/pinned-chip/display/add/history/terminal updates the live Sidebar DOM.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_STATUS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_VIEW_ALL), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_HOVER_CARD), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_PINNED_CHIP), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_DISPLAY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_ADD), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_HISTORY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_TERMINAL), visibility: "hidden" },
          ],
        },
      ],
      { includePhase7: true },
    );
    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />
          <SidebarRowHoverHost />
        </>,
      );
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_STATUS_COUNTS}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)).toBeNull();
    expect(host.querySelector<HTMLElement>("[data-sidebar-root]")?.dataset.sidebarHoverCard).toBe("off");
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_COUNTS}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_DISPLAY}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_ADD}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_HISTORY}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).toBeNull();
    // Unfold Agents and verify pinned chip stays hidden too.
    act(() => host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"] button[aria-expanded]`)?.click());
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_PINNED_CHIP}"]`)).toBeNull();

    // 3. Hiding sidebar-agents-section removes AgentsBlock while keeping independent History & Terminal visible when pinned.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "hidden" }],
        },
      ],
      { includePhase7: true },
    );
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_HISTORY}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).not.toBeNull();
    // Main chat, AssistantSwitcher, and CollapseButton stay host-protected.
    expect(host.querySelector('[data-ui-placement="core/navigation.switch-assistant"][data-ui-protected="true"]')).not.toBeNull();
    expect(host.querySelector("[data-main-chat-row]")).not.toBeNull();
    expect(host.querySelector("[data-sidebar-collapse]")).not.toBeNull();

    // 4. Hiding sidebar-agents-add removes the new-agent button in SidebarRail.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_ADD), visibility: "hidden" }],
        },
      ],
      { includePhase7: true },
    );
    act(() => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`button[aria-label="${t("sidebar.new_agent")}"]`)).toBeNull();

    // 5. UsageBars carries core/navigation.sidebar-usage placement marker.
    act(() => {
      root.render(
        <UsageBars
          accounts={[
            {
              id: "acc-1",
              provider: "codex",
              name: "Codex",
              source: "api",
              windows: [{ label: "7d", remaining_percent: 50, used_percent: 50, resets_at: new Date(Date.now() + 86_400_000).toISOString() }],
            } as never,
          ]}
        />,
      );
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_USAGE}"]`)).not.toBeNull();
  });
});
