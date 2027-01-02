// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../../i18n";
import { loadPages } from "../../../../lib/lazy-page";
import type { PublicPlacements } from "../../../../lib/ui-placements-client";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../../../lib/ui-placements-projection";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket,
} from "../../../../lib/ui-placements-wire";
import { COMPOSER_ACTIONS_ENTRY_IDS } from "../../../chat/composer-actions-placements";
import {
  CONVERSATION_FILES, CONVERSATION_FIND, CONVERSATION_HEADER_REGION, CONVERSATION_LOCATE_IN_SIDEBAR,
CONVERSATION_SESSION_OVERVIEW, CONVERSATION_SHARE, CONVERSATION_TASKS,
  conversationHeaderPlacementBinding, projectConversationHeaderPlacements, resolveConversationHeaderPlacements,
  type PlacementID,
} from "../../../chat/conversation-header-placements";
import {
  NAV_CONVERSATION_CREATE as create, NAV_CONVERSATION_DISPLAY as display,
  NAV_CONVERSATION_DIRECTION_TODO_TREE as directionTree,
  NAV_CONVERSATION_PINNED_SECTION as pinned, NAV_CONVERSATION_TAG_GROUPS as tags,
  NAV_CONVERSATION_WAITING_SECTION as waiting, NAV_CONVERSATION_RECENT_SECTION as recent,
  SIDEBAR_CONVERSATIONS_REGION, projectSidebarConversations, sidebarConversationsPlacementBinding,
} from "../../../sidebar-placements";
import { InterfaceLayoutPreview } from "../../InterfaceLayoutPreview";
import { WORKBENCH_REGIONS, type WorkbenchScene } from "../../interface-layout-catalog";
import { Icon } from "../../../../ui/icons";
import { SidebarRowDisplayButton } from "../../../SidebarDisplayControls";
import { SectionAddView } from "../../../SectionAdd";
import { createWorkbenchProjection, withNavigationPreferences } from "../projection";
import { PreviewSidebar } from "./PreviewSidebar";
import { ChatScene } from "./scenes/ChatScene";
import { FilesScene } from "./scenes/FilesScene";
import { TerminalScene } from "./scenes/TerminalScene";
import {
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_COPY_TO,
  FILE_BROWSER_DELETE,
  FILE_BROWSER_DOWNLOAD,
  FILE_BROWSER_MOVE,
  FILE_BROWSER_OPEN,
  FILE_BROWSER_RENAME,
  FILE_BROWSER_TOOLBAR_REGION,
} from "../../../session/files/file-browser-toolbar-placements";
import {
  TERMINAL_ACTIONS_REGION,
  TERMINAL_CLOSE_TAB,
  TERMINAL_RENAME_TAB,
} from "../../../terminal/terminal-actions-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await initI18n("en");
  await loadPages();
}, 60_000);

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => {
    root.unmount();
  });
  host.remove();
  vi.restoreAllMocks();
});

function buildEmptyRegions() {
  const project = createWorkbenchProjection(undefined);
  const base = project(uIPlacementScope("web:regular"), "regular");
  return withNavigationPreferences(base, [], false).regionsById;
}

function renderChat(
  baseline: UIPlacementBucket[], overrides: UIPlacementBucket[], formFactor: UIPlacementFormFactor, width: number, showHidden = false,
  activeRegionId = CONVERSATION_HEADER_REGION,
) {
  const snapshot: PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("first"), baseline, overrides,
    },
    recommendation: { digest: "catalog", baseline },
  };
  const regions = createWorkbenchProjection(snapshot)(webUIPlacementScope(formFactor), formFactor);
  const regionsById = withNavigationPreferences(regions, [], false).regionsById;
  const onSelectItem = vi.fn();
  act(() => root.render(
    <ChatScene formFactor={formFactor} chatLogicalWidth={width} regionsById={regionsById}
      activeRegionId={activeRegionId} focusedItemId={null} showHidden={showHidden}
      onSelectZone={vi.fn()} onSelectItem={onSelectItem} />,
  ));
  return { snapshot, onSelectItem };
}

const RELEASED_HIDDEN = new Set([
  "core/navigation.conversation-row-machine", "core/navigation.conversation-create-direction", "core/navigation.conversation-status-counts",
  "core/navigation.conversation-row-direction-badge", "core/navigation.conversation-row-origin", directionTree,
]);

describe("sidebar conversation placement fidelity", () => {
  const all = Object.keys(sidebarConversationsPlacementBinding.entries);
  const region_id = uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION);
  const scope = webUIPlacementScope("regular");
  const bucket = (ids: string[]): UIPlacementBucket => ({
    region_id, scope: uIPlacementScope("global"),
    entries: ids.map((id) => ({ id: uIPlacementID(id), binding: { hosts: ["web"] }, visibility: "pinned" })),
  });

  it.each([
    { name: "old baseline", adopted: [display, create], order: [], sections: [pinned, tags, waiting, recent] },
    { name: "partial adoption", adopted: [display, create, waiting, recent],
      order: [recent, waiting, create, display], sections: [pinned, tags, recent, waiting] },
    { name: "Recent dragged before Pinned", adopted: [display, create, waiting, recent, pinned],
      order: [recent, create, pinned, display, waiting], sections: [recent, tags, pinned, waiting] },
    { name: "hidden entries", adopted: [display, create, waiting, recent], hidden: [create, recent],
      order: [recent, waiting, create, display], sections: [pinned, tags, waiting] },
    { name: "full baseline", adopted: all, order: [recent, create, waiting, display, tags, pinned],
      sections: [recent, waiting, tags, pinned] },
  ])("keeps the canvas and quick-edit rows in runtime order: $name", ({ adopted, order, sections, hidden = [] }) => {
    const snapshot: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("first"), baseline: [bucket(adopted)],
        overrides: [{ region_id, scope, order: order.map(uIPlacementID),
          entries: hidden.map((id) => ({ id: uIPlacementID(id), visibility: "hidden" })),
        }],
      },
      recommendation: { digest: "catalog", baseline: [bucket(all)] },
    };
    const regions = createWorkbenchProjection(snapshot)(scope, "regular");
    const { regionsById } = withNavigationPreferences(regions, [], false);
    const rows = regionsById.get(region_id)!.items;
    const runtime = projectSidebarConversations(snapshot, "regular");
    expect(runtime.showDirectionTodoTree).toBe(adopted.includes(directionTree));
    expect(runtime.actions).toEqual(hidden.length ? [display] : order.length ? [create, display] : [display, create]);
    expect(runtime.sectionOrder).toEqual(sections);
    expect(rows.filter(({ source }) => source === "adoptable").map(({ item }) => item.id))
      .toEqual(all.filter((id) => !adopted.includes(id)));
    // Unadopted entries released hidden
    // stay hidden per WEB_UI_PLACEMENTS_RELEASED even when the test recommendation lists them pinned.
    expect(rows.filter(({ visibility }) => visibility !== "hidden").map(({ item }) => item.id)).toEqual([
      "protected/sidebar.main-chat",
      ...runtime.actions,
      ...all.slice(2, 5).filter((id) => adopted.includes(id) || !RELEASED_HIDDEN.has(id)),
      ...runtime.sectionOrder,
      ...all.slice(9).filter((id) =>
        adopted.includes(id) ||
        !RELEASED_HIDDEN.has(id),
      ),
    ]);

    act(() => root.render(
      <PreviewSidebar assistantName="Persona" regionsById={regionsById}
        navArrangement={{ top: [], groups: [], more: [], ids: [], keys: [] }}
        activeRegionId={region_id} focusedItemId={null} showHidden={false}
        onSelectZone={vi.fn()} onSelectItem={vi.fn()} />,
    ));
    const orderedIds = new Set<string>([display, create, pinned, tags, waiting, recent]);
    const placements = host.querySelectorAll<HTMLElement>("[data-ui-placement]");
    expect(Array.from(placements, (node) => node.dataset.uiPlacement!).filter((id) => orderedIds.has(id)))
      .toEqual([...runtime.actions, ...runtime.sectionOrder]);
  });

  it("matches real SidebarRowDisplayButton and SectionAdd icons/appearance and mirrors SidebarDerived in three-column variant", () => {
    const convRegionCatalog = WORKBENCH_REGIONS.find((r) => r.id === SIDEBAR_CONVERSATIONS_REGION)!;
    expect(convRegionCatalog.items.find((i) => i.id === display)?.icon).toBe("chevron");
    expect(convRegionCatalog.items.find((i) => i.id === create)?.icon).toBe("plus");

    const refBox = document.createElement("div");
    const refRoot = createRoot(refBox);
    act(() => refRoot.render(
      <>
        <SidebarRowDisplayButton placementId={display} />
        <SectionAddView label={t("sidebar.new_chat")} placementId={create} />
        <Icon name="chevron" size={12} stroke={2} />
        <Icon name="plus" size={12} stroke={2} />
      </>,
    ));
    const realDisplaySvg = refBox.querySelector<SVGSVGElement>("[data-sidebar-row-display-btn] svg")!;
    const realCreateSvg = refBox.querySelector<SVGSVGElement>(`[data-ui-placement="${create}"] svg`)!;
    const expectedDisplaySvg = {
      markup: realDisplaySvg.innerHTML,
      width: realDisplaySvg.getAttribute("width"),
      height: realDisplaySvg.getAttribute("height"),
      strokeWidth: realDisplaySvg.getAttribute("stroke-width"),
    };
    const expectedCreateSvg = {
      markup: realCreateSvg.innerHTML,
      width: realCreateSvg.getAttribute("width"),
      height: realCreateSvg.getAttribute("height"),
      strokeWidth: realCreateSvg.getAttribute("stroke-width"),
    };
    act(() => refRoot.unmount());

    const regionsById = buildEmptyRegions();
    const onSelectItem = vi.fn();
    act(() => root.render(
      <PreviewSidebar
        assistantName="Persona"
        regionsById={regionsById}
        navArrangement={{ top: [], groups: [], more: [], ids: [], keys: [] }}
        activeRegionId={SIDEBAR_CONVERSATIONS_REGION}
        focusedItemId={display}
        showHidden={false}
        onSelectZone={vi.fn()}
        onSelectItem={onSelectItem}
      />,
    ));

    const previewDisplay = host.querySelector<HTMLElement>(`[data-ui-placement="${display}"]`)!;
    const previewCreate = host.querySelector<HTMLElement>(`[data-ui-placement="${create}"]`)!;
    const previewDisplayBtn = previewDisplay.querySelector<HTMLButtonElement>("button")!;
    const previewCreateBtn = previewCreate.querySelector<HTMLButtonElement>("button")!;
    expect(previewDisplay).not.toBeNull();
    expect(previewCreate).not.toBeNull();
    expect(previewDisplay.hasAttribute("data-sidebar-row-display-btn")).toBe(true);
    expect(previewDisplay.getAttribute("data-ui-focused")).toBe("true");
    expect(previewDisplayBtn.className).toContain("size-5");
    expect(previewDisplayBtn.className).toContain("rounded-chip");
    expect(previewDisplayBtn.className).toContain("border-line-strong");
    expect(previewDisplayBtn.className).toContain("bg-hover");
    expect(previewDisplayBtn.className).toContain("dark:bg-field");
    expect(previewCreateBtn.className).toContain("size-5");
    expect(previewCreateBtn.className).toContain("rounded-[5px]");

    // Direction child task row reuses real TreeBranch + todo checkbox icon + DirectionStateText (zero fake .uil-preview-dot).
    const directionTodoRow = host.querySelector<HTMLElement>('[data-ui-placement="core/navigation.conversation-direction-todos"][data-tree-branch-row]')!;
    expect(directionTodoRow).not.toBeNull();
    expect(directionTodoRow.querySelector('[data-task-state="planned"]')?.textContent).toBe("Not started");
    expect(host.querySelector(".uil-preview-dot")).toBeNull();

    const previewDisplaySvg = previewDisplay.querySelector("svg")!;
    const previewCreateSvg = previewCreate.querySelector("svg")!;
    expect({
      markup: previewDisplaySvg.innerHTML,
      width: previewDisplaySvg.getAttribute("width"),
      height: previewDisplaySvg.getAttribute("height"),
      strokeWidth: previewDisplaySvg.getAttribute("stroke-width"),
    }).toEqual(expectedDisplaySvg);
    expect({
      markup: previewCreateSvg.innerHTML,
      width: previewCreateSvg.getAttribute("width"),
      height: previewCreateSvg.getAttribute("height"),
      strokeWidth: previewCreateSvg.getAttribute("stroke-width"),
    }).toEqual(expectedCreateSvg);

    // Pure preview click selects the item without opening any runtime menu.
    act(() => previewDisplay.click());
    expect(onSelectItem).toHaveBeenCalledWith(SIDEBAR_CONVERSATIONS_REGION, display, previewDisplay);
    expect(document.body.querySelector('[role="menu"]')).toBeNull();
    act(() => previewCreate.click());
    expect(onSelectItem).toHaveBeenCalledWith(SIDEBAR_CONVERSATIONS_REGION, create, previewCreate);

    // Three-column variant mirrors SidebarDerived: main chat + right actions on one centered row, directly above 3-tab switcher.
    const threeColRegions = new Map(regionsById);
    threeColRegions.set(SIDEBAR_CONVERSATIONS_REGION, {
      ...regionsById.get(SIDEBAR_CONVERSATIONS_REGION)!,
      variant: "three-column",
    });
    onSelectItem.mockClear();
    act(() => root.render(
      <PreviewSidebar
        assistantName="Persona"
        regionsById={threeColRegions}
        navArrangement={{ top: [], groups: [], more: [], ids: [], keys: [] }}
        activeRegionId={SIDEBAR_CONVERSATIONS_REGION}
        focusedItemId={null}
        showHidden={false}
        onSelectZone={vi.fn()}
        onSelectItem={onSelectItem}
      />,
    ));

    const threeColHeader = host.querySelector<HTMLElement>('[data-preview-three-column-header="true"]')!;
    const threeColTabs = host.querySelector<HTMLElement>('[data-preview-three-column-tabs="true"]')!;
    expect(threeColHeader).not.toBeNull();
    expect(threeColHeader.className).toContain("items-center");
    expect(threeColHeader.querySelector('[data-ui-placement="protected/sidebar.main-chat"]')).not.toBeNull();
    expect(threeColHeader.querySelector(`[data-ui-placement="${display}"]`)).not.toBeNull();
    expect(threeColHeader.querySelector(`[data-ui-placement="${create}"]`)).not.toBeNull();
    expect(threeColHeader.nextElementSibling).toBe(threeColTabs);

    const threeColDisplay = threeColHeader.querySelector<HTMLButtonElement>(`[data-ui-placement="${display}"]`)!;
    act(() => threeColDisplay.click());
    expect(onSelectItem).toHaveBeenCalledWith(SIDEBAR_CONVERSATIONS_REGION, display, threeColDisplay);
  });
});

describe("chat placement fidelity", () => {
  it.each([
    ["regular", 996, 0], ["compact", 390, 1], ["regular", 552, 1], ["regular", 996, undefined],
  ] as const)("matches the live %s header at %ipx with limit %s", (factor, width, limit) => {
    const region_id = uIPlacementRegionID(CONVERSATION_HEADER_REGION);
    const ids = Object.keys(conversationHeaderPlacementBinding.entries) as PlacementID[];
    const entries: UIPlacementBucket["entries"] = ids.map((id) => ({
      id: uIPlacementID(id), binding: { hosts: ["web"] },
      visibility: id === CONVERSATION_SHARE ? "more" : id === CONVERSATION_FIND ? "hidden" : "pinned",
    }));
    const { snapshot } = renderChat([{ region_id, scope: uIPlacementScope("global"), entries }], [{
      region_id, scope: webUIPlacementScope(width < 640 ? "compact" : "regular"), limit,
      order: [CONVERSATION_FILES, CONVERSATION_TASKS].map(uIPlacementID),
    }], factor, width);
    const header = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    const offered = ids.filter((id) => factor === "regular" || id !== "core/conversation.locate-in-sidebar");
    const live = resolveConversationHeaderPlacements(width, offered.map((id) => ({ id, onSelect: vi.fn() })),
      projectConversationHeaderPlacements(snapshot.layout, snapshot.recommendation), factor);
    expect(header.dataset.headerExposedIds).toBe(live.toolbar.map((action) => action.key).join(","));
    expect(header.dataset.headerOverflowIds).toBe(live.overflow.map((action) => action.key).join(","));
    expect(header.querySelector('[data-ui-placement="protected/header.more"] button')).not.toBeNull();
    expect(header.querySelector(`[data-ui-placement="${CONVERSATION_TASKS}"]`) !== null).toBe(limit === undefined);
    expect(header.querySelector(`[data-ui-placement="${CONVERSATION_FILES}"]`) !== null).toBe(limit !== 0);
  });

  it.each(["regular", "compact"] as const)("routes reply More rows to their own editor on %s screens", async (factor) => {
    const region = "core/message.more";
    const moreBucket: UIPlacementBucket[] = [{
      region_id: uIPlacementRegionID(region), scope: uIPlacementScope("global"),
      entries: [
        { id: uIPlacementID("core/message.publish-review"), binding: { hosts: ["web"] }, visibility: "hidden" },
        { id: uIPlacementID("core/message.read-side-threads"), binding: { hosts: ["web"] }, visibility: "more" },
      ],
    }];

    // On default assistant reply, side-chat / user-only / long-only entries stay tucked in More, while model label + ReplyBar + timestamp render.
    renderChat(moreBucket, [], factor, factor === "regular" ? 996 : 390);
    expect(host.querySelector('[data-ui-placement="core/message.send-to-parent"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.edit"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.scroll-to-top"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.copy"]')).not.toBeNull();
    expect(host.querySelector('[data-reply-model]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/message.footer"] time')).not.toBeNull();

    // When inspecting core/message.more, side-chat pinned shortcuts surface inline on regular screens and stay in More on compact.
    const { onSelectItem } = renderChat(moreBucket, [], factor, factor === "regular" ? 996 : 390, false, region);
    const inline = host.querySelector('[data-ui-placement="core/message.send-to-parent"]');
    expect(Boolean(inline)).toBe(factor === "regular");
    const more = host.querySelector<HTMLButtonElement>(`[data-uil-slot="${region}"] button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    await act(async () => more.click());
    const rows = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(rows.some(row => row.textContent === t("settings-ui-layout.item_msg_publish_review"))).toBe(false);
    const read = rows.find(row => row.textContent === t("settings-ui-layout.item_msg_read_side_threads"))!;
    await act(async () => read.click());
    expect(onSelectItem).toHaveBeenCalledWith(region, "core/message.read-side-threads", more);
  });

  it("applies messageFooterRegion.limit to truncate exposed reply footer icons into the More menu", async () => {
    const footerRegion = uIPlacementRegionID("core/message.footer");
    const { onSelectItem } = renderChat([{
      region_id: footerRegion,
      scope: uIPlacementScope("global"),
      limit: 2,
      entries: [
        { id: uIPlacementID("core/message.copy"), binding: { hosts: ["web"] }, visibility: "pinned" },
        { id: uIPlacementID("core/message.fork"), binding: { hosts: ["web"] }, visibility: "pinned" },
        { id: uIPlacementID("core/message.quote"), binding: { hosts: ["web"] }, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-usage"), binding: { hosts: ["web"] }, visibility: "pinned" },
      ],
    }], [], "regular", 996);

    expect(host.querySelector('[data-ui-placement="core/message.copy"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.fork"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.quote"]')).toBeNull();
    const more = host.querySelector<HTMLButtonElement>('[data-uil-slot="core/message.more"] button')!;
    await act(async () => more.click());
    const quoteRow = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((el) =>
      el.textContent === t("settings-ui-layout.item_msg_quote"),
    )!;
    expect(quoteRow).not.toBeNull();
    await act(async () => quoteRow.click());
    expect(onSelectItem).toHaveBeenCalledWith("core/message.footer", "core/message.quote", more);
  });

  it("keeps bundled Share in More and hidden previews out of a zero-capacity toolbar", async () => {
    const { onSelectItem } = renderChat([{
      region_id: uIPlacementRegionID(CONVERSATION_HEADER_REGION), scope: uIPlacementScope("global"), limit: 0,
      entries: [
        { id: uIPlacementID(CONVERSATION_TASKS), visibility: "pinned", binding: { hosts: ["web"] } },
        { id: uIPlacementID(CONVERSATION_FILES), visibility: "hidden", binding: { hosts: ["web"] } },
      ],
    }], [], "regular", 996, true);
    const header = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    const exposedIds = header.dataset.headerExposedIds ? header.dataset.headerExposedIds.split(",") : [];
    const overflowIds = header.dataset.headerOverflowIds ? header.dataset.headerOverflowIds.split(",") : [];
    expect(exposedIds).toEqual([]);
    expect(exposedIds).not.toContain(CONVERSATION_SHARE);
    expect(exposedIds).not.toContain(CONVERSATION_FILES);
    const expectedOverflowOrder: PlacementID[] = [
      CONVERSATION_LOCATE_IN_SIDEBAR,
      CONVERSATION_SESSION_OVERVIEW,
      CONVERSATION_TASKS,
      CONVERSATION_SHARE,
      CONVERSATION_FIND,
      "core/conversation.knowledge",
      "core/conversation.ask-on-side",
      "core/conversation.rename",
      "core/conversation.export",
      "core/conversation.archive",
      "core/conversation.terminal",
      "core/conversation.compact",
      "core/conversation.new-segment",
      "core/conversation.clear",
      "core/conversation.new-main",
      "core/conversation.pin",
      "core/conversation.mute",
      "core/conversation.review-changes",
      "core/conversation.delete",
      "core/conversation.move-direction",
      "core/conversation.background-activity",
    ];
    expect(overflowIds).toEqual(expectedOverflowOrder);
    expect(header.querySelector(`[data-ui-placement="${CONVERSATION_FILES}"][data-ui-ghost]`)).not.toBeNull();
    const more = header.querySelector<HTMLButtonElement>('[data-ui-placement="protected/header.more"] button')!;
    await act(async () => more.click());
    const menuRows = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    const headerCatalogItems = WORKBENCH_REGIONS.find((r) => r.id === CONVERSATION_HEADER_REGION)!.items;
    // The menu groups its rows as the real header menu does: Compact, New topic, Clear and New main chat share one row.
    const inContextRow = new Set<string>(["compact", "new-segment", "clear", "new-main"].map((id) => `core/conversation.${id}`));
    const ownRows = expectedOverflowOrder.filter((id) => !inContextRow.has(id))
      .map((id) => t(headerCatalogItems.find((item) => item.id === id)!.titleKey));
    const labels = menuRows.map((row) => row.textContent);
    expect([...labels].sort()).toEqual([...ownRows, t("assistant-assistantchat.context_menu")].sort());
    expect(labels[0]).toBe(t("settings-ui-layout.item_header_share"));
    expect(labels.at(-1)).toBe(t("settings-ui-layout.item_header_delete"));
    await act(async () => menuRows[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(CONVERSATION_HEADER_REGION, CONVERSATION_SHARE, more);
  });

  it.each(["core/composer.model", "core/composer.permission-mode"])("offers %s only through + with all other actions hidden", async (control) => {
    const { onSelectItem } = renderChat([{
      region_id: uIPlacementRegionID("core/composer.actions"), scope: uIPlacementScope("global"),
      entries: COMPOSER_ACTIONS_ENTRY_IDS.map((id) => ({
        id: uIPlacementID(id), binding: { hosts: ["web"] }, visibility: id === control ? "more" : "hidden",
      })),
    }], [], "regular", 996);
    expect(host.querySelector(`[data-ui-placement="${control}"]`)).toBeNull();
    const plus = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/composer.open-attachments"] button')!;
    await act(async () => plus.click());
    const rows = document.querySelectorAll<HTMLElement>('[role="menuitem"]');
    expect(rows).toHaveLength(1);
    await act(async () => rows[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith("core/composer.actions", control, plus);
  });
});

describe("InterfaceLayoutPreview modular lazy scenes", () => {
  it("renders every lazy business scene cleanly and forwards zone/item selection without side effects", async () => {
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", fetchSpy);

    const regionsById = buildEmptyRegions();
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const navArrangement = { top: [], groups: [], more: [], ids: [], keys: [] };

    const renderScene = async (scene: WorkbenchScene, activeRegionId = "core/conversation.header") => {
      await act(async () => {
        root.render(
          <InterfaceLayoutPreview
            assistantName="Persona"
            formFactor="regular"
            scene={scene}
            regionsById={regionsById}
            navArrangement={navArrangement}
            activeRegionId={activeRegionId}
            focusedItemId={null}
            showHidden={false}
            onSelectZone={onSelectZone}
            onSelectItem={onSelectItem}
          />,
        );
      });
    };

    const sceneChecks: Array<{ scene: WorkbenchScene; testId: string; regionId?: string }> = [
      { scene: "chat", testId: "uil-preview-chat-header" },
      { scene: "files", testId: "uil-real-file-sidepanel" },
      { scene: "terminal", testId: "uil-preview-terminal" },
      { scene: "inbox", testId: "uil-preview-inbox" },
      { scene: "overview", testId: "uil-preview-overview" },
      { scene: "tasks", testId: "uil-preview-tasks" },
      { scene: "agents", testId: "uil-preview-agents", regionId: "core/agents.directory-actions" },
      { scene: "new_agent", testId: "uil-preview-new-agent", regionId: "core/agents.launch-bar" },
      { scene: "workspace_board", testId: "uil-preview-workspace-board", regionId: "core/agents.workspace-board-toolbar" },
      { scene: "messages", testId: "uil-preview-messages", regionId: "core/messages.workspace-toolbar" },
      { scene: "schedules", testId: "uil-preview-schedules", regionId: "core/schedules.automation-toolbar" },
      { scene: "devices", testId: "uil-preview-devices", regionId: "core/devices.actions" },
      { scene: "spaces", testId: "uil-preview-spaces", regionId: "core/projects.spaces-actions" },
      { scene: "web_preview", testId: "uil-preview-web-preview", regionId: "core/web-and-document-preview.toolbar" },
    ];

    for (const { scene, testId, regionId } of sceneChecks) {
      await renderScene(scene, regionId);
      expect(host.querySelector(`[data-testid="${testId}"]`)).not.toBeNull();
      if (regionId) {
        expect(host.querySelector(`[data-uil-slot="${regionId}"]`)).not.toBeNull();
      }
    }

    // Sidebar overlay only mounts on Chat scene when one of the 3 overlay regions is active.
    await renderScene("chat", "core/navigation.sidebar-hover-card");
    expect(host.querySelector('[data-testid="uil-preview-hover-card"]')).not.toBeNull();
    const hoverDetails = host.querySelector('[data-testid="uil-preview-hover-details"]')!;
    expect(hoverDetails).not.toBeNull();
    expect(hoverDetails.querySelectorAll(":scope > div").length).toBeGreaterThan(0);
    expect(hoverDetails.querySelector(":scope > button")).toBeNull();
    for (const row of hoverDetails.querySelectorAll(":scope > div")) {
      expect(row.querySelector(":scope > dt")).not.toBeNull();
      expect(row.querySelector(":scope > dd > button")).not.toBeNull();
    }
    await renderScene("inbox", "core/navigation.sidebar-hover-card");
    expect(host.querySelector('[data-testid="uil-preview-hover-card"]')).toBeNull();

    // Selecting a zone forwards regionId to parent callback.
    const inboxZone = host.querySelector<HTMLElement>('[data-uil-slot="core/inbox.list-toolbar"]')!;
    await act(async () => {
      inboxZone.click();
    });
    expect(onSelectZone).toHaveBeenCalledWith("core/inbox.list-toolbar", inboxZone);
    expect(fetchSpy).not.toHaveBeenCalled();

    // Chat preview defaults to classic single-column when uncustomized and renders 3-tab switcher in three-column variant.
    await renderScene("chat", SIDEBAR_CONVERSATIONS_REGION);
    expect(host.querySelector('[data-conv-variant="default"]')).not.toBeNull();
    expect(host.querySelector('[data-preview-three-column-tabs="true"]')).toBeNull();
    const threeColRegions = new Map(regionsById);
    threeColRegions.set(SIDEBAR_CONVERSATIONS_REGION, { ...regionsById.get(SIDEBAR_CONVERSATIONS_REGION)!, variant: "three-column" });
    await act(async () => {
      root.render(
        <InterfaceLayoutPreview
          assistantName="Persona"
          formFactor="regular"
          scene="chat"
          regionsById={threeColRegions}
          navArrangement={navArrangement}
          activeRegionId={SIDEBAR_CONVERSATIONS_REGION}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-conv-variant="three-column"] [data-preview-three-column-tabs="true"]')).not.toBeNull();
  });

  it("draws file row operations in the file row menu and keeps only copy-path in the browser More menu", async () => {
    const regionsById = buildEmptyRegions();
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const fileRowOnlyIds = [
      FILE_BROWSER_OPEN,
      FILE_BROWSER_DOWNLOAD,
      FILE_BROWSER_RENAME,
      FILE_BROWSER_MOVE,
      FILE_BROWSER_COPY_TO,
      FILE_BROWSER_DELETE,
    ];
    const fileRowIds = [
      FILE_BROWSER_OPEN,
      FILE_BROWSER_DOWNLOAD,
      FILE_BROWSER_RENAME,
      FILE_BROWSER_MOVE,
      FILE_BROWSER_COPY_TO,
      FILE_BROWSER_COPY_PATH,
      FILE_BROWSER_DELETE,
    ];
    const browserItems = WORKBENCH_REGIONS.find((r) => r.id === FILE_BROWSER_TOOLBAR_REGION)!.items;
    const expectedRowOnlyLabels = fileRowOnlyIds.map((id) => t(browserItems.find((item) => item.id === id)!.titleKey));
    const expectedRowLabels = fileRowIds.map((id) => t(browserItems.find((item) => item.id === id)!.titleKey));
    const copyPathLabel = t(browserItems.find((item) => item.id === FILE_BROWSER_COPY_PATH)!.titleKey);

    act(() => {
      root.render(
        <FilesScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={FILE_BROWSER_TOOLBAR_REGION}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    // None of the 7 row operations appear directly on the browser toolbar (even copy-path which defaults to pinned).
    const browserZone = host.querySelector<HTMLElement>(`[data-uil-slot="${FILE_BROWSER_TOOLBAR_REGION}"]`)!;
    for (const id of fileRowIds) {
      expect(browserZone.querySelector(`[data-ui-placement="${id}"]`)).toBeNull();
    }

    // Open the browser toolbar's More menu: the 6 row-only operations are absent, while copy-path is listed (FilesPanel.tsx).
    const toolbarMoreBtn = browserZone.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    expect(toolbarMoreBtn).not.toBeNull();
    await act(async () => toolbarMoreBtn.click());
    const toolbarMoreLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
    expect(toolbarMoreLabels.length).toBeGreaterThan(0);
    for (const label of expectedRowOnlyLabels) {
      expect(toolbarMoreLabels).not.toContain(label);
    }
    expect(toolbarMoreLabels).toContain(copyPathLabel);
    await act(async () => toolbarMoreBtn.click());

    // Open the active file row's own menu: all 7 file row operations appear and select their placement entry.
    const rowMenuBtn = host.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("files-ops.row_more", { name: "release-plan.md" })}"]`,
    )!;
    expect(rowMenuBtn).not.toBeNull();
    await act(async () => rowMenuBtn.click());
    const rowMenuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(rowMenuItems.map((el) => el.textContent)).toEqual(expectedRowLabels);
    await act(async () => rowMenuItems[2]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(FILE_BROWSER_TOOLBAR_REGION, FILE_BROWSER_RENAME, rowMenuBtn);

    // Hiding a row operation omits it from the row menu unless showHidden (X-Ray) is on.
    const withHiddenRename = new Map(regionsById);
    const region = withHiddenRename.get(FILE_BROWSER_TOOLBAR_REGION)!;
    withHiddenRename.set(FILE_BROWSER_TOOLBAR_REGION, {
      ...region,
      items: region.items.map((e) => (e.item.id === FILE_BROWSER_RENAME ? { ...e, visibility: "hidden" } : e)),
    });
    act(() => {
      root.render(
        <FilesScene
          formFactor="regular"
          regionsById={withHiddenRename}
          activeRegionId={FILE_BROWSER_TOOLBAR_REGION}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    const rowMenuBtn2 = host.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("files-ops.row_more", { name: "release-plan.md" })}"]`,
    )!;
    await act(async () => rowMenuBtn2.click());
    const filteredLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
    expect(filteredLabels).not.toContain(t("settings-ui-layout.item_file_rename"));
    await act(async () => rowMenuBtn2.click());
  });

  it("shows copy-path in both browser More and file row menus for pinned and more, omits it when hidden, and never spends toolbar limit", async () => {
    const baseRegions = buildEmptyRegions();
    const baseRegion = baseRegions.get(FILE_BROWSER_TOOLBAR_REGION)!;
    const copyPathLabel = t("settings-ui-layout.item_file_copy_path");
    const withCopyPath = (visibility: "pinned" | "more" | "hidden", limit = 1) => {
      const next = new Map(baseRegions);
      next.set(FILE_BROWSER_TOOLBAR_REGION, {
        ...baseRegion,
        limit,
        items: baseRegion.items.map((e) => (e.item.id === FILE_BROWSER_COPY_PATH ? { ...e, visibility } : e)),
      });
      return next;
    };

    for (const visibility of ["pinned", "more"] as const) {
      const onSelectItem = vi.fn();
      act(() => {
        root.render(
          <FilesScene
            formFactor="regular"
            regionsById={withCopyPath(visibility, 1)}
            activeRegionId={FILE_BROWSER_TOOLBAR_REGION}
            focusedItemId={null}
            showHidden={false}
            onSelectZone={vi.fn()}
            onSelectItem={onSelectItem}
          />,
        );
      });

      const browserZone = host.querySelector<HTMLElement>(`[data-uil-slot="${FILE_BROWSER_TOOLBAR_REGION}"]`)!;
      // Never rendered as an exposed toolbar button, and never consumes the 1-slot toolbar limit (upload stays exposed).
      expect(browserZone.querySelector(`[data-ui-placement="${FILE_BROWSER_COPY_PATH}"]`)).toBeNull();
      expect(browserZone.querySelector('[data-ui-placement="core/files.upload"]')).not.toBeNull();

      // Listed in browser toolbar More menu and forwards selection.
      const toolbarMoreBtn = browserZone.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
      await act(async () => toolbarMoreBtn.click());
      const toolbarMenuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
      const toolbarCopyPath = toolbarMenuItems.find((el) => el.textContent === copyPathLabel);
      expect(toolbarCopyPath).toBeTruthy();
      await act(async () => toolbarCopyPath!.click());
      expect(onSelectItem).toHaveBeenCalledWith(FILE_BROWSER_TOOLBAR_REGION, FILE_BROWSER_COPY_PATH, toolbarMoreBtn);

      // Also listed in the active file row's own menu.
      const rowMenuBtn = host.querySelector<HTMLButtonElement>(
        `button[aria-label="${t("files-ops.row_more", { name: "release-plan.md" })}"]`,
      )!;
      await act(async () => rowMenuBtn.click());
      const rowMenuLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
      expect(rowMenuLabels).toContain(copyPathLabel);
      await act(async () => rowMenuBtn.click());
    }

    // Hidden with showHidden=false: absent from toolbar, browser More menu, and file row menu.
    act(() => {
      root.render(
        <FilesScene
          formFactor="regular"
          regionsById={withCopyPath("hidden", 1)}
          activeRegionId={FILE_BROWSER_TOOLBAR_REGION}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={vi.fn()}
          onSelectItem={vi.fn()}
        />,
      );
    });
    const browserZoneHidden = host.querySelector<HTMLElement>(`[data-uil-slot="${FILE_BROWSER_TOOLBAR_REGION}"]`)!;
    expect(browserZoneHidden.querySelector(`[data-ui-placement="${FILE_BROWSER_COPY_PATH}"]`)).toBeNull();
    const toolbarMoreHidden = browserZoneHidden.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    await act(async () => toolbarMoreHidden.click());
    expect([...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent)).not.toContain(copyPathLabel);
    await act(async () => toolbarMoreHidden.click());
    const rowMenuHidden = host.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("files-ops.row_more", { name: "release-plan.md" })}"]`,
    )!;
    await act(async () => rowMenuHidden.click());
    expect([...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent)).not.toContain(copyPathLabel);
    await act(async () => rowMenuHidden.click());

    // Hidden with showHidden=true: follows showHidden in both menus without becoming an exposed toolbar button.
    act(() => {
      root.render(
        <FilesScene
          formFactor="regular"
          regionsById={withCopyPath("hidden", 1)}
          activeRegionId={FILE_BROWSER_TOOLBAR_REGION}
          focusedItemId={null}
          showHidden={true}
          onSelectZone={vi.fn()}
          onSelectItem={vi.fn()}
        />,
      );
    });
    const browserZoneXRay = host.querySelector<HTMLElement>(`[data-uil-slot="${FILE_BROWSER_TOOLBAR_REGION}"]`)!;
    expect(browserZoneXRay.querySelector(`[data-ui-placement="${FILE_BROWSER_COPY_PATH}"]`)).toBeNull();
    const toolbarMoreXRay = browserZoneXRay.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    await act(async () => toolbarMoreXRay.click());
    expect([...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent)).toContain(copyPathLabel);
    await act(async () => toolbarMoreXRay.click());
    const rowMenuXRay = host.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("files-ops.row_more", { name: "release-plan.md" })}"]`,
    )!;
    await act(async () => rowMenuXRay.click());
    expect([...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent)).toContain(copyPathLabel);
    await act(async () => rowMenuXRay.click());
  });

  it("draws terminal rename/close tab actions in the tab menu and not in the toolbar or its More menu", async () => {
    const regionsById = buildEmptyRegions();
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const termItems = WORKBENCH_REGIONS.find((r) => r.id === TERMINAL_ACTIONS_REGION)!.items;
    const renameLabel = t(termItems.find((item) => item.id === TERMINAL_RENAME_TAB)!.titleKey);
    const closeLabel = t(termItems.find((item) => item.id === TERMINAL_CLOSE_TAB)!.titleKey);

    act(() => {
      root.render(
        <TerminalScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={TERMINAL_ACTIONS_REGION}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    // Neither tab action appears directly on the toolbar.
    const termZone = host.querySelector<HTMLElement>(`[data-uil-slot="${TERMINAL_ACTIONS_REGION}"]`)!;
    expect(termZone.querySelector(`[data-ui-placement="${TERMINAL_RENAME_TAB}"]`)).toBeNull();
    expect(termZone.querySelector(`[data-ui-placement="${TERMINAL_CLOSE_TAB}"]`)).toBeNull();

    // Open the terminal toolbar's More menu: neither rename-tab nor close-tab should appear there.
    const toolbarMoreBtn = termZone.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    expect(toolbarMoreBtn).not.toBeNull();
    await act(async () => toolbarMoreBtn.click());
    const toolbarMoreLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
    expect(toolbarMoreLabels.length).toBeGreaterThan(0);
    expect(toolbarMoreLabels).not.toContain(renameLabel);
    expect(toolbarMoreLabels).not.toContain(closeLabel);
    await act(async () => toolbarMoreBtn.click());

    // Open the active terminal tab's own menu: both rename-tab and close-tab appear and forward selection.
    const tabMenuBtn = host.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("terminal-shellpage.tab_actions", { name: "zsh · workspace" })}"]`,
    )!;
    expect(tabMenuBtn).not.toBeNull();
    await act(async () => tabMenuBtn.click());
    const tabMenuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(tabMenuItems.map((el) => el.textContent)).toEqual([renameLabel, closeLabel]);
    await act(async () => tabMenuItems[1]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(TERMINAL_ACTIONS_REGION, TERMINAL_CLOSE_TAB, tabMenuBtn);
  });
});
