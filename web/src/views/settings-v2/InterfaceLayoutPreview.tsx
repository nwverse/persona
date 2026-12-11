// Side-effect-free 1:1 Persona visual preview canvas for InterfaceLayoutPage (#28869 Phase 2-a2).
// Mounts only pure presentational components (ChatHeaderActions, PhoneTabBarView, InboxBar, ModelPill,
// TurnUsageDetails, IconButton, Menu, Pill) and pure visual shells — never imports giant stateful containers
// (Sidebar, ChatView, Composer, ReplyBar, FileView), so opening the preview never fires network requests,
// writes drafts, reads real files, or starts timers. Header folding is driven strictly by pre-scale logicalWidth
// so 54% zoom and 100% zoom always produce identical visible buttons and overflow menus.
import { useState, type MouseEvent, type ReactNode } from "react";
import { t } from "../../i18n";
import type { BarChoice, BarEntry } from "../../lib/inbox-bar";
import type { TurnCost, UsageSummary } from "../../lib/turn-cost";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import { IconButton, Menu, Pill, SidebarFoldChevron, cx, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PhoneTabBarView } from "../PhoneTabBar";
import type { PageArrangement } from "../SidebarPageList";
import { pageIconStyle } from "../SidebarParts";
import { ChatHeaderActions } from "../chat/ChatHeaderActions";
import { CONVERSATION_TASKS, resolveChatHeaderPlacement } from "../chat/conversation-header-placements";
import { ModelPill } from "../chat/ModelPill";
import { TurnUsageDetails } from "../chat/TurnUsageDetails";
import { InboxBar } from "../inbox/InboxBar";
import type { WorkbenchScene } from "./interface-layout-catalog";
import type { ResolvedWorkbenchItem, ResolvedWorkbenchRegion } from "./interface-layout-model";

export const DESKTOP_BASE_W = 1280;
export const DESKTOP_BASE_H = 760;
export const PHONE_BASE_W = 390;
export const PHONE_BASE_H = 844;
const SIDEBAR_W = 284;
const RAIL_W = 58;
const FILE_SIDEPANEL_W = 444;

const SAMPLE_USAGE_SUMMARY: UsageSummary = {
  models: [
    {
      model: "claude-sonnet-4-5",
      in: 14200,
      out: 2150,
      cache_read: 48600,
      cache_write: 3200,
      cache_write_1h: 0,
    },
  ],
};

const SAMPLE_TURN_COST: TurnCost = {
  total: 0.042,
  models: [{ model: "claude-sonnet-4-5", cost: 0.042 }],
};

const SAMPLE_INBOX_ENTRIES: BarEntry[] = [
  { id: "action", count: 2, tone: "needs" },
  { id: "working", count: 3, tone: "neutral" },
  { id: "fyi", count: 5, tone: "neutral" },
  { id: "done", count: 0, tone: null },
  { id: "all", count: 10, tone: null },
];

export const navPagePlacementId = (pageKey: string) => `nav:${pageKey}`;
export const parseNavPagePlacementId = (itemId: string): string | null =>
  itemId.startsWith("nav:") ? itemId.slice(4) : null;

export interface InterfaceLayoutPreviewProps {
  assistantName: string;
  formFactor: UIPlacementFormFactor;
  scene: WorkbenchScene;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  navArrangement: PageArrangement;
  activeRegionId: string;
  focusedItemId: string | null;
  showHidden: boolean;
  /** Currently pinned assistant-private Saved Prompts for the composer shortcut strip preview (empty by default). */
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
  onSelectZone: (regionId: string, anchor: HTMLElement | null) => void;
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void;
}

function PreviewZone({
  regionId,
  activeRegionId,
  focusedItemId,
  className,
  onSelectZone,
  children,
}: {
  regionId: string;
  activeRegionId: string;
  focusedItemId: string | null;
  className?: string;
  /** Currently pinned assistant-private Saved Prompts for the composer shortcut strip preview (empty by default). */
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
  onSelectZone: (regionId: string, anchor: HTMLElement | null) => void;
  children: ReactNode;
}) {
  const isActive = activeRegionId === regionId;
  const hasFocus = isActive && focusedItemId !== null;
  return (
    <div
      className={cx("uil-governed-zone", className)}
      data-uil-slot={regionId}
      data-zone-active={isActive ? "true" : undefined}
      data-zone-highlighted={isActive ? "true" : undefined}
      data-zone-has-focus={hasFocus ? "true" : undefined}
      onClick={(e) => {
        if ((e.target as HTMLElement | null)?.closest("[data-ui-placement]")) return;
        e.stopPropagation();
        onSelectZone(regionId, e.currentTarget);
      }}
    >
      {children}
    </div>
  );
}

function visibleForBar(
  items: readonly ResolvedWorkbenchItem[],
  showHidden: boolean,
  limit?: number,
): { exposed: ResolvedWorkbenchItem[]; overflow: ResolvedWorkbenchItem[] } {
  const pinned: ResolvedWorkbenchItem[] = [];
  const more: ResolvedWorkbenchItem[] = [];
  for (const entry of items) {
    if (entry.item.id === "protected/header.more" || entry.item.id === "protected/header.back") continue;
    if (entry.visibility === "pinned") {
      pinned.push(entry);
    } else if (entry.visibility === "more") {
      more.push(entry);
    } else if (showHidden) {
      pinned.push(entry);
    }
  }
  const effectiveLimit = limit !== undefined && limit > 0 ? limit : undefined;
  const exposed = effectiveLimit !== undefined ? pinned.slice(0, effectiveLimit) : pinned;
  const spilled = effectiveLimit !== undefined ? pinned.slice(effectiveLimit) : [];
  return { exposed, overflow: [...spilled, ...more] };
}

function makeMenuItems(
  regionId: string,
  entries: readonly ResolvedWorkbenchItem[],
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void,
  triggerAnchor: HTMLElement | null,
): MenuItem[] {
  return entries.map((entry) => ({
    key: entry.item.id,
    label: t(entry.item.titleKey),
    icon: entry.item.icon,
    danger:
      entry.item.id === "core/conversation.archive" ||
      entry.item.id === "core/conversation.delete" ||
      entry.item.id === "core/message.rewind-code" ||
      entry.item.id === "core/message.delete" ||
      entry.item.id === "core/tasks.delete",
    onSelect: () => onSelectItem(regionId, entry.item.id, triggerAnchor),
  }));
}

export function InterfaceLayoutPreview({
  assistantName,
  formFactor,
  scene,
  regionsById,
  navArrangement,
  activeRegionId,
  focusedItemId,
  showHidden,
  pinnedSavedPrompts,
  onSelectZone,
  onSelectItem,
}: InterfaceLayoutPreviewProps) {
  const [inboxChoice, setInboxChoice] = useState<BarChoice>("action");
  const [moreNavOpen, setMoreNavOpen] = useState(false);
  const headerMoreMenu = useMenu();
  const replyMoreMenu = useMenu();
  const composerPlusMenu = useMenu();
  const fileBrowserMoreMenu = useMenu();
  const workspaceTabsMoreMenu = useMenu();
  const fileMoreMenu = useMenu();
  const inboxDetailMoreMenu = useMenu();
  const tasksDetailMoreMenu = useMenu();
  const terminalMoreMenu = useMenu();

  const sidebarHeaderRegion = regionsById.get("core/navigation.sidebar-header")!;
  const sidebarConvRegion = regionsById.get("core/navigation.sidebar-conversations")!;
  const sidebarHoverCardRegion = regionsById.get("core/navigation.sidebar-hover-card")!;
  const sidebarConvMenuRegion = regionsById.get("core/navigation.sidebar-conversation-menu")!;
  const sidebarAgentsRegion = regionsById.get("core/navigation.sidebar-agents")!;
  const sidebarFooterRegion = regionsById.get("core/navigation.sidebar-footer")!;
  const usagePopoverRegion = regionsById.get("core/usage.popover")!;
  const phoneTabsRegion = regionsById.get("core/navigation.mobile-tab-bar")!;
  const chatHeaderRegion = regionsById.get("core/conversation.header")!;
  const chatChromeRegion = regionsById.get("core/conversation.chrome")!;
  const chatTaskTrayRegion = regionsById.get("core/conversation.task-tray")!;
  const messageProcessBlocksRegion = regionsById.get("core/message.process-blocks")!;
  const messageFooterRegion = regionsById.get("core/message.footer")!;
  const selectionRegion = regionsById.get("core/message.selection-toolbar")!;
  const interactionRegion = regionsById.get("core/conversation.interactive-cards")!;
  const composerRegion = regionsById.get("core/composer.actions")!;
  const composerStatusBarRegion = regionsById.get("core/composer.status-bar")!;
  const overlayRegion = regionsById.get("core/conversation.overlay")!;
  const fileBrowserRegion = regionsById.get("core/files.browser-toolbar")!;
  const workspaceTabsRegion = regionsById.get("core/files.workspace-tabs")!;
  const overviewCardsRegion = regionsById.get("core/overview.cards-and-sections")!;
  const fileToolbarRegion = regionsById.get("core/files.preview-toolbar")!;
  const filePreviewRegion = regionsById.get("core/files.preview")!;
  const terminalRegion = regionsById.get("core/terminal.history-and-pane-actions")!;
  const inboxRegion = regionsById.get("core/inbox.list-toolbar")!;
  const inboxDetailRegion = regionsById.get("core/inbox.detail-toolbar")!;
  const overviewHeaderRegion = regionsById.get("core/overview.header")!;
  const tasksBoardRegion = regionsById.get("core/tasks.board-toolbar")!;
  const tasksDetailRegion = regionsById.get("core/tasks.detail-toolbar")!;
  const agentsDirRegion = regionsById.get("core/agents.directory-actions");
  const agentsRowMenuRegion = regionsById.get("core/agents.row-menu");
  const agentsWorktreeRegion = regionsById.get("core/agents.worktree-actions");
  const agentsHistoryRegion = regionsById.get("core/agents.history-actions");
  const agentsBoardRegion = regionsById.get("core/agents.workspace-board-toolbar");

  const sidebarAsRail = sidebarHeaderRegion.variant === "rail";
  const sidebarCompact = sidebarHeaderRegion.variant === "compact";
  const sidebarWidth = sidebarAsRail ? RAIL_W : SIDEBAR_W;

  // Logical width before CSS scale(): identical at 54% zoom and 100% zoom so header folding never drifts.
  const chatLogicalWidth =
    formFactor === "compact"
      ? PHONE_BASE_W
      : scene === "files"
        ? DESKTOP_BASE_W - sidebarWidth - FILE_SIDEPANEL_W
        : DESKTOP_BASE_W - sidebarWidth;

  const pickItem = (regionId: string, itemId: string) => (e: MouseEvent<HTMLElement>) => {
    e.preventDefault();
    e.stopPropagation();
    onSelectItem(regionId, itemId, e.currentTarget);
  };

  // Resolve the live migrated `core/conversation.tasks` entry through the exact production helper
  // `resolveChatHeaderPlacement` + `<ChatHeaderActions />` (#28913).
  const tasksEntry = chatHeaderRegion.items.find((entry) => entry.item.id === CONVERSATION_TASKS);
  const tasksVisibility: UIPlacementVisibility = tasksEntry?.visibility ?? (formFactor === "compact" ? "more" : "pinned");
  const tasksProjected = {
    compact: formFactor === "compact" ? tasksVisibility : ("more" as UIPlacementVisibility),
    regular: formFactor === "regular" ? tasksVisibility : ("pinned" as UIPlacementVisibility),
  };
  const resolvedTasks = resolveChatHeaderPlacement(
    chatLogicalWidth,
    tasksVisibility === "hidden" && !showHidden
      ? undefined
      : {
          id: CONVERSATION_TASKS,
          checked: focusedItemId === CONVERSATION_TASKS,
          onSelect: () => {
            const anchor = document.querySelector<HTMLElement>(`[data-ui-placement="${CONVERSATION_TASKS}"]`) ?? headerMoreMenu.anchor;
            onSelectItem("core/conversation.header", CONVERSATION_TASKS, anchor);
          },
        },
    tasksVisibility === "hidden" && showHidden
      ? { compact: "pinned", regular: "pinned" }
      : tasksProjected,
  );

  // Other header controls follow the same logical width threshold (< 640px folds secondary controls into ⋯).
  const otherHeaderItems = chatHeaderRegion.items.filter((entry) => entry.item.id !== CONVERSATION_TASKS);
  const headerSplit = visibleForBar(
    otherHeaderItems,
    showHidden,
    chatHeaderRegion.limit !== undefined && chatHeaderRegion.limit > 0
      ? Math.max(0, chatHeaderRegion.limit - (resolvedTasks.toolbar ? 1 : 0))
      : chatHeaderRegion.limit === 0
        ? 0
        : undefined,
  );
  const compactHeader = resolvedTasks.compact;
  const exposedOtherHeader = compactHeader ? [] : headerSplit.exposed;
  const overflowOtherHeader = compactHeader ? [...headerSplit.exposed, ...headerSplit.overflow] : headerSplit.overflow;

  const headerOverflowMenuItems: MenuItem[] = [
    ...resolvedTasks.overflow.map((action) => ({
      key: action.key,
      label: action.label,
      icon: action.icon,
      checked: action.checked,
      onSelect: () => onSelectItem("core/conversation.header", action.key, headerMoreMenu.anchor),
    })),
    ...makeMenuItems("core/conversation.header", overflowOtherHeader, onSelectItem, headerMoreMenu.anchor),
  ];

  const exposedHeaderIds = [
    ...(resolvedTasks.toolbar ? [resolvedTasks.toolbar.key] : []),
    ...exposedOtherHeader.map((e) => e.item.id),
  ];
  const overflowHeaderIds = headerOverflowMenuItems.map((m) => m.key);

  const sidebarHeaderButtons = sidebarHeaderRegion.items.filter(
    (entry) =>
      entry.item.id !== "core/navigation.switch-assistant" &&
      entry.item.id !== "protected/sidebar.collapse" &&
      (entry.visibility !== "hidden" || showHidden),
  );
  const sidebarCollapseEntry = sidebarHeaderRegion.items.find((entry) => entry.item.id === "protected/sidebar.collapse");

  const entryOf = (region: ResolvedWorkbenchRegion, id: string) =>
    region.items.find((entry) => entry.item.id === id);
  const isEntryShown = (entry: ResolvedWorkbenchItem | undefined) =>
    Boolean(entry && (entry.visibility !== "hidden" || showHidden));

  const convActionButtons = sidebarConvRegion.items.filter(
    (e) =>
      (e.item.id === "core/navigation.conversation-display" ||
        e.item.id === "core/navigation.conversation-create") &&
      (e.visibility !== "hidden" || showHidden),
  );
  const convStatusCountsEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-status-counts");
  const convHoverCardEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-hover-card");
  const convViewAllEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-view-all");
  const convDirectionTodosEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-direction-todos");
  const convDirectionDetailsEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-direction-details");
  const convRowTodoTagEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-todo-tag");
  const convRowMachineEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-machine");
  const convRowOriginEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-origin");
  const convRowTimestampEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-timestamp");
  const convRowSecondaryHintsEntry = entryOf(sidebarConvRegion, "core/navigation.conversation-row-secondary-hints");
  const convSectionEntries = sidebarConvRegion.items.filter((e) =>
    e.item.id === "core/navigation.conversation-pinned-section" ||
    e.item.id === "core/navigation.conversation-tag-groups" ||
    e.item.id === "core/navigation.conversation-waiting-section" ||
    e.item.id === "core/navigation.conversation-recent-section",
  );

  const agentsSectionEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-section");
  const agentsCountsEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-counts");
  const agentsPinnedChipEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-pinned-chip");
  const agentsDisplayEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-display");
  const agentsAddEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-agents-add");
  const sidebarHistoryEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-history");
  const sidebarTerminalEntry = entryOf(sidebarAgentsRegion, "core/navigation.sidebar-terminal");

  const sidebarSpacesEntry = entryOf(sidebarFooterRegion, "core/navigation.sidebar-spaces");
  const sidebarUsageEntry = entryOf(sidebarFooterRegion, "core/navigation.sidebar-usage");

  const sampleRecentChats = [
    { id: "c1", title: t("settings-ui-layout.sample_header_title"), time: "2m", active: true },
    { id: "c2", title: t("settings-ui-layout.sample_recent_chat_2"), time: "18m", active: false },
    { id: "c3", title: t("settings-ui-layout.sample_recent_chat_3"), time: "1h", active: false },
    { id: "c4", title: t("settings-ui-layout.sample_recent_chat_4"), time: "3h", active: false },
    { id: "c5", title: t("settings-ui-layout.sample_recent_chat_5"), time: "1d", active: false },
  ];
  const convLimit = sidebarConvRegion.limit ?? 5;
  const shownChats = convLimit > 0 ? sampleRecentChats.slice(0, convLimit) : sampleRecentChats;

  // ── Pure Sidebar / Rail Preview ────────────────────────
  const sidebarPreview = sidebarAsRail ? (
    <div className="uil-real-sidebar-col" data-rail="true" data-testid="uil-preview-rail">
      <PreviewZone
        regionId="core/navigation.sidebar-header"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="flex h-full flex-col items-center gap-2 py-3"
      >
        {sidebarCollapseEntry && (
          <div
            data-ui-placement="protected/sidebar.collapse"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "protected/sidebar.collapse" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-header", "protected/sidebar.collapse")}
          >
            <IconButton icon="sidebar" label={t("sidebar.expand")} onClick={() => {}} />
          </div>
        )}
        <button
          type="button"
          className="uil-preview-avatar"
          data-ui-placement="core/navigation.switch-assistant"
          data-ui-protected="true"
          data-ui-focused={focusedItemId === "core/navigation.switch-assistant" ? "true" : undefined}
          onClick={pickItem("core/navigation.sidebar-header", "core/navigation.switch-assistant")}
        >
          {assistantName.slice(0, 1).toUpperCase()}
        </button>
        {sidebarHeaderButtons.map((entry) => (
          <div
            key={entry.item.id}
            data-ui-placement={entry.item.id}
            data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
            data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
          >
            <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
          </div>
        ))}
        <span className="my-1 h-px w-6 bg-line" aria-hidden="true" />
        {navArrangement.top.slice(0, 4).map((page) => {
          const itemId = navPagePlacementId(page.k);
          return (
            <div
              key={page.k}
              data-ui-placement={itemId}
              data-ui-focused={focusedItemId === itemId ? "true" : undefined}
              onClick={pickItem("core/navigation.sidebar-pages", itemId)}
            >
              <IconButton icon={page.icon} label={page.label} onClick={() => {}} />
            </div>
          );
        })}
        {isEntryShown(agentsAddEntry) && (
          <div
            className="mt-auto"
            data-ui-placement="core/navigation.sidebar-agents-add"
            data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-add" ? "true" : undefined}
            data-ui-ghost={showHidden && agentsAddEntry?.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-add")}
          >
            <IconButton icon="plus" label={t("sidebar.new_agent")} onClick={() => {}} />
          </div>
        )}
      </PreviewZone>
    </div>
  ) : (
    <div className="uil-real-sidebar-col" data-testid="uil-preview-sidebar">
      <div className={cx("flex h-full min-h-0 flex-col px-2.5 pt-2.5 pb-2", sidebarCompact && "gap-0.5")}>
        {/* Sidebar Header */}
        <PreviewZone
          regionId="core/navigation.sidebar-header"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="mb-1.5 flex shrink-0 items-center justify-between gap-1 px-1 py-0.5"
        >
          <button
            type="button"
            className="flex min-w-0 items-center gap-2 rounded-row px-1.5 py-1 text-left hover:bg-hover"
            data-ui-placement="core/navigation.switch-assistant"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "core/navigation.switch-assistant" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-header", "core/navigation.switch-assistant")}
          >
            <span className="uil-preview-avatar">{assistantName.slice(0, 1).toUpperCase()}</span>
            <span className="truncate text-meta font-semibold text-ink">{assistantName}</span>
            <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
          </button>
          <div className="flex shrink-0 items-center gap-0.5">
            {sidebarHeaderButtons.map((entry) => (
              <div
                key={entry.item.id}
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-header", entry.item.id)}
              >
                <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={14} onClick={() => {}} />
              </div>
            ))}
            {sidebarCollapseEntry && (
              <div
                data-ui-placement="protected/sidebar.collapse"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/sidebar.collapse" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-header", "protected/sidebar.collapse")}
              >
                <IconButton icon="sidebar" label={t("sidebar.collapse")} size={26} iconSize={14} onClick={() => {}} />
              </div>
            )}
          </div>
        </PreviewZone>

        <div className="uil-preview-sidebar-scroll">
          {/* Sidebar Grouped Navigation (1:1 live from sidebar-pages.ts + SidebarParts pure store state) */}
          <PreviewZone
            regionId="core/navigation.sidebar-pages"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5 flex flex-col gap-px"
          >
            {navArrangement.top.map((page) => {
              const itemId = navPagePlacementId(page.k);
              return (
                <button
                  key={page.k}
                  type="button"
                  className="uil-preview-nav-row"
                  data-ui-placement={itemId}
                  data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                  onClick={pickItem("core/navigation.sidebar-pages", itemId)}
                >
                  <span className="inline-flex shrink-0 text-ink-3" style={pageIconStyle(page.color, false)}>
                    <Icon name={page.icon} size={14} />
                  </span>
                  <span className="min-w-0 flex-1 truncate">{page.label}</span>
                </button>
              );
            })}
            {navArrangement.groups.map((grp) => (
              <div key={grp.id} className="mt-0.5 flex flex-col gap-px" data-preview-nav-group={grp.id}>
                <div className="flex items-center gap-1.5 px-2 py-0.5 text-submeta font-medium text-ink-3">
                  <SidebarFoldChevron open size={10} stroke={2.2} />
                  <span className="truncate">{grp.title || grp.id}</span>
                </div>
                <div className="flex flex-col gap-px pl-3">
                  {grp.pages.map((page) => {
                    const itemId = navPagePlacementId(page.k);
                    return (
                      <button
                        key={page.k}
                        type="button"
                        className="uil-preview-nav-row"
                        data-ui-placement={itemId}
                        data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                        onClick={pickItem("core/navigation.sidebar-pages", itemId)}
                      >
                        <span className="inline-flex shrink-0 text-ink-3" style={pageIconStyle(page.color, false)}>
                          <Icon name={page.icon} size={14} />
                        </span>
                        <span className="min-w-0 flex-1 truncate">{page.label}</span>
                      </button>
                    );
                  })}
                </div>
              </div>
            ))}
            {navArrangement.more.length > 0 && (
              <div className="mt-0.5 flex flex-col gap-px">
                <button
                  type="button"
                  data-preview-more-toggle="true"
                  className="flex items-center gap-1.5 rounded-row px-2 py-0.5 text-left text-submeta font-medium text-ink-3 hover:bg-hover"
                  onClick={(e) => {
                    e.stopPropagation();
                    setMoreNavOpen((v) => !v);
                  }}
                >
                  <SidebarFoldChevron open={moreNavOpen} size={10} stroke={2.2} />
                  <span>{t("settings-ui-layout.nav_group_more")}</span>
                  <span className="ml-auto tabular-nums">{navArrangement.more.length}</span>
                </button>
                {moreNavOpen && (
                  <div className="flex flex-col gap-px pl-3">
                    {navArrangement.more.map((page) => {
                      const itemId = navPagePlacementId(page.k);
                      return (
                        <button
                          key={page.k}
                          type="button"
                          className="uil-preview-nav-row"
                          data-ui-placement={itemId}
                          data-ui-focused={focusedItemId === itemId ? "true" : undefined}
                          onClick={pickItem("core/navigation.sidebar-pages", itemId)}
                        >
                          <span className="inline-flex shrink-0 text-ink-3" style={pageIconStyle(page.color, false)}>
                            <Icon name={page.icon} size={14} />
                          </span>
                          <span className="min-w-0 flex-1 truncate">{page.label}</span>
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>
            )}
          </PreviewZone>

          {/* Sidebar Conversation List */}
          <PreviewZone
            regionId="core/navigation.sidebar-conversations"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1 flex flex-col gap-1 border-t border-line pt-2"
          >
            <div className="flex items-center justify-between gap-1 px-2">
              <span className="truncate text-meta font-semibold text-ink">{t("sidebar.persona_chats")}</span>
              <div className="flex shrink-0 items-center gap-0.5">
                {isEntryShown(convStatusCountsEntry) && (
                  <button
                    type="button"
                    className="uil-preview-status-counts"
                    data-ui-placement="core/navigation.conversation-status-counts"
                    data-ui-focused={focusedItemId === "core/navigation.conversation-status-counts" ? "true" : undefined}
                    data-ui-ghost={showHidden && convStatusCountsEntry?.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-status-counts")}
                  >
                    {t("settings-ui-layout.sample_sidebar_conv_status")}
                  </button>
                )}
                {convActionButtons.map((entry) => (
                  <div
                    key={entry.item.id}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", entry.item.id)}
                  >
                    <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={22} iconSize={12} onClick={() => {}} />
                  </div>
                ))}
              </div>
            </div>

            <button
              type="button"
              className="uil-preview-nav-row uil-preview-nav-row-active"
              data-ui-placement="protected/sidebar.main-chat"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/sidebar.main-chat" ? "true" : undefined}
              onClick={pickItem("core/navigation.sidebar-conversations", "protected/sidebar.main-chat")}
            >
              <Icon name="home" size={14} className="shrink-0 text-ink" />
              <span className="min-w-0 flex-1 truncate font-medium text-ink">{t("settings-ui-layout.item_sidebar_main_chat")}</span>
            </button>

            {/* Ordered conversation subsections: Pinned, Tag Groups, Waiting, Recent */}
            {convSectionEntries.map((sectionEntry) => {
              if (!isEntryShown(sectionEntry)) return null;
              const isSectionGhost = showHidden && sectionEntry.visibility === "hidden";

              if (sectionEntry.item.id === "core/navigation.conversation-pinned-section") {
                return (
                  <div
                    key={sectionEntry.item.id}
                    className="flex flex-col gap-px pl-1.5"
                    data-ui-placement={sectionEntry.item.id}
                    data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                    data-ui-ghost={isSectionGhost ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                  >
                    <div className="flex items-center gap-1 px-1.5 py-0.5 text-submeta font-semibold text-ink-3">
                      <span className="truncate">{t("sidebar.pinned_section")}</span>
                    </div>
                    <div className="flex items-center justify-between gap-1 rounded-row px-1.5 py-1 text-label text-ink-2">
                      {isEntryShown(convDirectionTodosEntry) && (
                        <button
                          type="button"
                          className="uil-preview-micro-icon"
                          data-ui-placement="core/navigation.conversation-direction-todos"
                          data-ui-focused={focusedItemId === "core/navigation.conversation-direction-todos" ? "true" : undefined}
                          data-ui-ghost={showHidden && convDirectionTodosEntry?.visibility === "hidden" ? "true" : undefined}
                          aria-label={t("settings-ui-layout.item_sidebar_conv_direction_todos")}
                          onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-direction-todos")}
                        >
                          <SidebarFoldChevron open size={8} stroke={2.4} />
                        </button>
                      )}
                      <span className="uil-preview-dot uil-preview-dot-working" aria-hidden="true" />
                      <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_pinned_chat")}</span>
                      {isEntryShown(convRowSecondaryHintsEntry) && (
                        <button
                          type="button"
                          className="uil-preview-inline-chip text-status-needs-ink"
                          data-ui-placement="core/navigation.conversation-row-secondary-hints"
                          data-ui-focused={focusedItemId === "core/navigation.conversation-row-secondary-hints" ? "true" : undefined}
                          data-ui-ghost={showHidden && convRowSecondaryHintsEntry?.visibility === "hidden" ? "true" : undefined}
                          onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-secondary-hints")}
                        >
                          {t("settings-ui-layout.sample_pinned_hint")}
                        </button>
                      )}
                    </div>
                    {isEntryShown(convDirectionTodosEntry) && (
                      <div
                        className="ml-3.5 flex flex-col gap-px border-l border-line pl-2"
                        data-ui-ghost={showHidden && convDirectionTodosEntry?.visibility === "hidden" ? "true" : undefined}
                      >
                        <button
                          type="button"
                          className="uil-preview-subrow"
                          data-ui-placement="core/navigation.conversation-direction-todos"
                          data-ui-focused={focusedItemId === "core/navigation.conversation-direction-todos" ? "true" : undefined}
                          onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-direction-todos")}
                        >
                          <span className="uil-preview-dot uil-preview-dot-needs" aria-hidden="true" />
                          <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_direction_todo")}</span>
                        </button>
                        {isEntryShown(convDirectionDetailsEntry) && (
                          <button
                            type="button"
                            className="uil-preview-view-all py-0.5 pl-1"
                            data-ui-placement="core/navigation.conversation-direction-details"
                            data-ui-focused={focusedItemId === "core/navigation.conversation-direction-details" ? "true" : undefined}
                            data-ui-ghost={showHidden && convDirectionDetailsEntry?.visibility === "hidden" ? "true" : undefined}
                            onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-direction-details")}
                          >
                            <span className="truncate">{t("external-sources.direction_details")}</span>
                            <Icon name="chevronRight" size={9} stroke={2.2} className="shrink-0" />
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                );
              }

              if (sectionEntry.item.id === "core/navigation.conversation-tag-groups") {
                return (
                  <div
                    key={sectionEntry.item.id}
                    className="flex flex-col gap-px pl-1.5"
                    data-ui-placement={sectionEntry.item.id}
                    data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                    data-ui-ghost={isSectionGhost ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                  >
                    <div className="flex items-center gap-1 px-1.5 py-0.5">
                      <span className="uil-preview-tag-pill">
                        <span>{t("settings-ui-layout.sample_tag_group_name")}</span>
                        <SidebarFoldChevron open size={8} stroke={2.2} />
                      </span>
                    </div>
                    <div className="ml-2 flex items-center gap-1.5 border-l-2 border-accent pl-2 py-0.5 text-label text-ink-2">
                      <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_tag_group_chat")}</span>
                    </div>
                  </div>
                );
              }

              if (sectionEntry.item.id === "core/navigation.conversation-waiting-section") {
                return (
                  <div
                    key={sectionEntry.item.id}
                    className="flex flex-col gap-px pl-1.5"
                    data-ui-placement={sectionEntry.item.id}
                    data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                    data-ui-ghost={isSectionGhost ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                  >
                    <div className="flex items-center gap-1 px-1.5 py-0.5 text-submeta font-semibold text-ink-3">
                      <span className="truncate">{t("sidebar.waiting_chats")}</span>
                    </div>
                    <div className="flex items-center gap-1.5 rounded-row px-2 py-0.5 text-label text-ink-2">
                      <span className="uil-preview-dot uil-preview-dot-needs" aria-hidden="true" />
                      <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_waiting_chat")}</span>
                    </div>
                  </div>
                );
              }

              if (sectionEntry.item.id === "core/navigation.conversation-recent-section") {
                return (
                  <div
                    key={sectionEntry.item.id}
                    className="flex flex-col gap-px pl-1.5"
                    data-ui-placement={sectionEntry.item.id}
                    data-ui-focused={focusedItemId === sectionEntry.item.id ? "true" : undefined}
                    data-ui-ghost={isSectionGhost ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-conversations", sectionEntry.item.id)}
                  >
                    <div className="flex items-center justify-between gap-1 px-1.5 py-0.5">
                      <span className="flex min-w-0 items-center gap-1 text-submeta font-semibold text-ink-3">
                        <span className="truncate">{t("sidebar.recent_chats")}</span>
                        <SidebarFoldChevron open size={9} stroke={2.2} />
                      </span>
                      <div className="flex shrink-0 items-center gap-0.5">
                        {isEntryShown(convHoverCardEntry) && (
                          <button
                            type="button"
                            className="uil-preview-hover-chip"
                            data-ui-placement="core/navigation.conversation-hover-card"
                            data-ui-focused={focusedItemId === "core/navigation.conversation-hover-card" ? "true" : undefined}
                            data-ui-ghost={showHidden && convHoverCardEntry?.visibility === "hidden" ? "true" : undefined}
                            title={t("settings-ui-layout.item_sidebar_conv_hover_card_desc")}
                            onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-hover-card")}
                          >
                            <Icon name="read" size={10} />
                            <span>{t("settings-ui-layout.item_sidebar_conv_hover_card")}</span>
                          </button>
                        )}
                        <button
                          type="button"
                          className="uil-preview-row-more"
                          data-testid="uil-preview-hover-card-trigger"
                          data-active={activeRegionId === "core/navigation.sidebar-hover-card" ? "true" : undefined}
                          aria-label={t("settings-ui-layout.slot_sidebar_hover_card")}
                          title={t("settings-ui-layout.slot_sidebar_hover_card")}
                          onClick={(e) => {
                            e.stopPropagation();
                            onSelectZone("core/navigation.sidebar-hover-card", e.currentTarget);
                          }}
                        >
                          <Icon name="sliders" size={10} />
                        </button>
                      </div>
                    </div>
                    <div className="flex flex-col gap-px">
                      {shownChats.map((chat, idx) => (
                        <div
                          key={chat.id}
                          className={cx(
                            "flex items-center justify-between gap-1 rounded-row px-2 text-label text-ink-2",
                            sidebarConvRegion.variant === "compact" ? "py-0.5" : "py-1",
                            chat.active && "bg-hover-2 text-ink",
                          )}
                        >
                          <span className="min-w-0 flex-1 truncate">{chat.title}</span>
                          {idx === 1 && isEntryShown(convRowTodoTagEntry) && (
                            <button
                              type="button"
                              className="uil-preview-meta-pill"
                              data-ui-placement="core/navigation.conversation-row-todo-tag"
                              data-ui-focused={focusedItemId === "core/navigation.conversation-row-todo-tag" ? "true" : undefined}
                              data-ui-ghost={showHidden && convRowTodoTagEntry?.visibility === "hidden" ? "true" : undefined}
                              aria-label={t("settings-ui-layout.item_sidebar_conv_row_todo_tag")}
                              onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-todo-tag")}
                            >
                              <Icon name="todo" size={10} stroke={2} />
                            </button>
                          )}
                          {idx === 1 && isEntryShown(convRowMachineEntry) && (
                            <button
                              type="button"
                              className="uil-preview-meta-pill"
                              data-ui-placement="core/navigation.conversation-row-machine"
                              data-ui-focused={focusedItemId === "core/navigation.conversation-row-machine" ? "true" : undefined}
                              data-ui-ghost={showHidden && convRowMachineEntry?.visibility === "hidden" ? "true" : undefined}
                              onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-machine")}
                            >
                              {t("settings-ui-layout.sample_row_machine")}
                            </button>
                          )}
                          {idx === 2 && isEntryShown(convRowOriginEntry) && (
                            <button
                              type="button"
                              className="uil-preview-meta-pill"
                              data-ui-placement="core/navigation.conversation-row-origin"
                              data-ui-focused={focusedItemId === "core/navigation.conversation-row-origin" ? "true" : undefined}
                              data-ui-ghost={showHidden && convRowOriginEntry?.visibility === "hidden" ? "true" : undefined}
                              aria-label={t("settings-ui-layout.item_sidebar_conv_row_origin")}
                              onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-origin")}
                            >
                              <Icon name="fork" size={10} stroke={2} />
                            </button>
                          )}
                          {chat.active ? (
                            <button
                              type="button"
                              className="uil-preview-row-more"
                              data-testid="uil-preview-conv-menu-trigger"
                              data-active={activeRegionId === "core/navigation.sidebar-conversation-menu" ? "true" : undefined}
                              aria-label={t("settings-ui-layout.slot_sidebar_conv_menu")}
                              title={t("settings-ui-layout.slot_sidebar_conv_menu")}
                              onClick={(e) => {
                                e.stopPropagation();
                                onSelectZone("core/navigation.sidebar-conversation-menu", e.currentTarget);
                              }}
                            >
                              <Icon name="more" size={12} />
                            </button>
                          ) : isEntryShown(convRowTimestampEntry) ? (
                            <button
                              type="button"
                              className="uil-preview-inline-chip text-ink-3"
                              data-ui-placement="core/navigation.conversation-row-timestamp"
                              data-ui-focused={focusedItemId === "core/navigation.conversation-row-timestamp" ? "true" : undefined}
                              data-ui-ghost={showHidden && convRowTimestampEntry?.visibility === "hidden" ? "true" : undefined}
                              onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-row-timestamp")}
                            >
                              {chat.time}
                            </button>
                          ) : null}
                        </div>
                      ))}
                    </div>
                  </div>
                );
              }
              return null;
            })}

            {isEntryShown(convViewAllEntry) && (
              <div className="pl-1.5">
                <button
                  type="button"
                  className="uil-preview-view-all"
                  data-ui-placement="core/navigation.conversation-view-all"
                  data-ui-focused={focusedItemId === "core/navigation.conversation-view-all" ? "true" : undefined}
                  data-ui-ghost={showHidden && convViewAllEntry?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/navigation.sidebar-conversations", "core/navigation.conversation-view-all")}
                >
                  <span className="truncate">{t("sidebar.view_all_chats")}</span>
                  <Icon name="chevronRight" size={10} stroke={2.2} className="shrink-0" />
                  <span className="ml-auto shrink-0 tabular-nums">24</span>
                </button>
              </div>
            )}
          </PreviewZone>

          {/* Sidebar Agents + History + Terminal */}
          <PreviewZone
            regionId="core/navigation.sidebar-agents"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1.5 flex flex-col gap-1 border-t border-line pt-2"
          >
            {isEntryShown(agentsSectionEntry) && (
              <div
                className="flex flex-col gap-0.5"
                data-ui-ghost={showHidden && agentsSectionEntry?.visibility === "hidden" ? "true" : undefined}
              >
                <div className="flex items-center gap-1 px-2">
                  <button
                    type="button"
                    className="flex min-w-0 flex-1 items-center gap-1 rounded-row py-0.5 text-left text-meta font-semibold text-ink hover:text-ink"
                    data-ui-placement="core/navigation.sidebar-agents-section"
                    data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-section" ? "true" : undefined}
                    data-ui-ghost={showHidden && agentsSectionEntry?.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-section")}
                  >
                    <span className="truncate">Agents</span>
                    <SidebarFoldChevron open size={10} stroke={2.2} className="shrink-0 text-ink-3" />
                  </button>
                  {isEntryShown(agentsCountsEntry) && (
                    <button
                      type="button"
                      className="uil-preview-agents-tally"
                      data-ui-placement="core/navigation.sidebar-agents-counts"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-counts" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsCountsEntry?.visibility === "hidden" ? "true" : undefined}
                      title={t("settings-ui-layout.item_sidebar_agents_counts")}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-counts")}
                    >
                      <span className="uil-preview-tally-part">
                        <span className="uil-preview-dot uil-preview-dot-needs" aria-hidden="true" />
                        <span>2</span>
                      </span>
                      <span aria-hidden="true">·</span>
                      <span className="uil-preview-tally-part">
                        <span className="uil-preview-dot uil-preview-dot-working" aria-hidden="true" />
                        <span>6</span>
                      </span>
                      <span aria-hidden="true">·</span>
                      <span className="uil-preview-tally-part">
                        <span className="uil-preview-dot uil-preview-dot-done" aria-hidden="true" />
                        <span>3</span>
                      </span>
                    </button>
                  )}
                  {isEntryShown(agentsPinnedChipEntry) && (
                    <button
                      type="button"
                      className="uil-preview-agents-chip"
                      data-ui-placement="core/navigation.sidebar-agents-pinned-chip"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-pinned-chip" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsPinnedChipEntry?.visibility === "hidden" ? "true" : undefined}
                      title={t("settings-ui-layout.item_sidebar_agents_pinned_chip")}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-pinned-chip")}
                    >
                      <Icon name="pin" size={11} stroke={2} />
                      <span>2</span>
                    </button>
                  )}
                  {isEntryShown(agentsDisplayEntry) && (
                    <div
                      data-ui-placement="core/navigation.sidebar-agents-display"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-display" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsDisplayEntry?.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-display")}
                    >
                      <IconButton icon="more" label={t("settings-ui-layout.item_sidebar_agents_display")} size={22} iconSize={12} onClick={() => {}} />
                    </div>
                  )}
                  {isEntryShown(agentsAddEntry) && (
                    <div
                      data-ui-placement="core/navigation.sidebar-agents-add"
                      data-ui-focused={focusedItemId === "core/navigation.sidebar-agents-add" ? "true" : undefined}
                      data-ui-ghost={showHidden && agentsAddEntry?.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-agents-add")}
                    >
                      <IconButton icon="plus" label={t("settings-ui-layout.item_sidebar_agents_add")} size={22} iconSize={12} onClick={() => {}} />
                    </div>
                  )}
                </div>
                <div className="flex items-center gap-1.5 rounded-row px-2 py-1 text-label text-ink-2">
                  <span className="uil-preview-dot uil-preview-dot-working" aria-hidden="true" />
                  <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_sidebar_agent_row")}</span>
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums">1m</span>
                </div>
              </div>
            )}

            {isEntryShown(sidebarHistoryEntry) && (
              <button
                type="button"
                className="uil-preview-nav-row"
                data-ui-placement="core/navigation.sidebar-history"
                data-ui-focused={focusedItemId === "core/navigation.sidebar-history" ? "true" : undefined}
                data-ui-ghost={showHidden && sidebarHistoryEntry?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-history")}
              >
                <Icon name="activity" size={14} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{t("work-entry.title")}</span>
              </button>
            )}

            {isEntryShown(sidebarTerminalEntry) && (
              <button
                type="button"
                className="uil-preview-nav-row"
                data-ui-placement="core/navigation.sidebar-terminal"
                data-ui-focused={focusedItemId === "core/navigation.sidebar-terminal" ? "true" : undefined}
                data-ui-ghost={showHidden && sidebarTerminalEntry?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-agents", "core/navigation.sidebar-terminal")}
              >
                <Icon name="terminal" size={14} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{t("sidebar.nav_shell")}</span>
              </button>
            )}
          </PreviewZone>
        </div>

        {/* Sidebar Footer: Spaces + Model Usage Strip (pure presentational, zero fetches) */}
        <PreviewZone
          regionId="core/navigation.sidebar-footer"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="mt-1.5 flex shrink-0 flex-col gap-1 border-t border-line pt-1.5"
        >
          {isEntryShown(sidebarSpacesEntry) && (
            <button
              type="button"
              className="uil-preview-nav-row"
              data-ui-placement="core/navigation.sidebar-spaces"
              data-ui-focused={focusedItemId === "core/navigation.sidebar-spaces" ? "true" : undefined}
              data-ui-ghost={showHidden && sidebarSpacesEntry?.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-spaces")}
            >
              <Icon name="layers" size={14} className="shrink-0 text-ink-3" />
              <span className="min-w-0 flex-1 truncate">{t("sidebar.spaces")}</span>
              <span className="shrink-0 text-submeta text-ink-3 tabular-nums">2</span>
            </button>
          )}
          {isEntryShown(sidebarUsageEntry) && (
            <div className="flex items-center gap-1">
              <button
                type="button"
                className="uil-preview-usage-strip min-w-0 flex-1"
                data-ui-placement="core/navigation.sidebar-usage"
                data-ui-focused={focusedItemId === "core/navigation.sidebar-usage" ? "true" : undefined}
                data-ui-ghost={showHidden && sidebarUsageEntry?.visibility === "hidden" ? "true" : undefined}
                aria-label={t("settings-ui-layout.item_sidebar_usage")}
                onClick={pickItem("core/navigation.sidebar-footer", "core/navigation.sidebar-usage")}
              >
                <span className="uil-preview-usage-item">
                  <span className="uil-preview-usage-ring uil-preview-usage-ring-green" aria-hidden="true" />
                  <span className="uil-preview-usage-name">Codex</span>
                  <span className="uil-preview-usage-win">7d</span>
                  <span className="uil-preview-usage-pct uil-preview-usage-pct-green">50%</span>
                </span>
                <span className="uil-preview-usage-sep" aria-hidden="true" />
                <span className="uil-preview-usage-item">
                  <span className="uil-preview-usage-ring uil-preview-usage-ring-orange" aria-hidden="true" />
                  <span className="uil-preview-usage-name">Antigravity</span>
                  <span className="uil-preview-usage-win">7d</span>
                  <span className="uil-preview-usage-pct uil-preview-usage-pct-orange">47%</span>
                </span>
              </button>
              <button
                type="button"
                className="uil-preview-row-more shrink-0"
                data-testid="uil-preview-usage-popover-trigger"
                data-active={activeRegionId === "core/usage.popover" ? "true" : undefined}
                aria-label={t("settings-ui-layout.slot_usage_popover")}
                title={t("settings-ui-layout.slot_usage_popover")}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/usage.popover", e.currentTarget);
                }}
              >
                <Icon name="sliders" size={11} />
              </button>
            </div>
          )}
        </PreviewZone>
      </div>
    </div>
  );

  // ── Chat Header Preview (Real ChatHeaderActions + Logical Width) ──
  const headerCompactStyle = chatHeaderRegion.variant === "compact";
  const headerStatusStyle = chatHeaderRegion.variant === "status";
  const chatHeader = (
    <PreviewZone
      regionId="core/conversation.header"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
    >
      <div
        className={cx(
          "flex shrink-0 items-center justify-between gap-2 border-b border-line bg-page px-4",
          headerCompactStyle ? "h-10" : "h-12",
        )}
        data-testid="uil-preview-chat-header"
        data-logical-width={String(chatLogicalWidth)}
        data-header-exposed-ids={exposedHeaderIds.join(",")}
        data-header-overflow-ids={overflowHeaderIds.join(",")}
      >
        <div className="flex min-w-0 flex-1 items-center gap-2">
          {formFactor === "compact" && (
            <div
              data-ui-placement="protected/header.back"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/header.back" ? "true" : undefined}
              onClick={pickItem("core/conversation.header", "protected/header.back")}
            >
              <IconButton icon="sidebar" label={t("settings-ui-layout.item_header_back")} onClick={() => {}} />
            </div>
          )}
          <span className="truncate text-meta font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</span>
          {headerStatusStyle && (
            <Pill tone="accent">{t("settings-ui-layout.ribbon_header_status")}</Pill>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {resolvedTasks.toolbar && (
            <div
              data-ui-placement={CONVERSATION_TASKS}
              data-ui-focused={focusedItemId === CONVERSATION_TASKS ? "true" : undefined}
              data-ui-ghost={showHidden && tasksVisibility === "hidden" ? "true" : undefined}
            >
              <ChatHeaderActions action={resolvedTasks.toolbar} />
            </div>
          )}
          {exposedOtherHeader.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/conversation.header", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
            </div>
          ))}
          <div
            data-ui-placement="protected/header.more"
            data-ui-protected="true"
            data-ui-focused={focusedItemId === "protected/header.more" ? "true" : undefined}
          >
            <IconButton
              icon="more"
              label={t("settings-ui-layout.item_header_more")}
              active={Boolean(headerMoreMenu.anchor)}
              onClick={(e) => {
                e.stopPropagation();
                onSelectZone("core/conversation.header", null);
                headerMoreMenu.open(e);
              }}
            />
          </div>
          {headerMoreMenu.anchor && headerOverflowMenuItems.length > 0 && (
            <Menu
              anchor={headerMoreMenu.anchor}
              onClose={headerMoreMenu.close}
              align="right"
              width={216}
              items={headerOverflowMenuItems}
            />
          )}
        </div>
      </div>
    </PreviewZone>
  );

  // ── Message Actions & Composer Previews ────────────────
  const replySplit = visibleForBar(messageFooterRegion.items, showHidden);
  const replyLabeled = messageFooterRegion.variant === "labeled";
  const replyMoreItems = makeMenuItems("core/message.footer", replySplit.overflow, onSelectItem, replyMoreMenu.anchor);

  const selectionVisible = selectionRegion.items.filter((e) => e.visibility !== "hidden" || showHidden);

  const composerPinned = composerRegion.items.filter(
    (e) =>
      e.item.id !== "protected/composer.send" &&
      e.item.id !== "core/composer.open-attachments" &&
      e.item.id !== "core/composer.model" &&
      e.item.id !== "core/composer.permission-mode" &&
      e.item.id !== "core/composer.context-meter" &&
      (e.visibility === "pinned" || (showHidden && e.visibility === "hidden")),
  );
  const composerModel = composerRegion.items.find((e) => e.item.id === "core/composer.model");
  const composerAttach = composerRegion.items.find((e) => e.item.id === "core/composer.open-attachments");
  const composerPermission = composerRegion.items.find((e) => e.item.id === "core/composer.permission-mode");
  const composerContextMeter = composerRegion.items.find((e) => e.item.id === "core/composer.context-meter");
  const composerMenuEntries = composerRegion.items.filter(
    (e) => e.visibility === "more" || (showHidden && e.visibility === "hidden" && e.item.defaultVisibility === "more"),
  );
  const composerPlusItems = makeMenuItems("core/composer.actions", composerMenuEntries, onSelectItem, composerPlusMenu.anchor);

  // ── Phase 8-2 Chat Chrome, Task Tray, Process Blocks & Status Bar Previews ──
  const chromeNavRail = entryOf(chatChromeRegion, "core/conversation.nav-rail");
  const chromeRelationBar = entryOf(chatChromeRegion, "core/conversation.relation-bar");
  const chromeTopicsBar = entryOf(chatChromeRegion, "core/conversation.topics-bar");
  const chromePinnedAnchor = entryOf(chatChromeRegion, "core/conversation.pinned-anchor-bar");
  const chromeGoalBar = entryOf(chatChromeRegion, "core/conversation.goal-bar");
  const chromeRunningBar = entryOf(chatChromeRegion, "core/conversation.running-status-bar");
  const chromeQueueStrip = entryOf(chatChromeRegion, "core/conversation.queue-strip");
  const topChromeShown = isEntryShown(chromeRelationBar) || isEntryShown(chromeTopicsBar) || isEntryShown(chromePinnedAnchor);
  const dockChromeShown = isEntryShown(chromeGoalBar) || isEntryShown(chromeRunningBar) || isEntryShown(chromeQueueStrip);

  const taskTrayBarEntry = entryOf(chatTaskTrayRegion, "core/conversation.task-tray-bar");
  const taskTrayExpanded = activeRegionId === "core/conversation.task-tray" || showHidden;
  const PRIMARY_TRAY_IDS = new Set([
    "core/conversation.task-tray-needs",
    "core/conversation.task-tray-running",
    "core/conversation.task-tray-verify",
    "core/conversation.task-tray-finished",
  ]);
  const taskTrayCapsules = isEntryShown(taskTrayBarEntry)
    ? chatTaskTrayRegion.items.filter(
        (e) =>
          e.item.id !== "core/conversation.task-tray-bar" &&
          isEntryShown(e) &&
          (taskTrayExpanded || PRIMARY_TRAY_IDS.has(e.item.id) || focusedItemId === e.item.id),
      )
    : [];
  const trayCapsuleMeta = (id: string): { dot: string; count: string } => {
    switch (id) {
      case "core/conversation.task-tray-needs":
        return { dot: "uil-preview-dot-needs", count: "2" };
      case "core/conversation.task-tray-running":
        return { dot: "uil-preview-dot-working", count: "3" };
      case "core/conversation.task-tray-verify":
        return { dot: "uil-preview-dot-warn", count: "1" };
      case "core/conversation.task-tray-finished":
        return { dot: "uil-preview-dot-done", count: "4" };
      case "core/conversation.task-tray-summary":
        return { dot: "uil-preview-dot-accent", count: "1" };
      default:
        return { dot: "uil-preview-dot-muted", count: "1" };
    }
  };

  const visibleProcessBlocks = messageProcessBlocksRegion.items.filter(
    (e) => e.item.visibilityLocked || e.visibility !== "hidden" || showHidden,
  );

  const visibleStatusBarEntries = composerStatusBarRegion.items.filter((e) => isEntryShown(e));
  const showStatusContextMeter = Boolean(
    composerContextMeter && (composerContextMeter.visibility === "pinned" || (showHidden && composerContextMeter.visibility === "hidden")),
  );
  const showStatusBarRow = visibleStatusBarEntries.length > 0 || showStatusContextMeter;

  const chatPane = (
    <div className="uil-real-main-col">
      {chatHeader}
      {topChromeShown && (
        <PreviewZone
          regionId="core/conversation.chrome"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="uil-chat-top-chrome"
        >
          <div className="uil-chat-chrome-row" data-testid="uil-preview-chat-chrome-top">
            {isEntryShown(chromeRelationBar) && (
              <button
                type="button"
                className="uil-chat-chrome-chip"
                data-ui-placement="core/conversation.relation-bar"
                data-ui-focused={focusedItemId === "core/conversation.relation-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromeRelationBar?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.relation-bar")}
              >
                <Icon name="branch" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_relation_bar")}</span>
              </button>
            )}
            {isEntryShown(chromeTopicsBar) && (
              <button
                type="button"
                className="uil-chat-chrome-chip"
                data-ui-placement="core/conversation.topics-bar"
                data-ui-focused={focusedItemId === "core/conversation.topics-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromeTopicsBar?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.topics-bar")}
              >
                <Icon name="tag" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_topics_bar")}</span>
              </button>
            )}
            {isEntryShown(chromePinnedAnchor) && (
              <button
                type="button"
                className="uil-chat-chrome-chip"
                data-ui-placement="core/conversation.pinned-anchor-bar"
                data-ui-focused={focusedItemId === "core/conversation.pinned-anchor-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromePinnedAnchor?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.pinned-anchor-bar")}
              >
                <Icon name="pin" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_pinned_anchor")}</span>
              </button>
            )}
          </div>
        </PreviewZone>
      )}
      <div className="uil-real-chat-stage">
        <div className="uil-real-chat-body">
          <div className="uil-real-user-row">
            <div className="uil-real-user-bubble">{t("settings-ui-layout.sample_user_msg")}</div>
          </div>

          <div className="uil-real-assistant-block">
            {/* Message Process Blocks (live projected vertical order; answer-body non-hideable) */}
            <PreviewZone
              regionId="core/message.process-blocks"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="uil-process-blocks-zone"
            >
              <div
                className="uil-process-blocks-stack"
                data-testid="uil-preview-process-blocks"
                data-process-block-order={visibleProcessBlocks.map((e) => e.item.id).join(",")}
              >
                {visibleProcessBlocks.map((entry) => {
                  const id = entry.item.id;
                  const ghost = !entry.item.visibilityLocked && showHidden && entry.visibility === "hidden";
                  const focused = focusedItemId === id;
                  if (id === "core/message.thinking-block") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-strip"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="light" size={12} className="shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_thinking_block")}</span>
                        <Icon name="chevronRight" size={11} className="shrink-0 text-ink-3" />
                      </button>
                    );
                  }
                  if (id === "core/message.work-steps") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-strip"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="tool" size={12} className="shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_work_steps")}</span>
                        <Icon name="chevronRight" size={11} className="shrink-0 text-ink-3" />
                      </button>
                    );
                  }
                  if (id === "core/message.answer-body") {
                    return (
                      <div
                        key={id}
                        className="uil-process-answer"
                        data-ui-placement={id}
                        data-ui-protected="true"
                        data-ui-focused={focused ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <div className="flex flex-col gap-1.5 text-meta leading-relaxed text-ink">
                          <p className="m-0">{t("settings-ui-layout.sample_assistant_lead")}</p>
                          <ul className="m-0 flex flex-col gap-1 pl-4">
                            <li>{t("settings-ui-layout.sample_assistant_bullet_1")}</li>
                            <li>{t("settings-ui-layout.sample_assistant_bullet_2")}</li>
                          </ul>
                        </div>
                      </div>
                    );
                  }
                  if (id === "core/message.turn-sources") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-meta-pill"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="web" size={12} className="shrink-0 text-ink-3" />
                        <span className="truncate">{t("settings-ui-layout.sample_turn_sources")}</span>
                      </button>
                    );
                  }
                  if (id === "core/message.turn-changes") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-meta-pill"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="file" size={12} className="shrink-0 text-ink-3" />
                        <span className="truncate">{t("settings-ui-layout.sample_turn_changes")}</span>
                      </button>
                    );
                  }
                  return null;
                })}
              </div>
            </PreviewZone>

            {/* Approval & Action Cards (host-protected surface) */}
            <PreviewZone
              regionId="core/conversation.interactive-cards"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="flex flex-col gap-2"
            >
              <div
                className={cx(
                  "flex items-center gap-2 rounded-control border border-line bg-inset px-3 text-label text-ink-2",
                  interactionRegion.variant === "compact" ? "py-1.5" : "py-2",
                )}
                data-ui-placement="protected/interaction.steps"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/interaction.steps" ? "true" : undefined}
                onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.steps")}
              >
                <Icon name="tool" size={13} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_action_step")}</span>
                <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
              </div>

              <div
                className={cx(
                  "flex flex-col gap-2 rounded-card border border-line bg-surface shadow-card",
                  interactionRegion.variant === "compact" ? "px-3 py-2" : "px-3.5 py-3",
                )}
                data-ui-placement="protected/interaction.approve"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/interaction.approve" ? "true" : undefined}
                onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.approve")}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 text-label font-medium text-ink">
                    <Icon name="shield" size={13} className="text-accent-ink" />
                    <span>{t("settings-ui-layout.sample_approval_title")}</span>
                  </div>
                  <span className="text-submeta text-ink-3">{t("settings-ui-layout.protected_short")}</span>
                </div>
                <code className="rounded-control bg-field px-2 py-1 font-mono text-submeta text-ink-2">
                  npm run build
                </code>
                <div className="flex items-center gap-2">
                  <span className="rounded-control bg-accent px-2.5 py-1 text-submeta font-medium text-surface">
                    {t("settings-ui-layout.sample_approve_btn")}
                  </span>
                  <span className="rounded-control border border-line bg-field px-2.5 py-1 text-submeta font-medium text-ink-2">
                    {t("settings-ui-layout.sample_deny_btn")}
                  </span>
                </div>
              </div>
            </PreviewZone>

            {/* Message Footer Bar */}
            <PreviewZone
              regionId="core/message.footer"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="flex flex-wrap items-center gap-1 py-0.5"
            >
              {replySplit.exposed.map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="uil-preview-action-btn"
                  data-ui-placement={entry.item.id}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  aria-label={t(entry.item.titleKey)}
                  onClick={pickItem("core/message.footer", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={13} />
                  {replyLabeled && <span>{t(entry.item.titleKey)}</span>}
                </button>
              ))}
              {replyMoreItems.length > 0 && (
                <>
                  <IconButton
                    icon="more"
                    label={t("settings-ui-layout.item_header_more")}
                    size={24}
                    iconSize={13}
                    active={Boolean(replyMoreMenu.anchor)}
                    onClick={(e) => {
                      e.stopPropagation();
                      onSelectZone("core/message.footer", null);
                      replyMoreMenu.open(e);
                    }}
                  />
                  {replyMoreMenu.anchor && (
                    <Menu
                      anchor={replyMoreMenu.anchor}
                      onClose={replyMoreMenu.close}
                      width={196}
                      items={replyMoreItems}
                    />
                  )}
                </>
              )}
            </PreviewZone>

            {/* Usage Card Overlay (shown when Usage Card region is active) */}
            {activeRegionId === "core/conversation.overlay" && (
              <PreviewZone
                regionId="core/conversation.overlay"
                activeRegionId={activeRegionId}
                focusedItemId={focusedItemId}
                onSelectZone={onSelectZone}
                className="uil-real-usage-card"
              >
                {overlayRegion.variant !== "default" && (
                  <div className="mb-2 flex items-center gap-1.5 text-submeta text-accent-ink">
                    <Icon name="sparkles" size={12} />
                    <span>
                      {t(
                        overlayRegion.variant === "breakdown"
                          ? "settings-ui-layout.ribbon_usage_breakdown"
                          : "settings-ui-layout.ribbon_usage_compact",
                      )}
                    </span>
                  </div>
                )}
                <TurnUsageDetails
                  usage={SAMPLE_USAGE_SUMMARY}
                  cost={SAMPLE_TURN_COST}
                  ms={2400}
                  ttftMs={320}
                  estimate
                />
              </PreviewZone>
            )}

            {/* Selection Floating Bar */}
            <PreviewZone
              regionId="core/message.selection-toolbar"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className={cx(
                "inline-flex w-fit flex-wrap items-center gap-1 rounded-card border border-line bg-surface shadow-card",
                selectionRegion.variant === "compact" ? "px-2 py-1" : "px-2.5 py-1.5",
              )}
            >
              {selectionVisible.map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="uil-preview-action-btn"
                  data-ui-placement={entry.item.id}
                  data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/message.selection-toolbar", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={13} />
                  <span>{t(entry.item.titleKey)}</span>
                </button>
              ))}
            </PreviewZone>
          </div>
        </div>

        {/* Right-side vertical message navigation rail (ChatNavRail 1:1) */}
        {isEntryShown(chromeNavRail) && (
          <PreviewZone
            regionId="core/conversation.chrome"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="uil-chat-nav-rail-zone"
          >
            <button
              type="button"
              className="uil-chat-nav-rail"
              data-testid="uil-preview-nav-rail"
              data-ui-placement="core/conversation.nav-rail"
              data-ui-focused={focusedItemId === "core/conversation.nav-rail" ? "true" : undefined}
              data-ui-ghost={showHidden && chromeNavRail?.visibility === "hidden" ? "true" : undefined}
              aria-label={t("settings-ui-layout.item_chrome_nav_rail")}
              title={t("settings-ui-layout.item_chrome_nav_rail")}
              onClick={pickItem("core/conversation.chrome", "core/conversation.nav-rail")}
            >
              <span className="uil-nav-rail-tick" />
              <span className="uil-nav-rail-tick uil-nav-rail-tick-short" />
              <span className="uil-nav-rail-tick uil-nav-rail-tick-active" />
              <span className="uil-nav-rail-tick uil-nav-rail-tick-short" />
              <span className="uil-nav-rail-tick" />
            </button>
          </PreviewZone>
        )}
      </div>

      {/* Pure Side-Effect-Free Composer Dock */}
      <div className="uil-real-composer-dock">
        {dockChromeShown && (
          <PreviewZone
            regionId="core/conversation.chrome"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5"
          >
            <div className="uil-chat-chrome-dock-row" data-testid="uil-preview-chat-chrome-dock">
              {isEntryShown(chromeRunningBar) && (
                <button
                  type="button"
                  className="uil-chat-chrome-chip"
                  data-ui-placement="core/conversation.running-status-bar"
                  data-ui-focused={focusedItemId === "core/conversation.running-status-bar" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeRunningBar?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.running-status-bar")}
                >
                  <Icon name="sparkles" size={11} className="shrink-0 text-accent-ink" />
                  <span className="truncate">{t("settings-ui-layout.sample_running_status")}</span>
                </button>
              )}
              {isEntryShown(chromeGoalBar) && (
                <button
                  type="button"
                  className="uil-chat-chrome-chip"
                  data-ui-placement="core/conversation.goal-bar"
                  data-ui-focused={focusedItemId === "core/conversation.goal-bar" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeGoalBar?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.goal-bar")}
                >
                  <Icon name="target" size={11} className="shrink-0 text-ink-3" />
                  <span className="truncate">{t("settings-ui-layout.sample_goal_bar")}</span>
                </button>
              )}
              {isEntryShown(chromeQueueStrip) && (
                <button
                  type="button"
                  className="uil-chat-chrome-chip"
                  data-ui-placement="core/conversation.queue-strip"
                  data-ui-focused={focusedItemId === "core/conversation.queue-strip" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeQueueStrip?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.queue-strip")}
                >
                  <Icon name="clock" size={11} className="shrink-0 text-ink-3" />
                  <span className="truncate">{t("settings-ui-layout.sample_queue_strip")}</span>
                </button>
              )}
            </div>
          </PreviewZone>
        )}

        {/* Composer-top Assistant Task Tray (Needs you / In progress / To verify / Finished…) */}
        {isEntryShown(taskTrayBarEntry) && taskTrayCapsules.length > 0 && (
          <PreviewZone
            regionId="core/conversation.task-tray"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5"
          >
            <div
              className="uil-preview-task-tray"
              data-testid="uil-preview-task-tray"
              data-ui-ghost={showHidden && taskTrayBarEntry?.visibility === "hidden" ? "true" : undefined}
              data-tray-capsule-order={taskTrayCapsules.map((e) => e.item.id).join(",")}
            >
              {taskTrayCapsules.map((entry) => {
                const meta = trayCapsuleMeta(entry.item.id);
                return (
                  <button
                    key={entry.item.id}
                    type="button"
                    className="uil-preview-tray-capsule"
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/conversation.task-tray", entry.item.id)}
                  >
                    <span className={cx("uil-preview-dot", meta.dot)} aria-hidden="true" />
                    <span>{t(entry.item.titleKey)}</span>
                    <span className="uil-preview-tray-count">{meta.count}</span>
                  </button>
                );
              })}
            </div>
          </PreviewZone>
        )}

        <PreviewZone
          regionId="core/composer.actions"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
        >
          {composerRegion.variant === "quick-bar" && (
            <div className="mb-1.5 flex items-center gap-1.5 px-1 text-submeta text-accent-ink">
              <Icon name="sparkles" size={12} />
              <span>{t("settings-ui-layout.ribbon_composer_tools")}</span>
            </div>
          )}
          <div
            className={cx(
              "flex flex-col gap-2 border border-line bg-surface px-3 py-2.5 shadow-card",
              composerRegion.variant === "pill" ? "rounded-full px-4 py-2" : "rounded-card",
            )}
          >
            {composerRegion.variant !== "pill" && (
              <div className="text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</div>
            )}
            {pinnedSavedPrompts && pinnedSavedPrompts.length > 0 && (
              <div
                className="uil-preview-prompt-strip"
                data-testid="uil-preview-saved-prompts"
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/composer.saved-prompts", e.currentTarget);
                }}
              >
                {pinnedSavedPrompts.map((prompt) => (
                  <span
                    key={prompt.id}
                    className="uil-preview-prompt-chip"
                    data-ui-placement={prompt.id}
                  >
                    <Icon name="spark" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    <span className="truncate">{prompt.name}</span>
                  </span>
                ))}
              </div>
            )}
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 items-center gap-1">
                {composerAttach && (composerAttach.visibility !== "hidden" || showHidden) && (
                  <div
                    data-ui-placement={composerAttach.item.id}
                    data-ui-focused={focusedItemId === composerAttach.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerAttach.visibility === "hidden" ? "true" : undefined}
                  >
                    <IconButton
                      icon="plus"
                      label={t(composerAttach.item.titleKey)}
                      active={Boolean(composerPlusMenu.anchor)}
                      onClick={(e) => {
                        e.stopPropagation();
                        onSelectZone("core/composer.actions", null);
                        composerPlusMenu.open(e);
                      }}
                    />
                  </div>
                )}
                {composerPermission && (composerPermission.visibility === "pinned" || (showHidden && composerPermission.visibility === "hidden")) && (
                  <button
                    type="button"
                    className="uil-preview-perm-chip"
                    data-testid="uil-preview-permission-picker"
                    data-ui-placement={composerPermission.item.id}
                    data-ui-focused={focusedItemId === composerPermission.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerPermission.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", composerPermission.item.id)}
                  >
                    <Icon name="shield" size={12} stroke={2} className="shrink-0" />
                    <span className="truncate">{t("settings-ui-layout.sample_permission_default")}</span>
                    <Icon name="chevron" size={11} stroke={2} className="shrink-0 text-ink-3" />
                  </button>
                )}
                {composerPlusMenu.anchor && composerPlusItems.length > 0 && (
                  <Menu
                    anchor={composerPlusMenu.anchor}
                    onClose={composerPlusMenu.close}
                    width={212}
                    items={composerPlusItems}
                  />
                )}
                {composerRegion.variant === "pill" && (
                  <span className="truncate text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</span>
                )}
              </div>

              <div className="flex min-w-0 shrink items-center gap-1">
                {composerModel && (composerModel.visibility !== "hidden" || showHidden) && (
                  <div
                    className={cx("min-w-0", formFactor === "compact" && "max-w-44 overflow-hidden")}
                    data-ui-placement={composerModel.item.id}
                    data-ui-focused={focusedItemId === composerModel.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerModel.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", composerModel.item.id)}
                  >
                    <ModelPill
                      current={{
                        engine: "claude",
                        provider: "anthropic",
                        model: formFactor === "compact" ? "Sonnet 4.5" : "Claude Sonnet 4.5",
                        effort: "high",
                        launcherName: formFactor === "compact" ? undefined : "Anthropic",
                      }}
                      onOpen={() => {}}
                    />
                  </div>
                )}
                {composerPinned.map((entry) => (
                  <div
                    key={entry.item.id}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", entry.item.id)}
                  >
                    <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
                  </div>
                ))}
                <div
                  data-ui-placement="protected/composer.send"
                  data-ui-protected="true"
                  data-ui-focused={focusedItemId === "protected/composer.send" ? "true" : undefined}
                  onClick={pickItem("core/composer.actions", "protected/composer.send")}
                >
                  <span className="inline-flex size-7 items-center justify-center rounded-full bg-ink text-surface">
                    <Icon name="up" size={14} stroke={2.2} />
                  </span>
                </div>
              </div>
            </div>
          </div>
        </PreviewZone>

        {/* Bottom AgentStatusLine (source · workspace · context meter · inline quota) */}
        {showStatusBarRow && (
          <PreviewZone
            regionId="core/composer.status-bar"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1"
          >
            <div className="uil-preview-status-bar" data-testid="uil-preview-composer-status-bar">
              {visibleStatusBarEntries.map((entry) => {
                const id = entry.item.id;
                const ghost = showHidden && entry.visibility === "hidden";
                if (id === "core/composer.status-source") {
                  return (
                    <button
                      key={id}
                      type="button"
                      className="uil-preview-status-item"
                      data-ui-placement={id}
                      data-ui-focused={focusedItemId === id ? "true" : undefined}
                      data-ui-ghost={ghost ? "true" : undefined}
                      onClick={pickItem("core/composer.status-bar", id)}
                    >
                      <span>{t("settings-ui-layout.sample_status_source")}</span>
                    </button>
                  );
                }
                if (id === "core/composer.status-workspace") {
                  return (
                    <button
                      key={id}
                      type="button"
                      className="uil-preview-status-item"
                      data-ui-placement={id}
                      data-ui-focused={focusedItemId === id ? "true" : undefined}
                      data-ui-ghost={ghost ? "true" : undefined}
                      onClick={pickItem("core/composer.status-bar", id)}
                    >
                      <Icon name="git" size={11} className="shrink-0" />
                      <span className="truncate">persona · main</span>
                    </button>
                  );
                }
                if (id === "core/composer.status-quota") {
                  return (
                    <button
                      key={id}
                      type="button"
                      className="uil-preview-status-item tabular-nums"
                      data-ui-placement={id}
                      data-ui-focused={focusedItemId === id ? "true" : undefined}
                      data-ui-ghost={ghost ? "true" : undefined}
                      onClick={pickItem("core/composer.status-bar", id)}
                    >
                      <span>5h 18%</span>
                    </button>
                  );
                }
                return null;
              })}
              {showStatusContextMeter && composerContextMeter && (
                <button
                  type="button"
                  className="uil-preview-status-item tabular-nums"
                  data-ui-placement={composerContextMeter.item.id}
                  data-ui-focused={focusedItemId === composerContextMeter.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && composerContextMeter.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/composer.actions", composerContextMeter.item.id)}
                >
                  <span className="uil-preview-ctx-bar" aria-hidden="true">
                    <span className="uil-preview-ctx-fill" />
                  </span>
                  <span>{t("settings-ui-layout.sample_status_context")}</span>
                </button>
              )}
            </div>
          </PreviewZone>
        )}
      </div>
    </div>
  );

  // ── Pure File Preview Panel (Desktop 3-Column Coexistence + Phone Single-Screen) ──
  const workspaceTabsSplit = visibleForBar(workspaceTabsRegion.items, showHidden);
  const workspaceTabsMoreItems = makeMenuItems(
    "core/files.workspace-tabs",
    workspaceTabsSplit.overflow,
    onSelectItem,
    workspaceTabsMoreMenu.anchor,
  );
  const fileBrowserSplit = visibleForBar(fileBrowserRegion.items, showHidden);
  const fileBrowserMoreItems = makeMenuItems(
    "core/files.browser-toolbar",
    fileBrowserSplit.overflow,
    onSelectItem,
    fileBrowserMoreMenu.anchor,
  );
  const fileToolbarSplit = visibleForBar(fileToolbarRegion.items, showHidden);
  const fileMoreItems = makeMenuItems("core/files.preview-toolbar", fileToolbarSplit.overflow, onSelectItem, fileMoreMenu.anchor);

  const filePanelBody = (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-1.5 border-b border-line bg-inset px-3 py-1.5">
        <PreviewZone
          regionId="core/files.workspace-tabs"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex min-w-0 flex-wrap items-center gap-0.5"
        >
          {workspaceTabsSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.workspace-tabs", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={24} iconSize={12} onClick={() => {}} />
            </div>
          ))}
          {workspaceTabsMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={24}
                iconSize={12}
                active={Boolean(workspaceTabsMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/files.workspace-tabs", null);
                  workspaceTabsMoreMenu.open(e);
                }}
              />
              {workspaceTabsMoreMenu.anchor && (
                <Menu
                  anchor={workspaceTabsMoreMenu.anchor}
                  onClose={workspaceTabsMoreMenu.close}
                  align="right"
                  width={196}
                  items={workspaceTabsMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
        <PreviewZone
          regionId="core/files.browser-toolbar"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
        >
          {fileBrowserSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.browser-toolbar", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={24} iconSize={12} onClick={() => {}} />
            </div>
          ))}
          {fileBrowserMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={24}
                iconSize={12}
                active={Boolean(fileBrowserMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/files.browser-toolbar", null);
                  fileBrowserMoreMenu.open(e);
                }}
              />
              {fileBrowserMoreMenu.anchor && (
                <Menu
                  anchor={fileBrowserMoreMenu.anchor}
                  onClose={fileBrowserMoreMenu.close}
                  align="right"
                  width={196}
                  items={fileBrowserMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
      </div>
      <div className="flex h-12 shrink-0 flex-nowrap items-center justify-between gap-2 border-b border-line px-3">
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          {formFactor === "compact" && (
            <IconButton icon="chevronLeft" label={t("settings.back")} onClick={() => {}} />
          )}
          <Icon name="file" size={14} className="shrink-0 text-ink-3" />
          <span className="truncate text-label font-medium text-ink">notes/release-plan.md</span>
        </div>
        <PreviewZone
          regionId="core/files.preview-toolbar"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
        >
          {fileToolbarSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.preview-toolbar", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={13} onClick={() => {}} />
            </div>
          ))}
          {fileMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={26}
                iconSize={13}
                active={Boolean(fileMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/files.preview-toolbar", null);
                  fileMoreMenu.open(e);
                }}
              />
              {fileMoreMenu.anchor && (
                <Menu
                  anchor={fileMoreMenu.anchor}
                  onClose={fileMoreMenu.close}
                  align="right"
                  width={196}
                  items={fileMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
      </div>

      <PreviewZone
        regionId="core/files.preview"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4"
      >
        {filePreviewRegion.variant !== "default" && (
          <div className="flex items-center gap-1.5 rounded-control bg-accent-tint px-2.5 py-1 text-submeta font-medium text-accent-ink">
            <Icon name="sparkles" size={12} />
            <span>
              {t(
                filePreviewRegion.variant === "outline"
                  ? "settings-ui-layout.ribbon_preview_outline"
                  : "settings-ui-layout.ribbon_preview_enhanced",
              )}
            </span>
          </div>
        )}
        <h4 className="m-0 text-base font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</h4>
        <p className="m-0 text-label leading-relaxed text-ink-2">{t("settings-ui-layout.sample_assistant_lead")}</p>
        <div className="flex flex-col gap-2 rounded-card border border-line bg-inset p-3 text-label text-ink">
          <div>1. {t("settings-ui-layout.sample_assistant_bullet_1")}</div>
          <div>2. {t("settings-ui-layout.sample_assistant_bullet_2")}</div>
        </div>
      </PreviewZone>
    </div>
  );

  // ── Inbox Scene Preview (Real InboxBar + Inbox Detail Toolbar) ──
  const inboxDetailHeaderCandidates = inboxDetailRegion.items.filter(
    (e) =>
      !e.item.hostProtected &&
      e.item.id !== "core/inbox.detail-status" &&
      e.item.id !== "core/inbox.reply-quote",
  );
  const inboxDetailSplit = visibleForBar(inboxDetailHeaderCandidates, showHidden);
  const inboxDetailMoreItems = makeMenuItems(
    "core/inbox.detail-toolbar",
    inboxDetailSplit.overflow,
    onSelectItem,
    inboxDetailMoreMenu.anchor,
  );
  const inboxDetailStatusEntry = inboxDetailRegion.items.find((e) => e.item.id === "core/inbox.detail-status");
  const inboxDetailQuoteEntry = inboxDetailRegion.items.find((e) => e.item.id === "core/inbox.reply-quote");
  const inboxReplyProtected = inboxDetailRegion.items.find((e) => e.item.id === "protected/inbox.reply-delivery");

  const inboxListCard = (
    <div className="flex min-w-0 flex-1 flex-col gap-3">
      <PreviewZone
        regionId="core/inbox.list-toolbar"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className={cx(inboxRegion.variant === "compact" && "py-0.5")}
      >
        <div className="flex flex-col gap-2">
          <InboxBar
            entries={SAMPLE_INBOX_ENTRIES}
            chosen={inboxChoice}
            onPick={setInboxChoice}
            grouping="source"
            groupable
            onGrouping={() => {}}
            channels
          />
          <div className="flex flex-wrap items-center gap-1">
            {inboxRegion.items
              .filter((e) => e.visibility !== "hidden" || showHidden)
              .map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="uil-preview-action-btn"
                  data-ui-placement={entry.item.id}
                  data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/inbox.list-toolbar", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={12} />
                  <span>{t(entry.item.titleKey)}</span>
                </button>
              ))}
          </div>
        </div>
      </PreviewZone>

      <div className="uil-real-inbox-list">
        <div className="uil-real-inbox-card">
          <div className="flex items-center justify-between gap-2">
            <span className="text-meta font-medium text-ink">{t("settings-ui-layout.sample_inbox_title_1")}</span>
            <Pill tone="accent">Mail</Pill>
          </div>
          <span className="text-label text-ink-2">{t("settings-ui-layout.sample_user_msg")}</span>
        </div>
        <div className="uil-real-inbox-card">
          <div className="flex items-center justify-between gap-2">
            <span className="text-meta font-medium text-ink">{t("settings-ui-layout.sample_inbox_title_2")}</span>
            <Pill>Lark</Pill>
          </div>
          <span className="text-label text-ink-2">{t("settings-ui-layout.sample_selection_text")}</span>
        </div>
      </div>
    </div>
  );

  // ── Terminal Scene Preview (Pure Static Shell) ─────────
  const terminalSplit = visibleForBar(terminalRegion.items, showHidden);
  const terminalMoreItems = makeMenuItems(
    "core/terminal.history-and-pane-actions",
    terminalSplit.overflow,
    onSelectItem,
    terminalMoreMenu.anchor,
  );
  const terminalPane = (
    <div className="uil-real-main-col" data-testid="uil-preview-terminal">
      <div
        className={cx(
          "flex shrink-0 items-center justify-between gap-2 border-b border-line bg-page px-4",
          terminalRegion.variant === "compact" ? "h-10" : "h-12",
        )}
      >
        <div className="flex min-w-0 items-center gap-2">
          <Icon name="terminal" size={14} className="shrink-0 text-ink-3" />
          <span className="truncate text-meta font-semibold text-ink">zsh · workspace</span>
        </div>
        <PreviewZone
          regionId="core/terminal.history-and-pane-actions"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
        >
          {terminalSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/terminal.history-and-pane-actions", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={13} onClick={() => {}} />
            </div>
          ))}
          {terminalMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={26}
                iconSize={13}
                active={Boolean(terminalMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/terminal.history-and-pane-actions", null);
                  terminalMoreMenu.open(e);
                }}
              />
              {terminalMoreMenu.anchor && (
                <Menu
                  anchor={terminalMoreMenu.anchor}
                  onClose={terminalMoreMenu.close}
                  align="right"
                  width={196}
                  items={terminalMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-2 bg-inset p-4 font-mono text-label text-ink-2">
        <div className="text-ink">$ git status -sb</div>
        <div>## main...origin/main</div>
        <div>{t("settings-ui-layout.sample_action_step")}</div>
      </div>
    </div>
  );

  // ── Sidebar Hover Card Preview Overlay (floats beside sidebar when active) ──
  const hoverPreviewEntry = entryOf(sidebarHoverCardRegion, "core/navigation.hover-preview");
  const hoverChipsEntry = entryOf(sidebarHoverCardRegion, "core/navigation.hover-chips");
  const hoverDetailEntries = sidebarHoverCardRegion.items.filter(
    (e) =>
      (e.item.id === "core/navigation.hover-activity" ||
        e.item.id === "core/navigation.hover-machine" ||
        e.item.id === "core/navigation.hover-workspace" ||
        e.item.id === "core/navigation.hover-branch" ||
        e.item.id === "core/navigation.hover-source" ||
        e.item.id === "core/navigation.hover-todo") &&
      isEntryShown(e),
  );
  const hoverDetailSampleText = (id: string): string => {
    switch (id) {
      case "core/navigation.hover-activity":
        return t("settings-ui-layout.sample_hover_activity");
      case "core/navigation.hover-machine":
        return t("settings-ui-layout.sample_row_machine");
      case "core/navigation.hover-workspace":
        return "~/workspace/persona";
      case "core/navigation.hover-branch":
        return "feat/ui-placements";
      case "core/navigation.hover-source":
        return t("settings-ui-layout.sample_hover_source");
      case "core/navigation.hover-todo":
        return t("settings-ui-layout.sample_direction_todo");
      default:
        return "";
    }
  };
  const hoverCardPreviewOverlay = activeRegionId === "core/navigation.sidebar-hover-card" && scene === "chat" ? (
    <PreviewZone
      regionId="core/navigation.sidebar-hover-card"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
      className={cx(
        "uil-hover-card-preview",
        formFactor === "compact" && "uil-hover-card-preview-phone",
        sidebarAsRail && formFactor === "regular" && "uil-hover-card-preview-rail",
      )}
    >
      <div className="uil-hover-card-preview-box" data-testid="uil-preview-hover-card">
        <button
          type="button"
          className="uil-hover-card-title"
          data-ui-placement="protected/hover-card.title"
          data-ui-protected="true"
          data-ui-focused={focusedItemId === "protected/hover-card.title" ? "true" : undefined}
          onClick={pickItem("core/navigation.sidebar-hover-card", "protected/hover-card.title")}
        >
          {t("settings-ui-layout.sample_header_title")}
        </button>
        {isEntryShown(hoverPreviewEntry) && (
          <button
            type="button"
            className="uil-hover-card-preview-text"
            data-ui-placement="core/navigation.hover-preview"
            data-ui-focused={focusedItemId === "core/navigation.hover-preview" ? "true" : undefined}
            data-ui-ghost={showHidden && hoverPreviewEntry?.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-hover-card", "core/navigation.hover-preview")}
          >
            {t("settings-ui-layout.sample_hover_preview")}
          </button>
        )}
        {isEntryShown(hoverChipsEntry) && (
          <button
            type="button"
            className="uil-hover-card-chips"
            data-ui-placement="core/navigation.hover-chips"
            data-ui-focused={focusedItemId === "core/navigation.hover-chips" ? "true" : undefined}
            data-ui-ghost={showHidden && hoverChipsEntry?.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/navigation.sidebar-hover-card", "core/navigation.hover-chips")}
          >
            <span className="uil-hover-card-chip">
              <span className="uil-preview-dot uil-preview-dot-working" aria-hidden="true" />
              <span>{t("settings-ui-layout.sample_hover_status")}</span>
            </span>
            <span className="uil-hover-card-chip">Claude Code</span>
            <span className="uil-hover-card-chip">Sonnet 4.5</span>
          </button>
        )}
        {hoverDetailEntries.length > 0 && (
          <div className="uil-hover-card-details" data-testid="uil-preview-hover-details">
            {hoverDetailEntries.map((entry) => (
              <button
                key={entry.item.id}
                type="button"
                className="uil-hover-card-detail-row"
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/navigation.sidebar-hover-card", entry.item.id)}
              >
                <Icon name={entry.item.icon} size={12} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{hoverDetailSampleText(entry.item.id)}</span>
              </button>
            ))}
          </div>
        )}
      </div>
    </PreviewZone>
  ) : null;

  // ── Usage Popover Preview Overlay (opens upward from bottom usage strip when active) ──
  const usageHeaderEntries = usagePopoverRegion.items.filter(
    (e) =>
      (e.item.id === "core/usage.refresh" ||
        e.item.id === "core/usage.scale-toggle" ||
        e.item.id === "core/usage.view-toggle") &&
      isEntryShown(e),
  );
  const usagePinnedBarEntry = entryOf(usagePopoverRegion, "core/usage.pinned-bar");
  const usageTimelineEntry = entryOf(usagePopoverRegion, "core/usage.reset-timeline");
  const usageUnconnectedEntry = entryOf(usagePopoverRegion, "core/usage.unconnected");
  const usagePopoverPreviewOverlay = activeRegionId === "core/usage.popover" && scene === "chat" ? (
    <PreviewZone
      regionId="core/usage.popover"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
      className={cx(
        "uil-usage-popover-preview",
        formFactor === "compact" && "uil-usage-popover-preview-phone",
        sidebarAsRail && formFactor === "regular" && "uil-usage-popover-preview-rail",
      )}
    >
      <div className="uil-usage-popover-card" data-testid="uil-preview-usage-popover">
        <div className="uil-usage-pop-head">
          <span className="truncate text-meta font-semibold text-ink">{t("usage.title")}</span>
          <div className="flex shrink-0 items-center gap-1">
            {usageHeaderEntries.map((entry) => {
              const ghost = showHidden && entry.visibility === "hidden";
              if (entry.item.id === "core/usage.refresh") {
                return (
                  <div
                    key={entry.item.id}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={ghost ? "true" : undefined}
                    onClick={pickItem("core/usage.popover", entry.item.id)}
                  >
                    <IconButton icon="retry" size={22} iconSize={12} label={t("usage.refresh_now")} onClick={() => {}} />
                  </div>
                );
              }
              if (entry.item.id === "core/usage.scale-toggle") {
                return (
                  <button
                    key={entry.item.id}
                    type="button"
                    className="uil-usage-pop-seg"
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={ghost ? "true" : undefined}
                    onClick={pickItem("core/usage.popover", entry.item.id)}
                  >
                    <span className="uil-usage-pop-seg-active">{t("usage.scale_remaining")}</span>
                    <span>{t("usage.scale_used")}</span>
                  </button>
                );
              }
              if (entry.item.id === "core/usage.view-toggle") {
                return (
                  <button
                    key={entry.item.id}
                    type="button"
                    className="uil-usage-pop-seg"
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={ghost ? "true" : undefined}
                    onClick={pickItem("core/usage.popover", entry.item.id)}
                  >
                    <span className="uil-usage-pop-seg-active">{t("usage.view_cards")}</span>
                    <span>{t("usage.view_table")}</span>
                  </button>
                );
              }
              return null;
            })}
          </div>
        </div>

        {isEntryShown(usagePinnedBarEntry) && (
          <button
            type="button"
            className="uil-usage-pop-pinned"
            data-ui-placement="core/usage.pinned-bar"
            data-ui-focused={focusedItemId === "core/usage.pinned-bar" ? "true" : undefined}
            data-ui-ghost={showHidden && usagePinnedBarEntry?.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/usage.popover", "core/usage.pinned-bar")}
          >
            <span className="truncate text-ink-3">{t("usage.pinned_summary", { count: 2 })}</span>
            <span className="shrink-0 font-medium text-accent-ink">{t("usage.reset_pinned")}</span>
          </button>
        )}

        <div className="uil-usage-pop-sample-provider">
          <div className="flex items-center justify-between gap-2 text-label font-medium text-ink">
            <span>Codex</span>
            <span className="text-submeta tabular-nums text-green">50%</span>
          </div>
          <div className="uil-usage-pop-bar">
            <span className="uil-usage-pop-bar-fill" />
          </div>
        </div>

        {(isEntryShown(usageTimelineEntry) || isEntryShown(usageUnconnectedEntry)) && (
          <div className="uil-usage-pop-footer">
            {isEntryShown(usageTimelineEntry) && (
              <button
                type="button"
                className="uil-usage-pop-disclosure"
                data-ui-placement="core/usage.reset-timeline"
                data-ui-focused={focusedItemId === "core/usage.reset-timeline" ? "true" : undefined}
                data-ui-ghost={showHidden && usageTimelineEntry?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/usage.popover", "core/usage.reset-timeline")}
              >
                <Icon name="clock" size={12} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{t("usage.timeline_title")}</span>
                <span className="shrink-0 text-submeta text-ink-3 tabular-nums">5h · 2h</span>
                <Icon name="chevronRight" size={10} className="shrink-0 text-ink-3" />
              </button>
            )}
            {isEntryShown(usageUnconnectedEntry) && (
              <button
                type="button"
                className="uil-usage-pop-disclosure"
                data-ui-placement="core/usage.unconnected"
                data-ui-focused={focusedItemId === "core/usage.unconnected" ? "true" : undefined}
                data-ui-ghost={showHidden && usageUnconnectedEntry?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/usage.popover", "core/usage.unconnected")}
              >
                <Icon name="link" size={12} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{t("usage.unconnected_title")}</span>
                <span className="shrink-0 rounded-chip bg-inset px-1.5 text-submeta text-ink-3 tabular-nums">2</span>
                <Icon name="chevronRight" size={10} className="shrink-0 text-ink-3" />
              </button>
            )}
          </div>
        )}
      </div>
    </PreviewZone>
  ) : null;

  // ── Sidebar Conversation Context Menu Preview (floats cleanly beside sidebar row when active) ──
  const convMenuPinned = sidebarConvMenuRegion.items.filter((e) => e.visibility === "pinned");
  const convMenuMore = sidebarConvMenuRegion.items.filter((e) => e.visibility === "more");
  const convMenuHidden = showHidden ? sidebarConvMenuRegion.items.filter((e) => e.visibility === "hidden") : [];
  const convMenuVisibleEntries = [...convMenuPinned, ...convMenuMore, ...convMenuHidden];
  const convMenuPreviewOverlay = activeRegionId === "core/navigation.sidebar-conversation-menu" && scene === "chat" ? (
    <PreviewZone
      regionId="core/navigation.sidebar-conversation-menu"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
      className={cx(
        "uil-conv-menu-preview",
        formFactor === "compact" && "uil-conv-menu-preview-phone",
        sidebarAsRail && formFactor === "regular" && "uil-conv-menu-preview-rail",
      )}
    >
      <div className="uil-conv-menu-preview-card" data-testid="uil-preview-conv-menu">
        {convMenuVisibleEntries.length === 0 ? (
          <div className="uil-conv-menu-preview-empty">{t("settings-ui-layout.conv_menu_preview_empty")}</div>
        ) : (
          convMenuVisibleEntries.map((entry, idx) => {
            const dividerBefore =
              (convMenuPinned.length > 0 && idx === convMenuPinned.length) ||
              (convMenuHidden.length > 0 && idx === convMenuPinned.length + convMenuMore.length) ||
              (idx > 0 && entry.item.id === "core/navigation.conversation-delete");
            const isDanger = entry.item.id === "core/navigation.conversation-delete";
            return (
              <div key={entry.item.id}>
                {dividerBefore && <div className="uil-conv-menu-preview-div" aria-hidden="true" />}
                <button
                  type="button"
                  className={cx("uil-conv-menu-preview-row", isDanger && "uil-conv-menu-preview-danger")}
                  data-ui-placement={entry.item.id}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/navigation.sidebar-conversation-menu", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={13} className="shrink-0" />
                  <span className="min-w-0 flex-1 truncate">{t(entry.item.titleKey)}</span>
                </button>
              </div>
            );
          })
        )}
      </div>
    </PreviewZone>
  ) : null;

  const inboxDetailCard = (
    <PreviewZone
      regionId="core/inbox.detail-toolbar"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
      className="flex min-w-0 flex-1 flex-col gap-3 rounded-card border border-line bg-surface p-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line pb-2">
        <span className="truncate text-meta font-semibold text-ink">{t("settings-ui-layout.sample_inbox_title_1")}</span>
        <div className="flex flex-wrap items-center gap-1">
          {inboxDetailSplit.exposed.map((entry) => (
            <button
              key={entry.item.id}
              type="button"
              className="uil-preview-action-btn"
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/inbox.detail-toolbar", entry.item.id)}
            >
              <Icon name={entry.item.icon} size={12} />
              <span>{t(entry.item.titleKey)}</span>
            </button>
          ))}
          {inboxDetailMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={24}
                iconSize={13}
                active={Boolean(inboxDetailMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/inbox.detail-toolbar", null);
                  inboxDetailMoreMenu.open(e);
                }}
              />
              {inboxDetailMoreMenu.anchor && (
                <Menu
                  anchor={inboxDetailMoreMenu.anchor}
                  onClose={inboxDetailMoreMenu.close}
                  align="right"
                  width={196}
                  items={inboxDetailMoreItems}
                />
              )}
            </>
          )}
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 text-label text-ink-2">
        <span className="min-w-0 flex-1">{t("settings-ui-layout.sample_assistant_lead")}</span>
        <div className="flex items-center gap-1">
          {inboxDetailStatusEntry && (inboxDetailStatusEntry.visibility !== "hidden" || showHidden) && (
            <button
              type="button"
              className="uil-preview-action-btn"
              data-ui-placement={inboxDetailStatusEntry.item.id}
              data-ui-focused={focusedItemId === inboxDetailStatusEntry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && inboxDetailStatusEntry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/inbox.detail-toolbar", inboxDetailStatusEntry.item.id)}
            >
              <Icon name={inboxDetailStatusEntry.item.icon} size={12} />
              <span>{t(inboxDetailStatusEntry.item.titleKey)}</span>
            </button>
          )}
          {inboxDetailQuoteEntry && (inboxDetailQuoteEntry.visibility !== "hidden" || showHidden) && (
            <button
              type="button"
              className="uil-preview-action-btn"
              data-ui-placement={inboxDetailQuoteEntry.item.id}
              data-ui-focused={focusedItemId === inboxDetailQuoteEntry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && inboxDetailQuoteEntry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/inbox.detail-toolbar", inboxDetailQuoteEntry.item.id)}
            >
              <Icon name={inboxDetailQuoteEntry.item.icon} size={12} />
              <span>{t(inboxDetailQuoteEntry.item.titleKey)}</span>
            </button>
          )}
        </div>
      </div>

      {inboxReplyProtected && (
        <div className="mt-auto flex items-center justify-between gap-2 rounded-control border border-line bg-inset px-2.5 py-1.5">
          <span className="truncate text-label text-ink-3">{t("settings-ui-layout.sample_inbox_reply_placeholder")}</span>
          <button
            type="button"
            className="uil-preview-action-btn"
            data-ui-placement={inboxReplyProtected.item.id}
            data-ui-protected="true"
            data-ui-focused={focusedItemId === inboxReplyProtected.item.id ? "true" : undefined}
            onClick={pickItem("core/inbox.detail-toolbar", inboxReplyProtected.item.id)}
          >
            <Icon name={inboxReplyProtected.item.icon} size={12} />
            <span>{t(inboxReplyProtected.item.titleKey)}</span>
          </button>
        </div>
      )}
    </PreviewZone>
  );

  const inboxPane = (
    <div className="uil-real-inbox-pane" data-testid="uil-preview-inbox">
      {formFactor === "regular" ? (
        <div className="grid min-h-0 flex-1 grid-cols-2 gap-3">
          {inboxListCard}
          {inboxDetailCard}
        </div>
      ) : activeRegionId === "core/inbox.detail-toolbar" ? (
        inboxDetailCard
      ) : (
        inboxListCard
      )}
    </div>
  );

  // ── Overview Scene Preview (`core/overview.header` + live `core/overview.cards-and-sections`) ──
  const overviewMetricKeyFor = (id: string): string => {
    switch (id) {
      case "core/overview.computers":
        return "settings-ui-layout.sample_overview_computers_metric";
      case "core/overview.tokens":
        return "settings-ui-layout.sample_overview_tokens_metric";
      case "core/overview.knowledge":
        return "settings-ui-layout.sample_overview_knowledge_metric";
      default:
        return "settings-ui-layout.sample_overview_persona_metric";
    }
  };
  const visibleOverviewCards = overviewCardsRegion.items.filter(
    (entry) => entry.visibility !== "hidden" || showHidden,
  );
  const overviewPane = (
    <div className="uil-real-overview-pane" data-testid="uil-preview-overview">
      <PreviewZone
        regionId="core/overview.header"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="uil-real-overview-head flex flex-wrap items-center justify-between gap-2"
      >
        <div className="flex min-w-0 flex-col gap-0.5">
          <h3 className="m-0 text-base font-semibold text-ink">{t("settings-ui-layout.overview_preview_greeting")}</h3>
          <p className="m-0 text-label text-ink-2">{t("settings-ui-layout.overview_preview_summary")}</p>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          {overviewHeaderRegion.items
            .filter((e) => e.visibility !== "hidden" || showHidden)
            .map((entry) => (
              <button
                key={entry.item.id}
                type="button"
                className="uil-preview-action-btn"
                data-ui-placement={entry.item.id}
                data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/overview.header", entry.item.id)}
              >
                <Icon name={entry.item.icon} size={12} />
                <span>{t(entry.item.titleKey)}</span>
              </button>
            ))}
        </div>
      </PreviewZone>
      <PreviewZone
        regionId="core/overview.cards-and-sections"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="uil-overview-cards-grid"
      >
        {visibleOverviewCards.length === 0 ? (
          <div className="uil-overview-preview-empty">{t("settings-ui-layout.overview_preview_empty")}</div>
        ) : (
          visibleOverviewCards.map((entry) => (
            <button
              key={entry.item.id}
              type="button"
              className="uil-overview-preview-card"
              data-ui-placement={entry.item.id}
              data-overview-preview-card={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/overview.cards-and-sections", entry.item.id)}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-2">
                  <Icon name={entry.item.icon} size={14} className="shrink-0 text-ink-2" />
                  <span className="truncate text-meta font-semibold text-ink">{t(entry.item.titleKey)}</span>
                </div>
                <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
              </div>
              <div className="text-label font-medium text-ink-2">{t(overviewMetricKeyFor(entry.item.id))}</div>
              <div className="text-submeta text-ink-3">{t(entry.item.descKey)}</div>
            </button>
          ))
        )}
      </PreviewZone>
    </div>
  );

  // ── Tasks Scene Preview (`core/tasks.board-toolbar` + `core/tasks.detail-toolbar`) ──
  const tasksDetailHeaderCandidates = tasksDetailRegion.items.filter(
    (e) =>
      !e.item.hostProtected &&
      e.item.id !== "core/tasks.open-deliverables" &&
      e.item.id !== "core/tasks.watch-info",
  );
  const tasksDetailSplit = visibleForBar(tasksDetailHeaderCandidates, showHidden);
  const tasksDetailMoreItems = makeMenuItems(
    "core/tasks.detail-toolbar",
    tasksDetailSplit.overflow,
    onSelectItem,
    tasksDetailMoreMenu.anchor,
  );
  const tasksDeliverablesEntry = tasksDetailRegion.items.find((e) => e.item.id === "core/tasks.open-deliverables");
  const tasksWatchInfoEntry = tasksDetailRegion.items.find((e) => e.item.id === "core/tasks.watch-info");
  const tasksDoneProtected = tasksDetailRegion.items.find((e) => e.item.id === "protected/tasks.toggle-done");

  const tasksBoardCard = (
    <div className="flex min-w-0 flex-1 flex-col gap-3">
      <PreviewZone
        regionId="core/tasks.board-toolbar"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-line bg-surface px-3 py-2"
      >
        <span className="text-meta font-semibold text-ink">{t("settings-ui-layout.scene_tasks")}</span>
        <div className="flex flex-wrap items-center gap-1">
          {tasksBoardRegion.items
            .filter((e) => e.visibility !== "hidden" || showHidden)
            .map((entry) => (
              <button
                key={entry.item.id}
                type="button"
                className="uil-preview-action-btn"
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/tasks.board-toolbar", entry.item.id)}
              >
                <Icon name={entry.item.icon} size={12} />
                <span>{t(entry.item.titleKey)}</span>
              </button>
            ))}
        </div>
      </PreviewZone>
      <div className="uil-real-inbox-list">
        <div className="uil-real-inbox-card">
          <div className="flex items-center justify-between gap-2">
            <span className="text-meta font-medium text-ink">{t("settings-ui-layout.sample_header_title")}</span>
            <Pill tone="accent">Active</Pill>
          </div>
          <span className="text-label text-ink-2">{t("settings-ui-layout.sample_assistant_bullet_1")}</span>
        </div>
      </div>
    </div>
  );

  const tasksDetailCard = (
    <PreviewZone
      regionId="core/tasks.detail-toolbar"
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      onSelectZone={onSelectZone}
      className="flex min-w-0 flex-1 flex-col gap-3 rounded-card border border-line bg-surface p-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line pb-2">
        <span className="truncate text-meta font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</span>
        <div className="flex flex-wrap items-center gap-1">
          {tasksDoneProtected && (
            <button
              type="button"
              className="uil-preview-action-btn"
              data-ui-placement={tasksDoneProtected.item.id}
              data-ui-protected="true"
              data-ui-focused={focusedItemId === tasksDoneProtected.item.id ? "true" : undefined}
              onClick={pickItem("core/tasks.detail-toolbar", tasksDoneProtected.item.id)}
            >
              <Icon name={tasksDoneProtected.item.icon} size={12} />
              <span>{t(tasksDoneProtected.item.titleKey)}</span>
            </button>
          )}
          {tasksDetailSplit.exposed.map((entry) => (
            <button
              key={entry.item.id}
              type="button"
              className="uil-preview-action-btn"
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/tasks.detail-toolbar", entry.item.id)}
            >
              <Icon name={entry.item.icon} size={12} />
              <span>{t(entry.item.titleKey)}</span>
            </button>
          ))}
          {tasksDetailMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={24}
                iconSize={13}
                active={Boolean(tasksDetailMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/tasks.detail-toolbar", null);
                  tasksDetailMoreMenu.open(e);
                }}
              />
              {tasksDetailMoreMenu.anchor && (
                <Menu
                  anchor={tasksDetailMoreMenu.anchor}
                  onClose={tasksDetailMoreMenu.close}
                  align="right"
                  width={196}
                  items={tasksDetailMoreItems}
                />
              )}
            </>
          )}
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-1.5">
        {tasksDeliverablesEntry && (tasksDeliverablesEntry.visibility !== "hidden" || showHidden) && (
          <button
            type="button"
            className="uil-preview-action-btn"
            data-ui-placement={tasksDeliverablesEntry.item.id}
            data-ui-focused={focusedItemId === tasksDeliverablesEntry.item.id ? "true" : undefined}
            data-ui-ghost={showHidden && tasksDeliverablesEntry.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/tasks.detail-toolbar", tasksDeliverablesEntry.item.id)}
          >
            <Icon name={tasksDeliverablesEntry.item.icon} size={12} />
            <span>{t(tasksDeliverablesEntry.item.titleKey)}</span>
          </button>
        )}
        {tasksWatchInfoEntry && (tasksWatchInfoEntry.visibility !== "hidden" || showHidden) && (
          <button
            type="button"
            className="uil-preview-action-btn"
            data-ui-placement={tasksWatchInfoEntry.item.id}
            data-ui-focused={focusedItemId === tasksWatchInfoEntry.item.id ? "true" : undefined}
            data-ui-ghost={showHidden && tasksWatchInfoEntry.visibility === "hidden" ? "true" : undefined}
            onClick={pickItem("core/tasks.detail-toolbar", tasksWatchInfoEntry.item.id)}
          >
            <Icon name={tasksWatchInfoEntry.item.icon} size={12} />
            <span>{t(tasksWatchInfoEntry.item.titleKey)}</span>
          </button>
        )}
      </div>
    </PreviewZone>
  );

  const tasksPane = (
    <div className="uil-real-inbox-pane" data-testid="uil-preview-tasks">
      {formFactor === "regular" ? (
        <div className="grid min-h-0 flex-1 grid-cols-2 gap-3">
          {tasksBoardCard}
          {tasksDetailCard}
        </div>
      ) : activeRegionId === "core/tasks.detail-toolbar" ? (
        tasksDetailCard
      ) : (
        tasksBoardCard
      )}
    </div>
  );

  // ── Agents & Workspaces Scene Preview (pure, zero side effects) ──
  const renderAgentsChipGroup = (region: ResolvedWorkbenchRegion | undefined) => {
    if (!region) return null;
    const shown = region.items.filter((e) => e.visibility !== "hidden" || showHidden);
    return (
      <PreviewZone
        regionId={region.region.id}
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className="flex flex-col gap-1.5 rounded-card border border-line bg-surface p-3 shadow-card"
      >
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-label font-semibold text-ink">
            <Icon name={region.region.icon} size={13} className="shrink-0 text-ink-3" />
            <span>{t(region.region.titleKey)}</span>
          </div>
          <span className="text-submeta text-ink-3 tabular-nums">{shown.length}</span>
        </div>
        <div className="flex flex-wrap items-center gap-1">
          {shown.map((entry) => (
            <button
              key={entry.item.id}
              type="button"
              className="uil-preview-action-btn"
              data-ui-placement={entry.item.id}
              data-ui-protected={entry.item.hostProtected ? "true" : undefined}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem(region.region.id, entry.item.id)}
            >
              <Icon name={entry.item.icon} size={12} />
              <span>{t(entry.item.titleKey)}</span>
            </button>
          ))}
        </div>
      </PreviewZone>
    );
  };

  const agentsPane = (
    <div className="uil-real-inbox-pane" data-testid="uil-preview-agents">
      <div className="flex flex-col gap-2.5 overflow-y-auto">
        {renderAgentsChipGroup(agentsDirRegion)}
        {renderAgentsChipGroup(agentsRowMenuRegion)}
        {renderAgentsChipGroup(agentsWorktreeRegion)}
        {renderAgentsChipGroup(agentsHistoryRegion)}
        {renderAgentsChipGroup(agentsBoardRegion)}
      </div>
    </div>
  );

  // Desktop Files mirrors real Persona 3-column coexistence: [ Sidebar | Chat | Right FileView SidePanel ].
  const mainScene =
    scene === "files"
      ? formFactor === "regular"
        ? (
          <>
            {chatPane}
            <aside className="uil-real-sidepanel" data-side-panel="" data-testid="uil-real-file-sidepanel">
              {filePanelBody}
            </aside>
          </>
        )
        : <div className="uil-real-phone-file">{filePanelBody}</div>
      : scene === "terminal"
        ? terminalPane
        : scene === "inbox"
          ? inboxPane
          : scene === "overview"
            ? overviewPane
            : scene === "tasks"
              ? tasksPane
            : scene === "agents"
              ? agentsPane
              : chatPane;

  if (formFactor === "regular") {
    return (
      <div className="uil-real-desktop-shell">
        {sidebarPreview}
        {mainScene}
        {convMenuPreviewOverlay}
        {hoverCardPreviewOverlay}
        {usagePopoverPreviewOverlay}
      </div>
    );
  }

  // Phone perspective: authentic 390×844 shell with real PhoneTabBarView.
  const showMessagesTab = phoneTabsRegion.items.some(
    (e) => e.item.id === "core/navigation.phone-messages" && e.visibility === "pinned",
  );
  const showExternalTab = phoneTabsRegion.items.some(
    (e) => e.item.id === "core/navigation.phone-external-chats" && e.visibility === "pinned",
  );

  return (
    <div className="uil-phone-frame">
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">{mainScene}</div>
      {convMenuPreviewOverlay}
      {hoverCardPreviewOverlay}
      {usagePopoverPreviewOverlay}
      <PreviewZone
        regionId="core/navigation.mobile-tab-bar"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
        className={cx(phoneTabsRegion.variant === "icon-only" && "uil-phone-tabs-icon-only")}
      >
        <div
          onClick={(e) => {
            e.preventDefault();
            e.stopPropagation();
            const link = (e.target as HTMLElement | null)?.closest("a");
            if (!link) {
              onSelectZone("core/navigation.mobile-tab-bar", e.currentTarget);
              return;
            }
            const hrefVal = link.getAttribute("href") ?? "";
            const mappedId = hrefVal.includes("agent")
              ? "protected/phone.agents"
              : hrefVal.includes("messages")
                ? "core/navigation.phone-messages"
                : hrefVal.includes("external")
                  ? "core/navigation.phone-external-chats"
                  : hrefVal.includes("settings")
                    ? "protected/phone.settings"
                    : "protected/phone.assistant";
            onSelectItem("core/navigation.mobile-tab-bar", mappedId, link);
          }}
        >
          <PhoneTabBarView
            tab="assistant"
            waiting={2}
            showMessages={showMessagesTab}
            showExternal={showExternalTab}
            onNavigate={(e) => e.preventDefault()}
          />
        </div>
      </PreviewZone>
    </div>
  );
}
