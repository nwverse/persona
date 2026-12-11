// @vitest-environment jsdom
// Full runtime projection tests for core/conversation.header (#28869 Phase 3-a1):
// covers all 12 registered Web entries, default zero-surprise fallback (old Hub & frozen baseline),
// live visibility / order / limit edits under Option A (web:regular / web:compact),
// and host-protected safety paths (Interrupt, mobile sidebar/back, More entry).
import { act, useSyncExternalStore } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openAgentMore } from "../../test/agent-menu";
import { AGENT_ARCHIVES_FEATURE } from "../../lib/agent-archives";
import { ASSISTANT_ASIDE_FEATURE } from "../../lib/side-chat";
import type { Item, Session } from "../../lib/types";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  CONVERSATION_ARCHIVE,
  CONVERSATION_ASK_ON_SIDE,
  CONVERSATION_EXPORT,
  CONVERSATION_FILES,
  CONVERSATION_FIND,
  CONVERSATION_HEADER_REGION,
  CONVERSATION_KNOWLEDGE,
  CONVERSATION_LOCATE_IN_SIDEBAR,
  CONVERSATION_NEW_CHAT,
  CONVERSATION_RENAME,
  CONVERSATION_SESSION_OVERVIEW,
  CONVERSATION_SHARE,
  CONVERSATION_TASKS,
  type PlacementID,
} from "./conversation-header-placements";

const media = vi.hoisted(() => {
  const state = { phone: false, headerWidth: 0 };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    get matches() {
      return state.phone
        ? /max-width: (639|767|1023)px|hover: none|pointer: coarse/.test(query)
        : /pointer: *fine|hover: *hover/.test(query);
    },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return state;
});

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", loadingEarlier: false }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const managed = vi.hoisted(() => {
  type Snapshot = ReturnType<typeof import("../../lib/ui-placements-client").usePublicUIPlacements>;
  let current: Snapshot = undefined;
  const listeners = new Set<() => void>();
  return {
    get value() { return current; },
    set value(next: Snapshot) {
      current = next;
      listeners.forEach((fn) => fn());
    },
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
});
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => useSyncExternalStore(managed.subscribe, () => managed.value, () => managed.value),
}));

const { ChatView, Header } = await import("./ChatView");
const { chooseManager } = await import("../../lib/manager-choice");
const { applyCompleteSessions, reset, upsertSession } = await import("../../lib/store");
const { closePanel, getPanel } = await import("../../lib/panel");
const { clearSidebarLocate, getPendingSidebarLocate } = await import("../../lib/sidebar-api");
const { initI18n, t } = await import("../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const REGION = uIPlacementRegionID(CONVERSATION_HEADER_REGION);
const OWNER = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("carrier") };

const SERVER_GLOBAL_ENTRIES: readonly [PlacementID, UIPlacementVisibility][] = [
  [CONVERSATION_TASKS, "pinned"],
  [CONVERSATION_LOCATE_IN_SIDEBAR, "pinned"],
  [CONVERSATION_SESSION_OVERVIEW, "pinned"],
  [CONVERSATION_FILES, "pinned"],
  [CONVERSATION_NEW_CHAT, "pinned"],
  [CONVERSATION_SHARE, "more"],
  [CONVERSATION_FIND, "more"],
  [CONVERSATION_KNOWLEDGE, "more"],
  [CONVERSATION_ASK_ON_SIDE, "more"],
  [CONVERSATION_RENAME, "more"],
  [CONVERSATION_EXPORT, "more"],
  [CONVERSATION_ARCHIVE, "more"],
];

function makeServerRecommendationBaseline(): UIPlacementBucket[] {
  return [
    {
      scope: uIPlacementScope("global"),
      region_id: REGION,
      limit: 4,
      entries: SERVER_GLOBAL_ENTRIES.map(([id, visibility]): UIPlacementEntry => ({
        id: uIPlacementID(id),
        visibility,
        binding: { hosts: ["web"] },
      })),
    },
    {
      scope: uIPlacementScope("compact"),
      region_id: REGION,
      entries: [
        CONVERSATION_TASKS,
        CONVERSATION_LOCATE_IN_SIDEBAR,
        CONVERSATION_SESSION_OVERVIEW,
        CONVERSATION_FILES,
        CONVERSATION_NEW_CHAT,
      ].map((id): UIPlacementEntry => ({
        id: uIPlacementID(id),
        visibility: "more",
      })),
    },
  ];
}

function makeSnapshot(overrides: UIPlacementBucket[] = [], baseline: UIPlacementBucket[] = makeServerRecommendationBaseline()) {
  const recommendation = makeServerRecommendationBaseline();
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides,
    },
    recommendation: {
      digest: "rec-phase3-0",
      baseline: recommendation,
    },
  };
}

const agentSession: Session = {
  machine_id: "mac",
  session_id: "s1",
  manager: "assistant",
  title: "Runtime test agent",
  cwd: "/code/example",
  status: "idle",
  state: "idle",
  agent: "claude",
  capabilities: { read: true, send: true, rename: true, interrupt: true, close: true },
};

const assistantSession: Session = {
  machine_id: "hub",
  session_id: "c2",
  manager: "assistant",
  title: "Project planning",
  cwd: "",
  status: "idle",
  state: "idle",
  assistant: true,
  agent: "claude",
  capabilities: { read: true, send: true, rename: true },
};

const reply: Item = { id: "i1", seq: 1, role: "assistant", kind: "text", text: "Ready.", ts: "2026-12-11T00:00:00Z" };

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

const headerEl = () => host.querySelector("header")!;
const toolbarButtons = () => [...headerEl().querySelectorAll<HTMLButtonElement>("button")];
const toolbarButtonByLabel = (label: string) =>
  toolbarButtons().find((b) => b.getAttribute("aria-label") === label);
const menuRows = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')];
const openMoreMenu = async () => {
  const more = toolbarButtonByLabel(t("chat-chatview.more_actions"));
  expect(more, "More button should be reachable").toBeTruthy();
  act(() => more!.click());
  await flush();
  expect(menuRows().length).toBeGreaterThan(0);
};
const allMenuLabels = (includeAgentSubmenu = false) => {
  if (includeAgentSubmenu) {
    const moreItem = menuRows().find((r) => r.textContent?.includes(t("sidebar.more")));
    if (moreItem) openAgentMore();
  }
  return menuRows().map((row) => row.querySelector("span")?.textContent ?? row.textContent ?? "");
};

beforeEach(async () => {
  await initI18n("en");
  media.phone = false;
  media.headerWidth = 1024;
  managed.value = undefined;
  clearSidebarLocate();
  const offsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetWidth")!.get!;
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
    return this.tagName === "HEADER" ? media.headerWidth || (media.phone ? 390 : 1024) : offsetWidth.call(this);
  });
  localStorage.clear();
  Object.assign(transcript, { items: [reply], hasMore: false, loadingEarlier: false });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  act(() => closePanel());
  host.remove();
  clearSidebarLocate();
  reset();
  chooseManager(null);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("core/conversation.header full runtime projection (#28869 Phase 3-a1)", () => {
  it("preserves exact online defaults on old Hub (no placements) and pre-Phase-3 frozen baseline", async () => {
    applyCompleteSessions([agentSession], [], { features: [AGENT_ARCHIVES_FEATURE, ASSISTANT_ASIDE_FEATURE] });

    // 1. Old Hub: usePublicUIPlacements returns undefined -> bundled defaults stay 100% intact.
    managed.value = undefined;
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeTruthy();

    await openMoreMenu();
    const oldHubLabels = allMenuLabels(true);
    expect(oldHubLabels).toContain(t("chat-chatview.share"));
    expect(oldHubLabels).toContain(t("chat-chatview.search_menu"));
    expect(oldHubLabels).toContain(t("chat-chatview.rename"));
    expect(oldHubLabels).toContain(t("chat-chatview.export"));
    expect(oldHubLabels).toContain(t("agentmenus.archive"));

    // Close menu and remount with frozen pre-Phase-3 baseline (only tasks in layout.baseline).
    act(() => root.unmount());
    root = createRoot(host);
    const frozenBaseline: UIPlacementBucket[] = [
      {
        scope: uIPlacementScope("global"),
        region_id: REGION,
        entries: [{ id: uIPlacementID(CONVERSATION_TASKS), visibility: "pinned", binding: { hosts: ["web"] } }],
      },
      {
        scope: uIPlacementScope("compact"),
        region_id: REGION,
        entries: [{ id: uIPlacementID(CONVERSATION_TASKS), visibility: "more" }],
      },
    ];
    managed.value = makeSnapshot(
      [{ scope: uIPlacementScope("web:regular"), region_id: REGION, entries: [{ id: uIPlacementID(CONVERSATION_TASKS), visibility: "hidden" }] }],
      frozenBaseline,
    );
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    // Adopted tasks honors its override (hidden), while the 11 unadopted entries keep exact online defaults.
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeTruthy();
  });

  it("projects all 12 entries on desktop with limit enforcement, custom order, pin, overflow, and hide", async () => {
    applyCompleteSessions([agentSession], [], { features: [AGENT_ARCHIVES_FEATURE, ASSISTANT_ASIDE_FEATURE] });

    // Start with fresh Phase 3-0 server baseline (limit: 4; tasks, locate, overview, files pinned; rest in More).
    managed.value = makeSnapshot();
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    const initialLabels = toolbarButtons().map((b) => b.getAttribute("aria-label"));
    expect(initialLabels.slice(0, 4)).toEqual([
      t("sidepanel.conversation_tasks"),
      t("chat-chatview.locate_in_sidebar"),
      t("chat-chatview.session_overview"),
      t("chat-chatview.files"),
    ]);
    // Share defaults to "more" in server recommendation -> not in toolbar, present in More.
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeUndefined();

    // Live update while ChatView stays mounted (through memoized Header): pin Share, Find, Export;
    // reorder Export, Find, Share first; hide Rename and Archive; move Locate to More; set limit=3.
    act(() => {
      managed.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: REGION,
          limit: 3,
          order: [
            uIPlacementID(CONVERSATION_EXPORT),
            uIPlacementID(CONVERSATION_FIND),
            uIPlacementID(CONVERSATION_SHARE),
            uIPlacementID(CONVERSATION_SESSION_OVERVIEW),
            uIPlacementID(CONVERSATION_FILES),
            uIPlacementID(CONVERSATION_TASKS),
          ],
          entries: [
            { id: uIPlacementID(CONVERSATION_EXPORT), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_FIND), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_SHARE), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_RENAME), visibility: "hidden" },
            { id: uIPlacementID(CONVERSATION_ARCHIVE), visibility: "hidden" },
            { id: uIPlacementID(CONVERSATION_LOCATE_IN_SIDEBAR), visibility: "more" },
          ],
        },
      ]);
    });
    await flush();

    // Exact top 3 pinned entries in custom order appear in toolbar; remaining pinned entries spill to More.
    const editedLabels = toolbarButtons().map((b) => b.getAttribute("aria-label"));
    expect(editedLabels.slice(0, 3)).toEqual([
      t("chat-chatview.export"),
      t("chat-chatview.search_menu"),
      t("chat-chatview.share_button"),
    ]);
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeUndefined();

    await openMoreMenu();
    const overflowLabels = allMenuLabels(true);
    // Spilled pinned entries + explicit "more" entries are reachable in More; hidden entries are absent everywhere.
    expect(overflowLabels).toContain(t("chat-chatview.files"));
    expect(overflowLabels).toContain(t("sidepanel.conversation_tasks"));
    expect(overflowLabels).toContain(t("chat-chatview.session_overview"));
    expect(overflowLabels).toContain(t("chat-chatview.locate_in_sidebar"));
    expect(overflowLabels).not.toContain(t("chat-chatview.rename"));
    expect(overflowLabels).not.toContain(t("agentmenus.archive"));
    expect(overflowLabels).not.toContain(t("chat-chatview.export"));
    expect(overflowLabels).not.toContain(t("chat-chatview.search_menu"));
    expect(overflowLabels).not.toContain(t("chat-chatview.share"));

    // Clicking an overflowed entry (locate-in-sidebar) executes the real action.
    const locateRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.locate_in_sidebar")));
    expect(locateRow).toBeTruthy();
    act(() => locateRow!.click());
    expect(getPendingSidebarLocate()?.key).toBe("s:mac/s1");
  });

  it("controls Assistant-specific entries (new-chat, knowledge, ask-on-side, archive) and Option A scope isolation", async () => {
    applyCompleteSessions([assistantSession], [], { features: [AGENT_ARCHIVES_FEATURE, ASSISTANT_ASIDE_FEATURE] });
    upsertSession({ ...assistantSession, session_id: "c-main", title: "Persona" });

    // On web:regular, pin Knowledge, Ask on side, Archive, Rename; move New chat to More; limit=6.
    // On web:compact, pin ONLY Knowledge and hide Archive (verifies web:regular vs web:compact isolation).
    managed.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: REGION,
        limit: 6,
        entries: [
          { id: uIPlacementID(CONVERSATION_KNOWLEDGE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_ASK_ON_SIDE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_ARCHIVE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_RENAME), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_NEW_CHAT), visibility: "more" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: REGION,
        entries: [
          { id: uIPlacementID(CONVERSATION_KNOWLEDGE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_ARCHIVE), visibility: "hidden" },
        ],
      },
    ]);

    // 1. Desktop (1024px -> web:regular)
    media.phone = false;
    media.headerWidth = 1024;
    act(() => root.render(<ChatView mid="hub" sid="c2" assistant onToggleSidebar={() => {}} />));
    await flush();

    expect(toolbarButtonByLabel(t("assistant-assistantchat.knowledge"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.ask_on_side"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("conversation-menu.archive"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.rename"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.new_chat"))).toBeUndefined();

    await openMoreMenu();
    const regularMore = allMenuLabels(false);
    expect(regularMore).toContain(t("chat-chatview.new_chat"));
    expect(regularMore).not.toContain(t("assistant-assistantchat.knowledge"));
    expect(regularMore).not.toContain(t("chat-chatview.ask_on_side"));
    expect(regularMore).not.toContain(t("conversation-menu.archive"));
    expect(regularMore).not.toContain(t("chat-chatview.rename"));

    // 2. Phone (390px -> web:compact): only Knowledge is pinned; Archive is hidden; New chat is in More.
    act(() => root.unmount());
    root = createRoot(host);
    media.phone = true;
    media.headerWidth = 390;
    act(() => root.render(<ChatView mid="hub" sid="c2" assistant onToggleSidebar={() => {}} />));
    await flush();

    expect(toolbarButtonByLabel(t("assistant-assistantchat.knowledge"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.ask_on_side"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("conversation-menu.archive"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.rename"))).toBeUndefined();

    await openMoreMenu();
    const compactMore = allMenuLabels(false);
    expect(compactMore).toContain(t("chat-chatview.new_chat"));
    expect(compactMore).toContain(t("chat-chatview.ask_on_side"));
    expect(compactMore).toContain(t("chat-chatview.rename"));
    expect(compactMore).not.toContain(t("assistant-assistantchat.knowledge"));
    expect(compactMore).not.toContain(t("conversation-menu.archive"));
  });

  it("spills all pinned toolbar actions into More when limit is 0", async () => {
    applyCompleteSessions([agentSession], [], { features: [AGENT_ARCHIVES_FEATURE] });
    managed.value = makeSnapshot([
      { scope: uIPlacementScope("web:regular"), region_id: REGION, limit: 0 },
    ]);

    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeUndefined();

    await openMoreMenu();
    const moreLabels = allMenuLabels(true);
    expect(moreLabels).toContain(t("sidepanel.conversation_tasks"));
    expect(moreLabels).toContain(t("chat-chatview.locate_in_sidebar"));
    expect(moreLabels).toContain(t("chat-chatview.session_overview"));
    expect(moreLabels).toContain(t("chat-chatview.files"));

    // Clicking spilled Files row still opens the Files side panel.
    const filesRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.files")));
    expect(filesRow).toBeTruthy();
    act(() => filesRow!.click());
    expect(getPanel()).toMatchObject({ kind: "files", mid: "mac", sid: "s1" });
  });

  it("protects core safety paths (Interrupt, mobile sidebar/back, and More button) even when all 12 entries are hidden", async () => {
    const workingAgent: Session = { ...agentSession, status: "working", state: "working" };
    const onInterrupt = vi.fn();
    const onToggleSidebar = vi.fn();

    managed.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:compact"),
        region_id: REGION,
        limit: 0,
        entries: SERVER_GLOBAL_ENTRIES.map(([id]): UIPlacementEntry => ({
          id: uIPlacementID(id),
          visibility: "hidden",
        })),
      },
    ]);

    media.phone = true;
    media.headerWidth = 390;
    act(() => {
      root.render(
        <Header
          session={workingAgent}
          title={workingAgent.title!}
          machineName="Mac"
          siblings={[]}
          onInterrupt={onInterrupt}
          onToggleSidebar={onToggleSidebar}
          onSearch={() => {}}
          overview={{ id: "ov", open: false, toggle: () => {} }}
          placement={{ id: CONVERSATION_TASKS, checked: false, onSelect: () => {} }}
        />,
      );
    });
    await flush();

    // 1. Mobile sidebar / back control in start slot stays reachable.
    const sidebarBtn = headerEl().querySelector<HTMLButtonElement>("button");
    expect(sidebarBtn).toBeTruthy();
    act(() => sidebarBtn!.click());
    expect(onToggleSidebar).toHaveBeenCalledOnce();

    // 2. None of the 12 hidden optional actions appear in the toolbar.
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeUndefined();

    // 3. More button and Interrupt action stay reachable.
    await openMoreMenu();
    const labels = allMenuLabels(true);
    expect(labels).toContain(t("chat-chatview.interrupt"));
    expect(labels).not.toContain(t("chat-chatview.share"));
    expect(labels).not.toContain(t("chat-chatview.rename"));
    expect(labels).not.toContain(t("chat-chatview.export"));
    expect(labels).not.toContain(t("chat-chatview.search_menu"));

    const stopRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.interrupt")));
    expect(stopRow).toBeTruthy();
    act(() => stopRow!.click());
    expect(onInterrupt).toHaveBeenCalledOnce();
  });
});
