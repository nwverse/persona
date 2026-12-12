// Settings v2 › Interface Layout Workbench (#28869 Phase 2-a2).
// Official production workbench backed directly by ui-placements-client.ts, ui-placements-edits.ts,
// ui-placements-projection.ts, ui-placements-registry.ts, and sidebar-pages.ts (zero fake writes,
// zero double writes, zero preview side effects).
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { enabledNavItems, useModuleStates } from "../../core/module-host";
import { formatLocale, t } from "../../i18n";
import { useLoadedArtifactsEnabled } from "../../lib/artifacts-availability";
import { useLoadedExtensionSlot } from "../../lib/extension-slots";
import { colorOf, type UIColor } from "../../lib/extension-ui-colors";
import { useChosenManager, useShownManager } from "../../lib/manager-choice";
import { currentRoster, managerOf, onRoster } from "../../lib/managers";
import { useMessagesHome } from "../../lib/messages-home";
import { getOverviewPrefs, saveOverview, useOverviewPrefs } from "../../lib/overview-cards";
import { extensionNavKey, NAV_PAGES } from "../../lib/persona-nav";
import { parse } from "../../lib/router";
import { useSavedPromptRowSnapshot } from "../../lib/saved-prompt-rows";
import type { SettingsV2Route } from "../../lib/settings/compat-routes";
import { isProtectedNavPage, useHiddenNavPages } from "../../lib/sidebar-display";
import { BUILTIN_PAGE_COLORS, useSidebarIconMode } from "../../lib/sidebar-icons";
import {
  addPageGroup,
  arrangeSections,
  chosen,
  getSidebarPrefs,
  movePage,
  removePageGroup,
  renamePageGroup,
  resetSidebarPrefs,
  restoreSidebarPrefs,
  useSidebarPrefs,
} from "../../lib/sidebar-pages";
import { useLoadedStarredCount, useStarredSetting } from "../../lib/starred-summary";
import { useStore } from "../../lib/store";
import { PERSONAL_TODOS_PAGE, useTodosSplitReadOnly } from "../../lib/todos-split";
import { useLoadedWorkspaceBoardEnabled } from "../../lib/workspace-board-setting";
import {
  patchPrivateUIPlacements,
  patchPublicUIPlacements,
  usePrivateUIPlacements,
  usePrivateUIPlacementsReadOnly,
  usePublicUIPlacements,
  usePublicUIPlacementsReadOnly,
  type PrivatePlacementPatchResult,
  type PublicPlacementPatchResult,
} from "../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../lib/ui-placements-edits";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  uIPlacementID,
  uIPlacementRegionID,
  type UIPlacementID,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import { toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { scrollBehavior } from "../../ui/stream/motion";
import { arrangePageList, MORE_GROUP, movePageIn } from "../SidebarPageList";
import type { NavPage } from "../SidebarParts";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../chat/composer-saved-prompt-placements";
import { navIcon, pageRoute } from "../extensions/ExtensionSlots";
import { setTheme, useTheme } from "../theme";
import {
  DESKTOP_BASE_H,
  DESKTOP_BASE_W,
  InterfaceLayoutPreview,
  navPagePlacementId,
  parseNavPagePlacementId,
  PHONE_BASE_H,
  PHONE_BASE_W,
} from "./InterfaceLayoutPreview";
import {
  getWorkbenchItem,
  getWorkbenchRegion,
  OVERVIEW_SECTION_BY_PLACEMENT_ID,
  SIDEBAR_PAGE_MANAGEMENT,
  WORKBENCH_DOMAINS,
  WORKBENCH_REGIONS,
  type WorkbenchManagementLink,
  type WorkbenchPlatform,
  type WorkbenchRegionDef,
  type WorkbenchScene,
  type WorkbenchVariantDef,
} from "./interface-layout-catalog";
import {
  buildAdoptAndReorderOps,
  buildAdoptEntryOps,
  buildCopyScopeBatch,
  buildOverviewMovePrefs,
  buildOverviewResetPrefs,
  buildOverviewStepPrefs,
  buildOverviewVisibilityPrefs,
  buildReorderOps,
  buildResetRegionOps,
  buildScopeResetPlan,
  buildSetVariantOp,
  COPY_TARGET_OPTIONS,
  hasRecommendedPrivateSavedPrompts,
  resolveEffectiveScope,
  resolveOverviewWorkbenchRegion,
  resolvePrivateSavedPromptsRegion,
  resolveWorkbenchRegion,
  type ResolvedSavedPromptPlacement,
  type ResolvedWorkbenchItem,
  type ResolvedWorkbenchRegion,
  type TargetScopeMode,
} from "./interface-layout-model";
import {
  buildPrivateRollbackOps,
  buildRollbackOps,
  canonicalizeOverviewPrefs,
  canonicalizeSidebarPrefs,
  captureLayoutHistoryPayload,
  fingerprintLayoutPayload,
  layoutHistoryStore,
  type LayoutHistoryEntry,
  type LayoutHistoryPayload,
  type LayoutSnapshotReason,
} from "./interface-layout-history";
import "./interface-layout.css";

export interface InterfaceLayoutPageProps {
  onNavigate?: (
    route: SettingsV2Route,
    opts?: { returnToLayout?: { sourceLabel: string } },
  ) => void;
}

interface FloatBarState {
  regionId: string;
  itemId: string;
  anchor: HTMLElement;
}

interface RegionPopoverState {
  regionId: string;
  anchor: HTMLElement;
}

interface FloatBarCoords {
  left: number;
  top: number;
}

type FeedFilter = "all" | "navigation" | "chat" | "workspace" | "agents" | "modified" | "hidden";

const EMBEDDED_DESKTOP_MAX_SCALE = 0.64;
const EMBEDDED_PHONE_MAX_HEIGHT = 430;
const FULLSCREEN_MAX_SCALE = 0.88;
const MIN_SCALE = 0.34;
const MAX_SCALE = 1.0;
const ZOOM_STEP = 0.06;

const PUBLIC_WORKBENCH_REGION_IDS = new Set<string>(
  WORKBENCH_REGIONS.filter((region) => region.owner === "ui_placements").map((region) => region.id),
);

function historyReasonLabel(reason: LayoutSnapshotReason): string {
  switch (reason) {
    case "pre_edit":
      return t("settings-ui-layout.history_reason_pre_edit");
    case "settled":
      return t("settings-ui-layout.history_reason_settled");
    case "before_restore":
      return t("settings-ui-layout.history_reason_before_restore");
    case "before_rollback":
      return t("settings-ui-layout.history_reason_before_rollback");
  }
}

function formatHistoryRelativeTime(createdAt: number, nowMs: number): string {
  const diffSec = Math.max(0, Math.floor((nowMs - createdAt) / 1000));
  if (diffSec < 60) return t("settings-ui-layout.history_time_just_now");
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return t("settings-ui-layout.history_time_minutes_ago", { count: diffMin });
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return t("settings-ui-layout.history_time_hours_ago", { count: diffHr });
  const diffDays = Math.floor(diffHr / 24);
  return t("settings-ui-layout.history_time_days_ago", { count: diffDays });
}

function formatHistoryExactTime(createdAt: number, nowMs: number): { short: string; full: string } {
  const date = new Date(createdAt);
  const nowDate = new Date(nowMs);
  const sameDay =
    date.getFullYear() === nowDate.getFullYear() &&
    date.getMonth() === nowDate.getMonth() &&
    date.getDate() === nowDate.getDate();
  try {
    const loc = formatLocale();
    const short = new Intl.DateTimeFormat(
      loc,
      sameDay
        ? { hour: "2-digit", minute: "2-digit", hour12: false }
        : { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hour12: false },
    ).format(date);
    const full = new Intl.DateTimeFormat(loc, {
      year: "numeric",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    }).format(date);
    return { short, full };
  } catch {
    const iso = date.toISOString();
    return { short: iso.slice(11, 16), full: iso };
  }
}

function formatHistorySummary(entry: LayoutHistoryEntry): string {
  const parts: string[] = [];
  if (entry.summary.publicRegions > 0) {
    parts.push(
      t("settings-ui-layout.history_summary_regions", { count: entry.summary.publicRegions }),
      t("settings-ui-layout.history_summary_overrides", { count: entry.summary.publicOverrides }),
    );
  }
  if (entry.summary.hasPrivateOverrides) {
    parts.push(t("settings-ui-layout.history_summary_private"));
  }
  if (entry.summary.hasSidebarCustom) {
    parts.push(t("settings-ui-layout.history_summary_sidebar"));
  }
  if (entry.summary.hasOverviewCustom) {
    parts.push(t("settings-ui-layout.history_summary_overview"));
  }
  return parts.length > 0 ? parts.join(" · ") : t("settings-ui-layout.history_summary_default");
}

function visibilityModesFor(region: WorkbenchRegionDef): readonly UIPlacementVisibility[] {
  if (region.containerKind === "ordered_with_more") return ["pinned", "more", "hidden"];
  return ["pinned", "hidden"];
}

function visibilityLabelFor(region: WorkbenchRegionDef, mode: UIPlacementVisibility): string {
  if (region.id === "core/navigation.mobile-tab-bar") {
    return t(mode === "pinned" ? "settings-ui-layout.vis_tab_pinned" : "settings-ui-layout.vis_tab_hidden");
  }
  return t(`settings-ui-layout.vis_${mode}`);
}

function formatClients(clients: readonly WorkbenchPlatform[]): string {
  return clients.map((c) => t(`settings-ui-layout.platform_${c}`)).join(" · ");
}

function scopeLabelFor(scope: UIPlacementScope): string {
  switch (scope) {
    case "web:regular":
      return t("settings-ui-layout.scope_web_regular");
    case "web:compact":
      return t("settings-ui-layout.scope_web_compact");
    case "regular":
      return t("settings-ui-layout.scope_all_regular");
    case "compact":
      return t("settings-ui-layout.scope_all_compact");
    case "global":
      return t("settings-ui-layout.scope_global");
    default:
      return scope;
  }
}

/** Pure, side-effect-free sidebar page catalog aligned 1:1 with `SidebarParts.tsx` `useNavPages()` (zero fetches). */
function usePureSidebarPages(): NavPage[] {
  const moduleStates = useModuleStates();
  const split = useTodosSplitReadOnly();
  const todosSupported = useStore((s) => s.todosSupported);
  const messagesHome = useMessagesHome();
  const starredSupported = useStore((s) => s.features.includes("starred_messages"));
  const starredSetting = useStarredSetting();
  const loadedStars = useLoadedStarredCount(starredSupported);
  const boardEnabled = useLoadedWorkspaceBoardEnabled();
  const artifactsEnabled = useLoadedArtifactsEnabled();
  const slotManager = useChosenManager() ?? undefined;
  const extensionPages = useLoadedExtensionSlot("nav_page", slotManager);
  const colored = useSidebarIconMode() === "colored";
  const hiddenNavPages = useHiddenNavPages();

  return useMemo(() => {
    void moduleStates;
    const tint = (p: NavPage, color: UIColor | undefined): NavPage => (colored && color ? { ...p, color } : p);
    const starredOn = starredSetting && starredSupported;
    const page: Record<(typeof NAV_PAGES)[number], NavPage | false> = {
      home: { k: "home", to: { name: "home" }, icon: "grid", label: t("sidebar.nav_home"), short: t("sidebar.nav_home_short") },
      inbox: { k: "inbox", to: { name: "inbox" }, icon: "inbox", label: t("sidebar.nav_inbox"), short: t("sidebar.nav_inbox_short") },
      messages: messagesHome && { k: "messages", to: { name: "messages", path: [] }, icon: "chat", label: t("sidebar.nav_messages"), short: t("sidebar.nav_messages_short") },
      starred: starredOn && {
        k: "starred",
        to: { name: "starred" },
        icon: "star",
        label: t("starred.title"),
        badge: loadedStars || undefined,
      },
      "workspace-board": boardEnabled === true && { k: "workspace-board", to: { name: "workspace-board" }, icon: "layers", label: t("sidebar.nav_board"), short: t("sidebar.nav_board_short") },
      todos: todosSupported !== false && !split && { k: "todos", to: { name: "todos" }, icon: "todo", label: t("sidebar.nav_todos") },
      tasks: split && { k: "tasks", to: { name: "tasks" }, icon: "target", label: t("sidebar.nav_tasks"), top: true },
      routines: { k: "routines", to: { name: "routines" }, icon: "clock", label: t("sidebar.nav_routines"), short: t("sidebar.nav_routines_short") },
      kb: { k: "kb", to: { name: "kb" }, icon: "book", label: t("sidebar.nav_kb"), short: t("sidebar.nav_kb_short") },
      machines: { k: "machines", to: { name: "machines" }, icon: "machine", label: t("sidebar.nav_machines"), short: t("sidebar.nav_machines_short") },
      "review-center": {
        k: "review-center",
        to: { name: "review-center" },
        icon: "read",
        label: t("review-sharing.nav_title"),
        short: t("review-sharing.nav_title"),
      },
      published: artifactsEnabled === true && { k: "published", to: { name: "published" }, icon: "web", label: t("sidebar.nav_published"), short: t("sidebar.nav_published_short") },
      terminal: false,
      settings: { k: "settings", to: { name: "settings" }, icon: "gear", label: t("sidebar.nav_settings") },
    };

    const modulePages = enabledNavItems()
      .filter((m) => split || m.key !== PERSONAL_TODOS_PAGE)
      .map((m) => ((NAV_PAGES as readonly string[]).includes(m.after) && m.after !== "settings" ? m : { ...m, after: "terminal" }));

    const all = NAV_PAGES.flatMap((k): NavPage[] => [
      ...(k === "settings"
        ? extensionPages.map((u) => {
            const key = extensionNavKey(u.extension, u.id);
            return tint(
              {
                k: key,
                to: pageRoute(u.extension, u.id),
                icon: navIcon(u.icon),
                label: u.title,
                group: u.group,
              },
              colorOf(u.icon_color),
            );
          })
        : []),
      ...(page[k]
        ? [
            tint(
              page[k],
              k === "terminal" || k === "starred" || k === "review-center" || k === "published"
                ? undefined
                : BUILTIN_PAGE_COLORS[k],
            ),
          ]
        : []),
      ...modulePages
        .filter((m) => m.after === k)
        .map((m) =>
          tint(
            {
              k: m.key,
              to: parse(m.path),
              icon: m.icon,
              label: m.label(),
              short: m.short?.(),
              ...(split && m.key === PERSONAL_TODOS_PAGE && { top: true }),
            },
            m.color,
          ),
        ),
    ]);

    return hiddenNavPages.size === 0
      ? all
      : all.filter((p) => !hiddenNavPages.has(p.k) || isProtectedNavPage(p.k));
  }, [
    artifactsEnabled,
    boardEnabled,
    colored,
    extensionPages,
    hiddenNavPages,
    loadedStars,
    messagesHome,
    moduleStates,
    split,
    starredSetting,
    starredSupported,
    todosSupported,
  ]);
}

function VariantThumb({ kind }: { kind: WorkbenchVariantDef["thumb"] }) {
  return (
    <span className="uil-style-thumb" data-thumb={kind} aria-hidden="true">
      {kind === "rail" ? (
        <>
          <span className="uil-th-rail" />
          <span className="uil-th-body" />
        </>
      ) : kind === "pill" ? (
        <span className="uil-th-pill" />
      ) : kind === "compact" ? (
        <>
          <span className="uil-th-bar uil-th-bar-slim" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      ) : kind === "enhanced" ? (
        <>
          <span className="uil-th-bar uil-th-bar-accent" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      ) : (
        <>
          <span className="uil-th-bar" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      )}
    </span>
  );
}

export function InterfaceLayoutPage({ onNavigate }: InterfaceLayoutPageProps) {
  const snapshot = usePublicUIPlacements();
  const readOnlyReason = usePublicUIPlacementsReadOnly();
  const privateSnapshot = usePrivateUIPlacements();
  const privateReadOnlyReason = usePrivateUIPlacementsReadOnly();
  const sidebarPrefs = useSidebarPrefs();
  const overviewPrefs = useOverviewPrefs();
  const roster = useSyncExternalStore(onRoster, currentRoster);
  const shownManagerId = useShownManager();
  const assistantName = managerOf(roster, shownManagerId)?.name || "Persona";
  const liveTheme = useTheme();
  const previewDark =
    liveTheme === "dark" ||
    (liveTheme === "system" &&
      typeof document !== "undefined" &&
      document.documentElement.classList.contains("dark"));

  const [formFactor, setFormFactor] = useState<UIPlacementFormFactor>(() =>
    typeof window !== "undefined" && window.innerWidth > 0 && window.innerWidth < 768 ? "compact" : "regular",
  );
  const [scopeMode, setScopeMode] = useState<TargetScopeMode>("client");
  const [scene, setScene] = useState<WorkbenchScene>("chat");
  const [fullscreen, setFullscreen] = useState(false);
  const [inspectorOpen, setInspectorOpen] = useState(true);
  const [deckTab, setDeckTab] = useState<"current" | "all">("current");
  const [deckFilter, setDeckFilter] = useState<"all" | "hidden">("all");
  const [feedFilter, setFeedFilter] = useState<FeedFilter>("all");
  const [showHidden, setShowHidden] = useState(false);
  const [locateOpen, setLocateOpen] = useState(false);
  const [scopeMenuOpen, setScopeMenuOpen] = useState(false);
  const [copyMenuOpen, setCopyMenuOpen] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [historyAlignRight, setHistoryAlignRight] = useState(false);
  const [confirmClearHistory, setConfirmClearHistory] = useState(false);
  const [restoringHistoryId, setRestoringHistoryId] = useState<string | null>(null);
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [restoreAlignRight, setRestoreAlignRight] = useState(false);
  const [restoreIncludePrivate, setRestoreIncludePrivate] = useState(false);
  const [restoreIncludeSidebar, setRestoreIncludeSidebar] = useState(false);
  const [restoreIncludeOverview, setRestoreIncludeOverview] = useState(false);
  const [restoringAll, setRestoringAll] = useState(false);
  const [, setHistoryClockTick] = useState(0);
  const [openInfoRegionId, setOpenInfoRegionId] = useState<string | null>(null);
  const [activeRegionId, setActiveRegionId] = useState<string>("core/conversation.header");
  const [focusedItemId, setFocusedItemId] = useState<string | null>(null);
  const [floatBar, setFloatBar] = useState<FloatBarState | null>(null);
  const [floatCoords, setFloatCoords] = useState<FloatBarCoords | null>(null);
  const [regionPopover, setRegionPopover] = useState<RegionPopoverState | null>(null);
  const [regionPopoverCoords, setRegionPopoverCoords] = useState<FloatBarCoords | null>(null);
  const [customScale, setCustomScale] = useState<number | null>(null);
  const [stageBox, setStageBox] = useState<{ width: number; height: number }>({ width: 1080, height: 760 });
  const [saving, setSaving] = useState(false);
  const [conflictNotice, setConflictNotice] = useState<string | null>(null);
  const [privateSaving, setPrivateSaving] = useState(false);
  const [privateConflictNotice, setPrivateConflictNotice] = useState<string | null>(null);

  // Drag-and-drop state
  const [dragId, setDragId] = useState<string | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; pos: "before" | "after" } | null>(null);
  const [dropGroupId, setDropGroupId] = useState<string | null>(null);

  // Sidebar navigation group create & rename state
  const [creatingGroup, setCreatingGroup] = useState(false);
  const [newGroupName, setNewGroupName] = useState("");
  const [renamingGroupId, setRenamingGroupId] = useState<string | null>(null);
  const [renameGroupValue, setRenameGroupValue] = useState("");

  const workbenchRef = useRef<HTMLDivElement>(null);
  const stageViewportRef = useRef<HTMLDivElement>(null);
  const locateRef = useRef<HTMLDivElement>(null);
  const scopeRef = useRef<HTMLDivElement>(null);
  const copyRef = useRef<HTMLDivElement>(null);
  const historyRef = useRef<HTMLDivElement>(null);
  const restoreRef = useRef<HTMLDivElement>(null);
  const floatBarRef = useRef<HTMLDivElement>(null);
  const regionPopoverRef = useRef<HTMLDivElement>(null);
  const feedCardRefs = useRef<Map<string, HTMLElement | null>>(new Map());

  const effectiveScope = useMemo(
    () => resolveEffectiveScope(formFactor, scopeMode),
    [formFactor, scopeMode],
  );
  const explicitPatchScope = scopeMode === "client" ? undefined : scopeMode;

  const publicWritable = !readOnlyReason && Boolean(snapshot);
  const privateWritable =
    !privateReadOnlyReason &&
    Boolean(privateSnapshot) &&
    privateSnapshot?.layout.owner.manager_id === shownManagerId;
  const canWritePlacements = publicWritable && !saving && !restoringAll && restoringHistoryId === null;
  const canWritePrivate = privateWritable && !privateSaving && !restoringAll && restoringHistoryId === null;

  useEffect(() => {
    setPrivateConflictNotice(null);
  }, [shownManagerId]);

  const hasPrivateRecommendations = useMemo(
    () => hasRecommendedPrivateSavedPrompts(privateSnapshot, effectiveScope, shownManagerId),
    [privateSnapshot, effectiveScope, shownManagerId],
  );
  const savedPromptCatalog = useSavedPromptRowSnapshot(hasPrivateRecommendations);
  const privateResolved = useMemo(
    () => resolvePrivateSavedPromptsRegion(privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId),
    [privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId],
  );
  const previewPinnedSavedPrompts = useMemo(
    () =>
      privateResolved.items
        .filter((entry) => entry.visibility === "pinned")
        .map((entry) => ({ id: entry.id, name: entry.name || entry.promptId })),
    [privateResolved.items],
  );
  const savedPromptsManagementLink = useMemo<WorkbenchManagementLink>(
    () => ({
      labelKey: "settings-ui-layout.item_saved_prompts",
      targetNameKey: "settings-ui-layout.item_saved_prompts",
      route: { category: "skills", anchor: "saved-prompts" },
      assistantScoped: true,
    }),
    [],
  );

  // Real sidebar-pages.ts arrangement (zero network fetches, zero double write).
  const purePages = usePureSidebarPages();
  const navArrangement = useMemo(() => {
    const { sections, more, keys } = arrangeSections(purePages, sidebarPrefs);
    return arrangePageList(sections, more, keys);
  }, [purePages, sidebarPrefs]);

  const navGroupOptions = useMemo(
    () => [
      { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false },
      ...navArrangement.groups.map((g) => ({
        id: g.id,
        label: g.title || g.id,
        custom: g.id.startsWith("u:"),
      })),
      { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false },
    ],
    [navArrangement.groups],
  );

  const navPageGroupOf = useCallback(
    (pageKey: string): string => {
      if (navArrangement.more.some((p) => p.k === pageKey)) return MORE_GROUP;
      const grp = navArrangement.groups.find((g) => g.pages.some((p) => p.k === pageKey));
      return grp ? grp.id : "";
    },
    [navArrangement],
  );

  const sidebarNavModified = useMemo(() => chosen(sidebarPrefs), [sidebarPrefs]);

  // Project all workbench regions against canonical PublicPlacements, sidebar-pages.ts, and overview-cards.ts.
  const resolvedRegions = useMemo<ResolvedWorkbenchRegion[]>(
    () =>
      WORKBENCH_REGIONS.map((region) => {
        if (region.id === "core/overview.cards-and-sections") {
          return resolveOverviewWorkbenchRegion(region, overviewPrefs);
        }
        const res = resolveWorkbenchRegion(region, snapshot, effectiveScope, formFactor);
        if (region.id === "core/navigation.sidebar-pages") {
          return { ...res, modified: sidebarNavModified };
        }
        return res;
      }),
    [effectiveScope, formFactor, overviewPrefs, sidebarNavModified, snapshot],
  );

  const overviewModified = useMemo(
    () => resolvedRegions.find((r) => r.region.id === "core/overview.cards-and-sections")?.modified ?? false,
    [resolvedRegions],
  );

  const regionsById = useMemo(
    () => new Map<string, ResolvedWorkbenchRegion>(resolvedRegions.map((r) => [r.region.id, r])),
    [resolvedRegions],
  );

  const activeResolved = useMemo(
    () => regionsById.get(activeRegionId) ?? resolvedRegions[0]!,
    [activeRegionId, regionsById, resolvedRegions],
  );
  const activeRegion = activeResolved.region;

  // Local Layout History snapshot, fingerprint, and anti-churn session lifecycle (per scope).
  const currentPayload = useMemo(
    () =>
      captureLayoutHistoryPayload({
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs,
        overviewPrefs,
      }),
    [effectiveScope, overviewPrefs, privateSnapshot, shownManagerId, sidebarPrefs, snapshot],
  );
  const currentPayloadFingerprint = useMemo(
    () => fingerprintLayoutPayload(currentPayload),
    [currentPayload],
  );
  const historyEntries = useSyncExternalStore(
    layoutHistoryStore.subscribe,
    () => layoutHistoryStore.getEntries(effectiveScope),
    () => layoutHistoryStore.getEntries(effectiveScope),
  );
  const latestSessionRef = useRef<{ scope: string; payload: LayoutHistoryPayload }>({
    scope: effectiveScope,
    payload: currentPayload,
  });

  useEffect(() => {
    const prev = latestSessionRef.current;
    if (prev.scope !== effectiveScope) {
      layoutHistoryStore.sealSession(prev.scope, prev.payload, "settled");
    }
    latestSessionRef.current = { scope: effectiveScope, payload: currentPayload };
    if (layoutHistoryStore.hasActiveSession(effectiveScope)) {
      layoutHistoryStore.updatePending(effectiveScope, currentPayload);
    }
  }, [currentPayload, currentPayloadFingerprint, effectiveScope]);

  useEffect(() => {
    const sealCurrent = () => {
      const cur = latestSessionRef.current;
      layoutHistoryStore.sealSession(cur.scope, cur.payload, "settled");
    };
    window.addEventListener("pagehide", sealCurrent);
    return () => {
      window.removeEventListener("pagehide", sealCurrent);
      sealCurrent();
    };
  }, []);

  useEffect(() => {
    setRestoreOpen(false);
    setConfirmClearHistory(false);
  }, [effectiveScope]);

  useEffect(() => {
    if (!historyOpen) return;
    const timer = window.setInterval(() => setHistoryClockTick((v) => v + 1), 60_000);
    return () => window.clearInterval(timer);
  }, [historyOpen]);

  const resetPlan = useMemo(
    () =>
      buildScopeResetPlan({
        regions: WORKBENCH_REGIONS,
        publicSnapshot: snapshot,
        canWritePublic: publicWritable,
        privateSnapshot,
        canWritePrivate: privateWritable,
        privateItemIds: privateResolved.items.map((item) => item.id),
        scope: effectiveScope,
        sidebarCustomized: sidebarNavModified,
        overviewCustomized: overviewModified,
      }),
    [
      effectiveScope,
      overviewModified,
      privateResolved.items,
      privateSnapshot,
      privateWritable,
      publicWritable,
      sidebarNavModified,
      snapshot,
    ],
  );

  // Submit real atomic PATCH operations via ui-placements-client.ts (never fakes a write).
  const runPlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: {
        scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
        successToast?: string;
        skipHistory?: boolean;
        baseOverride?: typeof snapshot;
      },
    ): Promise<PublicPlacementPatchResult | null> => {
      if (!operations.length) return null;
      const baseSnap = opts?.baseOverride ?? snapshot;
      if (!baseSnap || readOnlyReason) {
        toast(
          t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
        return null;
      }
      const preEditPayload = latestSessionRef.current.payload;
      const targetScope = opts?.scope !== undefined ? opts.scope : effectiveScope;
      setSaving(true);
      setConflictNotice(null);
      try {
        const result = await patchPublicUIPlacements({
          base: baseSnap,
          formFactor,
          scope: opts?.scope !== undefined ? opts.scope : explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (!opts?.skipHistory && targetScope === effectiveScope) {
            layoutHistoryStore.recordEdit(effectiveScope, preEditPayload);
          }
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          const msg = t("settings-ui-layout.conflict_refreshed");
          setConflictNotice(msg);
          toast(msg, "info");
        } else if (result.status === "read_only") {
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
            ),
            "info",
          );
        }
        return result;
      } finally {
        setSaving(false);
      }
    },
    [effectiveScope, explicitPatchScope, formFactor, readOnlyReason, snapshot],
  );

  // Submit real atomic PATCH operations for the active assistant's private placements (isolated from public layout).
  const runPrivatePlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: { successToast?: string; skipHistory?: boolean; baseOverride?: typeof privateSnapshot },
    ): Promise<PrivatePlacementPatchResult | null> => {
      if (!operations.length) return null;
      const baseSnap = opts?.baseOverride ?? privateSnapshot;
      if (!baseSnap || privateReadOnlyReason || baseSnap.layout.owner.manager_id !== shownManagerId) {
        toast(
          t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          ),
          "info",
        );
        return null;
      }
      const preEditPayload = latestSessionRef.current.payload;
      setPrivateSaving(true);
      setPrivateConflictNotice(null);
      try {
        const result = await patchPrivateUIPlacements({
          base: baseSnap,
          formFactor,
          scope: explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (!opts?.skipHistory) {
            layoutHistoryStore.recordEdit(effectiveScope, preEditPayload);
          }
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          const msg = t("settings-ui-layout.private_conflict_refreshed", { assistant: assistantName });
          setPrivateConflictNotice(msg);
          toast(msg, "info");
        } else if (result.status === "read_only") {
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.private_readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
              { assistant: assistantName },
            ),
            "info",
          );
        }
        return result;
      } finally {
        setPrivateSaving(false);
      }
    },
    [assistantName, effectiveScope, explicitPatchScope, formFactor, privateReadOnlyReason, privateSnapshot, shownManagerId],
  );

  // Proportional scaling (same geometry math accepted in v3.5).
  const baseW = formFactor === "regular" ? DESKTOP_BASE_W : PHONE_BASE_W;
  const baseH = formFactor === "regular" ? DESKTOP_BASE_H : PHONE_BASE_H;

  useEffect(() => {
    const el = stageViewportRef.current;
    if (!el) return;
    const measure = () => {
      const w = el.clientWidth;
      const h = el.clientHeight;
      if (w > 0) {
        setStageBox((prev) => (prev.width === w && prev.height === h ? prev : { width: w, height: h }));
      }
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [fullscreen, inspectorOpen, formFactor]);

  useEffect(() => {
    setCustomScale(null);
  }, [fullscreen, formFactor]);

  useEffect(() => {
    if (fullscreen && inspectorOpen) {
      setRegionPopover(null);
    }
  }, [fullscreen, inspectorOpen]);

  useEffect(() => {
    setRegionPopover(null);
  }, [scene, formFactor]);

  const autoScale = useMemo(() => {
    const availW = Math.max(280, stageBox.width - (fullscreen ? 40 : 32));
    if (fullscreen) {
      const availH = Math.max(280, stageBox.height - 32);
      return Math.max(MIN_SCALE, Math.min(availW / baseW, availH / baseH, FULLSCREEN_MAX_SCALE));
    }
    if (formFactor === "regular") {
      return Math.max(MIN_SCALE, Math.min(availW / baseW, EMBEDDED_DESKTOP_MAX_SCALE));
    }
    return Math.max(MIN_SCALE, Math.min(availW / baseW, EMBEDDED_PHONE_MAX_HEIGHT / baseH));
  }, [baseH, baseW, formFactor, fullscreen, stageBox.height, stageBox.width]);

  const effectiveScale = useMemo(() => {
    const raw = customScale ?? autoScale;
    return Math.max(MIN_SCALE, Math.min(MAX_SCALE, Math.round(raw * 100) / 100));
  }, [autoScale, customScale]);

  const scaledW = Math.round(baseW * effectiveScale);
  const scaledH = Math.round(baseH * effectiveScale);
  const zoomPercent = Math.round(effectiveScale * 100);

  // Close menus / float bar / region popover on outside click or Escape; Esc also exits fullscreen workbench.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      if (floatBar) {
        e.preventDefault();
        setFloatBar(null);
        return;
      }
      if (regionPopover) {
        e.preventDefault();
        setRegionPopover(null);
        return;
      }
      if (locateOpen) {
        e.preventDefault();
        setLocateOpen(false);
        return;
      }
      if (scopeMenuOpen) {
        e.preventDefault();
        setScopeMenuOpen(false);
        return;
      }
      if (restoreOpen) {
        e.preventDefault();
        setRestoreOpen(false);
        return;
      }
      if (historyOpen) {
        e.preventDefault();
        setHistoryOpen(false);
        setConfirmClearHistory(false);
        return;
      }
      if (copyMenuOpen) {
        e.preventDefault();
        setCopyMenuOpen(false);
        return;
      }
      if (openInfoRegionId) {
        e.preventDefault();
        setOpenInfoRegionId(null);
        return;
      }
      if (fullscreen) {
        e.preventDefault();
        setFullscreen(false);
      }
    };
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (locateOpen && locateRef.current && target && !locateRef.current.contains(target)) {
        setLocateOpen(false);
      }
      if (scopeMenuOpen && scopeRef.current && target && !scopeRef.current.contains(target)) {
        setScopeMenuOpen(false);
      }
      if (copyMenuOpen && copyRef.current && target && !copyRef.current.contains(target)) {
        setCopyMenuOpen(false);
      }
      if (historyOpen && historyRef.current && target && !historyRef.current.contains(target)) {
        setHistoryOpen(false);
        setConfirmClearHistory(false);
      }
      if (restoreOpen && restoreRef.current && target && !restoreRef.current.contains(target)) {
        setRestoreOpen(false);
      }
      if (openInfoRegionId && target instanceof Element && !target.closest(".uil-info-wrap")) {
        setOpenInfoRegionId(null);
      }
      if (floatBar && floatBarRef.current && target && !floatBarRef.current.contains(target)) {
        const el = target instanceof Element ? target : null;
        if (!el?.closest("[data-uil-slot]")) {
          setFloatBar(null);
        }
      }
      if (regionPopover && regionPopoverRef.current && target && !regionPopoverRef.current.contains(target)) {
        const el = target instanceof Element ? target : null;
        if (
          !el?.closest("[data-uil-slot]") &&
          !el?.closest('[data-testid="uil-preview-saved-prompts"]') &&
          !el?.closest('[data-testid="uil-preview-conv-menu-trigger"]') &&
          !el?.closest('[data-testid="uil-preview-hover-card-trigger"]') &&
          !el?.closest('[data-testid="uil-preview-usage-popover-trigger"]')
        ) {
          setRegionPopover(null);
        }
      }
    };
    window.addEventListener("keydown", onKeyDown);
    window.addEventListener("pointerdown", onPointerDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("pointerdown", onPointerDown);
    };
  }, [copyMenuOpen, floatBar, fullscreen, historyOpen, locateOpen, openInfoRegionId, regionPopover, restoreOpen, scopeMenuOpen]);

  // Lock body scroll while fullscreen workbench is open.
  useEffect(() => {
    if (!fullscreen) return;
    const prev = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.body.style.overflow = prev;
    };
  }, [fullscreen]);

  const syncCanvasToRegion = useCallback((regionId: string) => {
    if (regionId === COMPOSER_SAVED_PROMPTS_REGION) {
      setActiveRegionId(regionId);
      setDeckTab("current");
      setLocateOpen(false);
      setOpenInfoRegionId(null);
      setScene("chat");
      return;
    }
    const region = getWorkbenchRegion(regionId);
    if (!region) return;
    setActiveRegionId(region.id);
    setDeckTab("current");
    setLocateOpen(false);
    setOpenInfoRegionId(null);
    if (region.id === "core/navigation.mobile-tab-bar") {
      setFormFactor("compact");
      setScene("chat");
    } else if (region.id === "core/navigation.sidebar-conversation-menu") {
      setScene("chat");
    } else if (region.id.startsWith("core/navigation.sidebar") || region.id === "core/usage.popover") {
      setFormFactor("regular");
      setScene("chat");
    } else {
      setScene(region.scene);
    }
  }, []);

  const focusRegion = useCallback(
    (regionId: string, opts?: { scrollFeed?: boolean; scrollCanvas?: boolean }) => {
      syncCanvasToRegion(regionId);
      setFocusedItemId(null);
      setFloatBar(null);
      setRegionPopover(null);
      if (!fullscreen && opts?.scrollCanvas) {
        requestAnimationFrame(() => {
          workbenchRef.current?.scrollIntoView?.({ block: "start", behavior: scrollBehavior() });
        });
      } else if (!fullscreen && opts?.scrollFeed) {
        const scrollToCard = () => {
          feedCardRefs.current.get(regionId)?.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
        };
        if (feedCardRefs.current.get(regionId)) {
          requestAnimationFrame(scrollToCard);
        } else {
          setFeedFilter("all");
          requestAnimationFrame(() => requestAnimationFrame(scrollToCard));
        }
      }
    },
    [fullscreen, syncCanvasToRegion],
  );

  const handleSelectZone = useCallback(
    (regionId: string, anchor: HTMLElement | null) => {
      setActiveRegionId(regionId);
      setFocusedItemId(null);
      setFloatBar(null);
      setDeckTab("current");
      setOpenInfoRegionId(null);
      if (anchor && (!fullscreen || !inspectorOpen)) {
        setRegionPopover({ regionId, anchor });
      } else {
        setRegionPopover(null);
      }
    },
    [fullscreen, inspectorOpen],
  );

  const handleSelectItem = useCallback(
    (regionId: string, itemId: string, anchor: HTMLElement | null) => {
      setActiveRegionId(regionId);
      setFocusedItemId(itemId);
      setDeckTab("current");
      setOpenInfoRegionId(null);
      setRegionPopover(null);
      if (anchor) {
        setFloatBar({ regionId, itemId, anchor });
      } else {
        setFloatBar(null);
      }
      if (fullscreen) {
        requestAnimationFrame(() => {
          const rows = workbenchRef.current?.querySelectorAll<HTMLElement>("[data-deck-row]");
          if (!rows) return;
          for (const row of rows) {
            if (row.getAttribute("data-deck-row") === itemId) {
              row.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
              break;
            }
          }
        });
      }
    },
    [fullscreen],
  );

  const jumpToManagement = useCallback(
    (link: WorkbenchManagementLink, sourceLabel: string) => {
      setFloatBar(null);
      setRegionPopover(null);
      setFullscreen(false);
      onNavigate?.(link.route, { returnToLayout: { sourceLabel } });
    },
    [onNavigate],
  );

  const formatLinkTitle = useCallback(
    (link: WorkbenchManagementLink): string => {
      if (link.assistantScoped && link.targetNameKey) {
        return t("settings-ui-layout.link_manage_assistant_item", {
          assistant: assistantName,
          item: t(link.targetNameKey),
        });
      }
      return t(link.labelKey);
    },
    [assistantName],
  );

  const formatLinkText = useCallback(
    (link: WorkbenchManagementLink, compact: boolean): string => {
      if (link.assistantScoped && link.targetNameKey && !compact) {
        return t("settings-ui-layout.link_manage_assistant_item", {
          assistant: assistantName,
          item: t(link.targetNameKey),
        });
      }
      return t(link.labelKey);
    },
    [assistantName],
  );

  // ── Real Edit Handlers ─────────────────────────────────
  const handleVisibilityChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, visibility: UIPlacementVisibility) => {
      if (entry.source === "protected" || entry.source === "bundled" || entry.item.visibilityLocked || !snapshot) return;
      const region_id = uIPlacementRegionID(region.id);
      const id = uIPlacementID(entry.item.id);
      if (entry.source === "adoptable") {
        void runPlacementPatch(buildAdoptEntryOps(snapshot, region_id, id, visibility));
        return;
      }
      void runPlacementPatch([{ op: "set_visibility", target: { region_id, id }, visibility }]);
    },
    [runPlacementPatch, snapshot],
  );

  const reorderableOrderOf = (resolved: ResolvedWorkbenchRegion) => {
    const order: UIPlacementID[] = [];
    const adoptable: UIPlacementID[] = [];
    for (const entry of resolved.items) {
      if (entry.item.hostProtected) continue;
      if (entry.source !== "live" && entry.source !== "adoptable") continue;
      const pid = uIPlacementID(entry.item.id);
      order.push(pid);
      if (entry.source === "adoptable") adoptable.push(pid);
    }
    return { order, adoptable };
  };

  const handleReorder = useCallback(
    (resolved: ResolvedWorkbenchRegion, itemId: string, direction: -1 | 1) => {
      const regionId = uIPlacementRegionID(resolved.region.id);
      const targetId = uIPlacementID(itemId);
      const pos = direction > 0 ? "after" : "before";
      const liveIds = resolved.liveEntryIds;
      const liveIdx = liveIds.indexOf(targetId);
      const liveNextIdx = liveIdx + direction;
      // When moving a live entry within live entries, emit pure move_before without adopting unrelated entries.
      if (liveIdx >= 0 && liveNextIdx >= 0 && liveNextIdx < liveIds.length) {
        const ops = buildReorderOps(regionId, liveIds, liveIds[liveIdx]!, liveIds[liveNextIdx]!, pos);
        if (ops.length) void runPlacementPatch(ops);
        return;
      }
      const { order, adoptable } = reorderableOrderOf(resolved);
      const idx = order.indexOf(targetId);
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= order.length || !snapshot) return;
      const ops = buildAdoptAndReorderOps(snapshot, regionId, order, adoptable, order[idx]!, order[nextIdx]!, pos);
      if (ops.length) void runPlacementPatch(ops);
    },
    [runPlacementPatch, snapshot],
  );

  const handleMoveItem = useCallback(
    (resolved: ResolvedWorkbenchRegion, fromId: string, toId: string, pos: "before" | "after") => {
      const regionId = uIPlacementRegionID(resolved.region.id);
      const fromPid = uIPlacementID(fromId);
      const toPid = uIPlacementID(toId);
      if (resolved.liveEntryIds.includes(fromPid) && resolved.liveEntryIds.includes(toPid)) {
        const ops = buildReorderOps(regionId, resolved.liveEntryIds, fromPid, toPid, pos);
        if (ops.length) void runPlacementPatch(ops);
        return;
      }
      const { order, adoptable } = reorderableOrderOf(resolved);
      if (!snapshot) return;
      const ops = buildAdoptAndReorderOps(snapshot, regionId, order, adoptable, fromPid, toPid, pos);
      if (ops.length) void runPlacementPatch(ops);
    },
    [runPlacementPatch, snapshot],
  );

  const handleLimitChange = useCallback(
    (region: WorkbenchRegionDef, limit: number) => {
      void runPlacementPatch([{ op: "set_limit", target: { region_id: uIPlacementRegionID(region.id) }, limit }]);
    },
    [runPlacementPatch],
  );

  const handleVariantChange = useCallback(
    (region: WorkbenchRegionDef, variantId: string) => {
      void runPlacementPatch([buildSetVariantOp(uIPlacementRegionID(region.id), variantId)]);
    },
    [runPlacementPatch],
  );

  const recordSyncEdit = useCallback(
    (preEditPayload: LayoutHistoryPayload) => {
      const postPayload = captureLayoutHistoryPayload({
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs: getSidebarPrefs(),
        overviewPrefs: getOverviewPrefs(),
      });
      layoutHistoryStore.recordEdit(effectiveScope, preEditPayload, postPayload);
    },
    [effectiveScope, privateSnapshot, shownManagerId, snapshot],
  );

  // Overview cards single-writer handlers (exclusively delegates to overview-cards.ts / `/navigation.overview`, zero ui_placements writes).
  const handleOverviewVisibilityChange = useCallback(
    (itemId: string, visibility: UIPlacementVisibility) => {
      const section = OVERVIEW_SECTION_BY_PLACEMENT_ID[itemId];
      if (!section) return;
      const pre = latestSessionRef.current.payload;
      saveOverview(buildOverviewVisibilityPrefs(getOverviewPrefs(), section, visibility === "hidden"));
      recordSyncEdit(pre);
    },
    [recordSyncEdit],
  );

  const handleOverviewReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const section = OVERVIEW_SECTION_BY_PLACEMENT_ID[itemId];
      if (!section) return;
      const pre = latestSessionRef.current.payload;
      saveOverview(buildOverviewStepPrefs(getOverviewPrefs(), section, direction));
      recordSyncEdit(pre);
    },
    [recordSyncEdit],
  );

  const handleOverviewMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const fromSection = OVERVIEW_SECTION_BY_PLACEMENT_ID[fromId];
      const toSection = OVERVIEW_SECTION_BY_PLACEMENT_ID[toId];
      if (!fromSection || !toSection || fromSection === toSection) return;
      const pre = latestSessionRef.current.payload;
      saveOverview(buildOverviewMovePrefs(getOverviewPrefs(), fromSection, toSection, pos));
      recordSyncEdit(pre);
    },
    [recordSyncEdit],
  );

  const handleResetRegion = useCallback(
    (resolved: ResolvedWorkbenchRegion) => {
      const { region } = resolved;
      if (region.id === "core/navigation.sidebar-pages") {
        const pre = latestSessionRef.current.payload;
        resetSidebarPrefs();
        recordSyncEdit(pre);
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (region.id === "core/overview.cards-and-sections") {
        const pre = latestSessionRef.current.payload;
        saveOverview(buildOverviewResetPrefs(getOverviewPrefs()));
        recordSyncEdit(pre);
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (!snapshot) return;
      const recognized = new Set(region.items.filter((i) => !i.hostProtected).map((i) => i.id as string));
      const ops = buildResetRegionOps(uIPlacementRegionID(region.id), snapshot, effectiveScope, recognized);
      if (!ops.length) return;
      void runPlacementPatch(ops, {
        successToast: t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }),
      });
    },
    [effectiveScope, recordSyncEdit, runPlacementPatch, snapshot],
  );

  const handleCopyToScope = useCallback(
    (targetScope: UIPlacementScope) => {
      setCopyMenuOpen(false);
      if (!snapshot) return;
      const batch = buildCopyScopeBatch(snapshot, resolvedRegions, effectiveScope, targetScope);
      if (!batch.operations.length) {
        toast(t("settings-ui-layout.copy_scope_noop", { target: scopeLabelFor(targetScope) }), "info");
        return;
      }
      void runPlacementPatch(batch.operations, {
        scope: batch.scope,
        successToast: t("settings-ui-layout.copy_scope_done", { target: scopeLabelFor(targetScope) }),
      });
    },
    [effectiveScope, resolvedRegions, runPlacementPatch, snapshot],
  );

  const handlePrivateVisibilityChange = useCallback(
    (entry: ResolvedSavedPromptPlacement, visibility: UIPlacementVisibility) => {
      if (!privateSnapshot) return;
      if (entry.source === "adoptable") {
        void runPrivatePlacementPatch(
          buildAdoptEntryOps(privateSnapshot, COMPOSER_SAVED_PROMPTS_REGION, entry.id, visibility),
        );
        return;
      }
      void runPrivatePlacementPatch([
        { op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: entry.id }, visibility },
      ]);
    },
    [privateSnapshot, runPrivatePlacementPatch],
  );

  const handlePrivateReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const liveIds = privateResolved.liveEntryIds;
      const idx = liveIds.indexOf(uIPlacementID(itemId));
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= liveIds.length) return;
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        liveIds,
        liveIds[idx]!,
        liveIds[nextIdx]!,
        direction > 0 ? "after" : "before",
      );
      if (ops.length) void runPrivatePlacementPatch(ops);
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handlePrivateMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        privateResolved.liveEntryIds,
        uIPlacementID(fromId),
        uIPlacementID(toId),
        pos,
      );
      if (ops.length) void runPrivatePlacementPatch(ops);
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handleResetPrivateSavedPrompts = useCallback(() => {
    if (!privateSnapshot) return;
    const recognized = new Set(privateResolved.items.map((item) => item.id as string));
    const ops = buildResetRegionOps(COMPOSER_SAVED_PROMPTS_REGION, privateSnapshot, effectiveScope, recognized);
    if (!ops.length) return;
    void runPrivatePlacementPatch(ops, {
      successToast: t("settings-ui-layout.reset_slot_done", {
        area: t("settings-ui-layout.slot_composer_saved_prompts"),
      }),
    });
  }, [effectiveScope, privateResolved.items, privateSnapshot, runPrivatePlacementPatch]);

  // Sidebar grouped_nav real edit handlers (100% delegated to sidebar-pages.ts).
  const handleMoveNavPageToGroup = useCallback(
    (pageKey: string, targetGroupId: string) => {
      const pre = latestSessionRef.current.payload;
      movePageIn(navArrangement, pageKey, { to: targetGroupId });
      recordSyncEdit(pre);
    },
    [navArrangement, recordSyncEdit],
  );

  const handleCreateNavGroup = useCallback(() => {
    const trimmed = newGroupName.trim();
    if (!trimmed) return;
    const pre = latestSessionRef.current.payload;
    addPageGroup(navArrangement.ids, trimmed);
    recordSyncEdit(pre);
    setNewGroupName("");
    setCreatingGroup(false);
  }, [navArrangement.ids, newGroupName, recordSyncEdit]);

  const handleCommitRenameGroup = useCallback(
    (groupId: string) => {
      const pre = latestSessionRef.current.payload;
      renamePageGroup(navArrangement.ids, groupId, renameGroupValue);
      recordSyncEdit(pre);
      setRenamingGroupId(null);
      setRenameGroupValue("");
    },
    [navArrangement.ids, recordSyncEdit, renameGroupValue],
  );

  const handleDeleteNavGroup = useCallback(
    (groupId: string) => {
      const pre = latestSessionRef.current.payload;
      removePageGroup(groupId);
      recordSyncEdit(pre);
    },
    [recordSyncEdit],
  );

  const openRestoreDialog = useCallback(() => {
    if (!resetPlan.hasAnyCustomized) return;
    const onlyExtrasCustomized = resetPlan.publicOps.length === 0;
    setRestoreIncludePrivate(onlyExtrasCustomized && resetPlan.privateOps.length > 0);
    setRestoreIncludeSidebar(onlyExtrasCustomized && resetPlan.sidebarCustomized);
    setRestoreIncludeOverview(onlyExtrasCustomized && resetPlan.overviewCustomized);
    setHistoryOpen(false);
    setConfirmClearHistory(false);
    setCopyMenuOpen(false);
    setScopeMenuOpen(false);
    setLocateOpen(false);
    setFloatBar(null);
    setRegionPopover(null);
    const rect = restoreRef.current?.getBoundingClientRect();
    const vw = typeof window !== "undefined" ? window.innerWidth : 1280;
    setRestoreAlignRight(Boolean(rect && rect.left + 360 > vw - 12));
    setRestoreOpen((prev) => !prev);
  }, [resetPlan]);

  const toggleHistoryPopover = useCallback(() => {
    setRestoreOpen(false);
    setCopyMenuOpen(false);
    setScopeMenuOpen(false);
    setLocateOpen(false);
    setFloatBar(null);
    setRegionPopover(null);
    setConfirmClearHistory(false);
    const rect = historyRef.current?.getBoundingClientRect();
    const vw = typeof window !== "undefined" ? window.innerWidth : 1280;
    setHistoryAlignRight(Boolean(rect && rect.left + 372 > vw - 12));
    setHistoryOpen((prev) => !prev);
  }, []);

  const canConfirmRestoreAll =
    !restoringAll &&
    !saving &&
    !privateSaving &&
    (resetPlan.publicOps.length > 0 ||
      (restoreIncludePrivate && resetPlan.privateOps.length > 0) ||
      (restoreIncludeSidebar && resetPlan.sidebarCustomized) ||
      (restoreIncludeOverview && resetPlan.overviewCustomized));

  const handleConfirmRestoreAll = useCallback(async () => {
    const doPublic = resetPlan.publicOps.length > 0;
    const doPrivate = restoreIncludePrivate && resetPlan.privateOps.length > 0 && privateWritable;
    const doSidebar = restoreIncludeSidebar && resetPlan.sidebarCustomized;
    const doOverview = restoreIncludeOverview && resetPlan.overviewCustomized;
    if (!doPublic && !doPrivate && !doSidebar && !doOverview) return;

    setRestoringAll(true);
    try {
      // Seal/capture current state first so the user can undo back with one click from Layout History.
      layoutHistoryStore.captureBeforeAction(effectiveScope, currentPayload, "before_restore");

      if (doPublic) {
        const pubResult = await runPlacementPatch(resetPlan.publicOps, { skipHistory: true });
        if (!pubResult || pubResult.status !== "saved") return;
      }

      if (doPrivate) {
        const privResult = await runPrivatePlacementPatch(resetPlan.privateOps, { skipHistory: true });
        if (!privResult || privResult.status !== "saved") return;
      }

      if (doSidebar) {
        resetSidebarPrefs();
      }
      if (doOverview) {
        saveOverview(buildOverviewResetPrefs(getOverviewPrefs()));
      }

      setRestoreOpen(false);
      toast(t("settings-ui-layout.restore_all_done", { scope: scopeLabelFor(effectiveScope) }), "ok");
    } finally {
      setRestoringAll(false);
    }
  }, [
    currentPayload,
    effectiveScope,
    privateWritable,
    resetPlan,
    restoreIncludeOverview,
    restoreIncludePrivate,
    restoreIncludeSidebar,
    runPlacementPatch,
    runPrivatePlacementPatch,
  ]);

  const handleRollbackSnapshot = useCallback(
    async (entry: LayoutHistoryEntry) => {
      if (entry.fingerprint === currentPayloadFingerprint) {
        toast(t("settings-ui-layout.history_rollback_noop"), "info");
        return;
      }

      const publicOps = snapshot
        ? buildRollbackOps(snapshot, effectiveScope, entry.payload.publicOverrides, PUBLIC_WORKBENCH_REGION_IDS)
        : [];
      const privateApplicable = Boolean(
        entry.payload.privateSavedPrompts &&
          entry.payload.privateSavedPrompts.managerId === shownManagerId &&
          privateSnapshot &&
          privateSnapshot.layout.owner.manager_id === shownManagerId,
      );
      const privateOps = privateApplicable
        ? buildPrivateRollbackOps(privateSnapshot!, effectiveScope, entry.payload.privateSavedPrompts!.override)
        : [];

      const targetSidebarCanon = canonicalizeSidebarPrefs(entry.payload.sidebarPrefs);
      const currentSidebarCanon = canonicalizeSidebarPrefs(getSidebarPrefs());
      const sidebarChanged = JSON.stringify(targetSidebarCanon ?? null) !== JSON.stringify(currentSidebarCanon ?? null);

      const targetOverviewCanon = canonicalizeOverviewPrefs(entry.payload.overviewPrefs);
      const currentOverviewCanon = canonicalizeOverviewPrefs(getOverviewPrefs());
      const overviewChanged = JSON.stringify(targetOverviewCanon ?? null) !== JSON.stringify(currentOverviewCanon ?? null);

      if (!publicOps.length && !privateOps.length && !sidebarChanged && !overviewChanged) {
        toast(t("settings-ui-layout.history_rollback_noop"), "info");
        return;
      }

      if (publicOps.length > 0 && !publicWritable) {
        toast(
          t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
        return;
      }
      if (privateOps.length > 0 && !privateWritable) {
        toast(
          t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          ),
          "info",
        );
        return;
      }

      setRestoringHistoryId(entry.id);
      try {
        // Record current state first so rollback itself is reversible.
        layoutHistoryStore.captureBeforeAction(effectiveScope, currentPayload, "before_rollback");

        if (publicOps.length > 0) {
          let pubResult = await runPlacementPatch(publicOps, { skipHistory: true });
          if (pubResult?.status === "conflict" && pubResult.latest) {
            const retryOps = buildRollbackOps(
              pubResult.latest,
              effectiveScope,
              entry.payload.publicOverrides,
              PUBLIC_WORKBENCH_REGION_IDS,
            );
            if (retryOps.length > 0) {
              pubResult = await runPlacementPatch(retryOps, { skipHistory: true, baseOverride: pubResult.latest });
            } else {
              pubResult = { status: "saved", revision: pubResult.latest.layout.revision };
            }
          }
          if (!pubResult || pubResult.status !== "saved") return;
        }

        if (privateOps.length > 0) {
          let privResult = await runPrivatePlacementPatch(privateOps, { skipHistory: true });
          if (privResult?.status === "conflict" && privResult.latest) {
            const retryPrivateOps = buildPrivateRollbackOps(
              privResult.latest,
              effectiveScope,
              entry.payload.privateSavedPrompts!.override,
            );
            if (retryPrivateOps.length > 0) {
              privResult = await runPrivatePlacementPatch(retryPrivateOps, {
                skipHistory: true,
                baseOverride: privResult.latest,
              });
            } else {
              privResult = { status: "saved", revision: privResult.latest.layout.revision };
            }
          }
          if (!privResult || privResult.status !== "saved") return;
        }

        if (sidebarChanged) {
          if (targetSidebarCanon) restoreSidebarPrefs(targetSidebarCanon);
          else resetSidebarPrefs();
        }
        if (overviewChanged) {
          saveOverview(targetOverviewCanon ? [...targetOverviewCanon] : []);
        }

        setHistoryOpen(false);
        toast(t("settings-ui-layout.history_rollback_done", { scope: scopeLabelFor(effectiveScope) }), "ok");
      } finally {
        setRestoringHistoryId(null);
      }
    },
    [
      assistantName,
      currentPayload,
      currentPayloadFingerprint,
      effectiveScope,
      privateReadOnlyReason,
      privateSnapshot,
      privateWritable,
      publicWritable,
      readOnlyReason,
      runPlacementPatch,
      runPrivatePlacementPatch,
      shownManagerId,
      snapshot,
    ],
  );

  // Aggregate counts for topbar & feed filters.
  const privateHiddenCount = useMemo(
    () => privateResolved.items.filter((entry) => entry.visibility === "hidden").length,
    [privateResolved.items],
  );

  const totalHiddenCount = useMemo(
    () =>
      resolvedRegions.reduce(
        (sum, res) => sum + res.items.filter((entry) => entry.visibility === "hidden").length,
        0,
      ) + privateHiddenCount,
    [privateHiddenCount, resolvedRegions],
  );

  const modifiedRegionCount = useMemo(
    () => resolvedRegions.filter((res) => res.modified).length + (privateResolved.modified ? 1 : 0),
    [privateResolved.modified, resolvedRegions],
  );

  // Anchor the Notion-style 36px floating micro-bar to the clicked control's viewport rect.
  useLayoutEffect(() => {
    if (!floatBar) {
      setFloatCoords(null);
      return;
    }
    const compute = () => {
      const { anchor } = floatBar;
      if (!anchor.isConnected) {
        setFloatBar(null);
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const vw = typeof window !== "undefined" ? window.innerWidth : 1280;
      const vh = typeof window !== "undefined" ? window.innerHeight : 800;
      const barBox = floatBarRef.current?.getBoundingClientRect();
      const barW = Math.round(barBox?.width || 240);
      const barH = Math.round(barBox?.height || 36);
      const margin = 12;
      const gap = 8;

      const centeredLeft = Math.round(rect.left + rect.width / 2 - barW / 2);
      const left = Math.max(margin, Math.min(centeredLeft, vw - barW - margin));
      const belowTop = Math.round(rect.bottom + gap);
      const fitsBelow = belowTop + barH <= vh - margin;
      const aboveTop = Math.round(rect.top - barH - gap);
      const top = fitsBelow
        ? Math.max(margin, belowTop)
        : aboveTop >= margin
          ? aboveTop
          : Math.max(margin, Math.min(belowTop, vh - barH - margin));

      setFloatCoords((prev) => (prev && prev.left === left && prev.top === top ? prev : { left, top }));
    };

    compute();
    window.addEventListener("resize", compute);
    window.addEventListener("scroll", compute, { capture: true, passive: true });
    return () => {
      window.removeEventListener("resize", compute);
      window.removeEventListener("scroll", compute, true);
    };
  }, [floatBar, effectiveScale, fullscreen, inspectorOpen]);

  // Smart viewport-safe anchoring for the inline Region Quick-Edit Popover.
  useLayoutEffect(() => {
    if (!regionPopover) {
      setRegionPopoverCoords(null);
      return;
    }
    const compute = () => {
      const { anchor } = regionPopover;
      if (!anchor.isConnected) {
        setRegionPopover(null);
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const vw = typeof window !== "undefined" ? window.innerWidth : 1280;
      const vh = typeof window !== "undefined" ? window.innerHeight : 800;
      const popBox = regionPopoverRef.current?.getBoundingClientRect();
      const popW = Math.round(popBox?.width || 336);
      const popH = Math.round(popBox?.height || 260);
      const margin = 12;
      const gap = 10;

      const spaceRight = vw - rect.right - gap - margin;
      const spaceLeft = rect.left - gap - margin;
      const spaceBelow = vh - rect.bottom - gap - margin;
      const spaceAbove = rect.top - gap - margin;

      const clampX = (x: number) => Math.max(margin, Math.min(Math.round(x), vw - popW - margin));
      const clampY = (y: number) => Math.max(margin, Math.min(Math.round(y), vh - popH - margin));

      let left: number;
      let top: number;

      const preferSide = rect.height > rect.width * 1.15;
      if (preferSide && spaceRight >= popW) {
        left = clampX(rect.right + gap);
        top = clampY(rect.top);
      } else if (preferSide && spaceLeft >= popW) {
        left = clampX(rect.left - popW - gap);
        top = clampY(rect.top);
      } else if (spaceBelow >= popH) {
        left = clampX(rect.left + rect.width / 2 - popW / 2);
        top = clampY(rect.bottom + gap);
      } else if (spaceAbove >= popH) {
        left = clampX(rect.left + rect.width / 2 - popW / 2);
        top = clampY(rect.top - popH - gap);
      } else if (spaceRight >= popW) {
        left = clampX(rect.right + gap);
        top = clampY(rect.top);
      } else if (spaceLeft >= popW) {
        left = clampX(rect.left - popW - gap);
        top = clampY(rect.top);
      } else {
        left = clampX(rect.left + rect.width / 2 - popW / 2);
        top = spaceBelow >= spaceAbove
          ? clampY(rect.bottom + gap)
          : clampY(rect.top - popH - gap);
      }

      setRegionPopoverCoords((prev) =>
        prev && prev.left === left && prev.top === top ? prev : { left, top },
      );
    };

    compute();
    window.addEventListener("resize", compute);
    window.addEventListener("scroll", compute, { capture: true, passive: true });
    let ro: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined" && regionPopoverRef.current) {
      ro = new ResizeObserver(compute);
      ro.observe(regionPopoverRef.current);
    }
    return () => {
      window.removeEventListener("resize", compute);
      window.removeEventListener("scroll", compute, true);
      ro?.disconnect();
    };
  }, [regionPopover, effectiveScale, fullscreen, inspectorOpen]);

  const formatLimitTextFor = (region: WorkbenchRegionDef, opt: number) =>
    opt === 0
      ? t(
          region.id === "core/navigation.sidebar-conversations"
            ? "settings-ui-layout.limit_all_items"
            : "settings-ui-layout.limit_unlimited",
        )
      : t("settings-ui-layout.limit_unit", { count: opt });

  // ── Status Banner (Legacy Hub / Carrier Offline / Conflict) ──
  const statusBannerEl =
    readOnlyReason === "unsupported" ? (
      <div className="uil-status-banner" role="status" data-testid="uil-readonly-banner" data-reason="unsupported">
        <Icon name="info" size={14} className="shrink-0 text-ink-2" />
        <span>{t("settings-ui-layout.readonly_unsupported")}</span>
      </div>
    ) : readOnlyReason === "owner_unavailable" ? (
      <div className="uil-status-banner" role="status" data-testid="uil-readonly-banner" data-reason="owner_unavailable">
        <Icon name="warning" size={14} className="shrink-0 text-orange" />
        <span>{t("settings-ui-layout.readonly_offline")}</span>
      </div>
    ) : conflictNotice ? (
      <div className="uil-status-banner" role="status" data-testid="uil-conflict-banner">
        <Icon name="info" size={14} className="shrink-0 text-accent-ink" />
        <span>{conflictNotice}</span>
        <button
          type="button"
          className="uil-subtle-btn ml-auto"
          onClick={() => setConflictNotice(null)}
        >
          {t("settings-ui-layout.popover_close")}
        </button>
      </div>
    ) : null;

  // ── Topbar: Two-row studio workbench header ──
  // Row 1 (Primary): Active Region Picker + Scene tabs rail on the left; Theme toggle + Inspector toggle (fullscreen) + Fullscreen entry on the right.
  // Row 2 (Secondary): Form factor + Active Scope + unified utility actions (Copy / History / Restore) on the left; Zoom + Hidden X-Ray on the right.
  const copyTargets = COPY_TARGET_OPTIONS.filter((opt) => opt.scope !== effectiveScope);
  const topbarEl = (
    <div className="uil-workbench-topbar" data-testid="uil-workbench-topbar">
      {/* Row 1 — Primary Navigation & Canvas Entry */}
      <div className="uil-topbar-row uil-topbar-row-primary" data-testid="uil-topbar-row-primary">
        <div className="uil-topbar-primary-left">
          {/* Active Region Picker */}
          <div className="uil-locate-wrap" ref={locateRef}>
            <button
              type="button"
              className="uil-region-trigger"
              data-testid="uil-locate-trigger"
              aria-expanded={locateOpen}
              aria-haspopup="listbox"
              onClick={() => {
                setScopeMenuOpen(false);
                setCopyMenuOpen(false);
                setHistoryOpen(false);
                setConfirmClearHistory(false);
                setRestoreOpen(false);
                setLocateOpen((v) => !v);
              }}
            >
              <Icon name={activeRegion.icon} size={13} stroke={1.9} />
              <span className="uil-region-trigger-label">{t(activeRegion.titleKey)}</span>
              <span className="uil-region-trigger-count">{WORKBENCH_REGIONS.length}</span>
              <Icon name="chevron" size={11} stroke={2} />
            </button>
            {locateOpen && (
              <div className="uil-locate-menu" role="listbox" aria-label={t("settings-ui-layout.locate_area")}>
                {WORKBENCH_DOMAINS.map((domain) => {
                  const domainRegions = WORKBENCH_REGIONS.filter((r) => r.domain === domain.id);
                  if (!domainRegions.length) return null;
                  return (
                    <div key={domain.id} className="uil-locate-group">
                      <div className="uil-locate-group-label">{t(domain.titleKey)}</div>
                      {domainRegions.map((region) => {
                        const isCurrent = region.id === activeRegion.id;
                        return (
                          <button
                            key={region.id}
                            type="button"
                            role="option"
                            aria-selected={isCurrent}
                            data-active={isCurrent ? "true" : undefined}
                            data-locate-slot={region.id}
                            className="uil-locate-item"
                            onClick={() => focusRegion(region.id, { scrollFeed: true })}
                          >
                            <Icon name={region.icon} size={13} stroke={1.8} />
                            <span className="uil-locate-item-label">{t(region.titleKey)}</span>
                            {isCurrent && <Icon name="check" size={12} stroke={2.2} />}
                          </button>
                        );
                      })}
                    </div>
                  );
                })}
              </div>
            )}
          </div>

          <span className="uil-divider" aria-hidden="true" />

          {/* Scene switcher rail */}
          <div className="uil-scene-tabs" role="group" aria-label={t("settings-ui-layout.scene_group_aria")}>
            {(["chat", "files", "terminal", "inbox", "overview", "tasks", "agents"] as const).map((sc) => (
              <button
                key={sc}
                type="button"
                className="uil-scene-tab"
                data-scene-btn={sc}
                aria-pressed={scene === sc}
                onClick={() => setScene(sc)}
              >
                {t(`settings-ui-layout.scene_${sc}`)}
              </button>
            ))}
          </div>
        </div>

        <div className="uil-topbar-primary-right">
          {/* Live theme toggle */}
          <button
            type="button"
            className="uil-icon-btn"
            data-testid="uil-theme-toggle"
            aria-label={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
            title={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
            onClick={() => setTheme(previewDark ? "light" : "dark")}
          >
            <Icon name={previewDark ? "sun" : "moon"} size={14} />
          </button>

          {/* Fullscreen right inspector collapse/expand toggle */}
          {fullscreen && (
            <button
              type="button"
              className="uil-icon-btn"
              data-testid="uil-inspector-toggle"
              data-active={inspectorOpen ? "true" : undefined}
              aria-pressed={inspectorOpen}
              aria-label={t("settings-ui-layout.inspector_toggle")}
              title={t("settings-ui-layout.inspector_toggle")}
              onClick={() => setInspectorOpen((v) => !v)}
            >
              <Icon name="sidebar" size={14} />
            </button>
          )}

          {/* Fullscreen workbench toggle */}
          <button
            type="button"
            className="uil-fullscreen-btn"
            data-testid="uil-fullscreen-toggle"
            data-active={fullscreen ? "true" : undefined}
            onClick={() => setFullscreen((f) => !f)}
          >
            <Icon name={fullscreen ? "x" : "expand"} size={13} />
            <span>{t(fullscreen ? "settings-ui-layout.fullscreen_exit" : "settings-ui-layout.fullscreen_enter")}</span>
          </button>
        </div>
      </div>

      {/* Row 2 — Scope Context & Canvas Inspection */}
      <div className="uil-topbar-row uil-topbar-row-secondary" data-testid="uil-topbar-row-secondary">
        <div className="uil-topbar-secondary-left">
          <div className="uil-topbar-scope-group">
            {/* Form-factor perspective switch */}
            <div className="uil-seg" role="group" aria-label={t("settings-ui-layout.form_factor_aria")}>
              <button
                type="button"
                className="uil-seg-btn"
                data-form-btn="regular"
                aria-pressed={formFactor === "regular"}
                onClick={() => setFormFactor("regular")}
              >
                <Icon name="monitor" size={12} />
                <span>{t("settings-ui-layout.form_desktop")}</span>
              </button>
              <button
                type="button"
                className="uil-seg-btn"
                data-form-btn="compact"
                aria-pressed={formFactor === "compact"}
                onClick={() => setFormFactor("compact")}
              >
                <Icon name="phone" size={12} />
                <span>{t("settings-ui-layout.form_phone")}</span>
              </button>
            </div>

            {/* Option A Active Scope Selector */}
            <div className="uil-locate-wrap" ref={scopeRef}>
              <button
                type="button"
                className="uil-scope-trigger"
                data-testid="uil-scope-trigger"
                data-active-scope={effectiveScope}
                aria-expanded={scopeMenuOpen}
                aria-haspopup="listbox"
                title={t("settings-ui-layout.scope_hint")}
                onClick={() => {
                  setLocateOpen(false);
                  setCopyMenuOpen(false);
                  setHistoryOpen(false);
                  setConfirmClearHistory(false);
                  setRestoreOpen(false);
                  setScopeMenuOpen((v) => !v);
                }}
              >
                <Icon name="layers" size={12} />
                <span>{scopeLabelFor(effectiveScope)}</span>
                <Icon name="chevron" size={10} stroke={2} />
              </button>
              {scopeMenuOpen && (
                <div className="uil-locate-menu uil-scope-menu" role="listbox" aria-label={t("settings-ui-layout.scope_menu_aria")}>
                  <div className="uil-locate-group-label">{t("settings-ui-layout.scope_menu_title")}</div>
                  {(
                    [
                      { mode: "client" as const, label: scopeLabelFor(resolveEffectiveScope(formFactor, "client")), sub: t("settings-ui-layout.scope_client_sub") },
                      { mode: "regular" as const, label: t("settings-ui-layout.scope_all_regular"), sub: t("settings-ui-layout.scope_regular_sub") },
                      { mode: "compact" as const, label: t("settings-ui-layout.scope_all_compact"), sub: t("settings-ui-layout.scope_compact_sub") },
                      { mode: "global" as const, label: t("settings-ui-layout.scope_global"), sub: t("settings-ui-layout.scope_global_sub") },
                    ]
                  ).map((opt) => {
                    const selected = scopeMode === opt.mode;
                    return (
                      <button
                        key={opt.mode}
                        type="button"
                        role="option"
                        aria-selected={selected}
                        data-scope-option={opt.mode}
                        data-active={selected ? "true" : undefined}
                        className="uil-locate-item uil-scope-item"
                        onClick={() => {
                          setScopeMode(opt.mode);
                          setScopeMenuOpen(false);
                        }}
                      >
                        <span className="uil-scope-item-copy">
                          <span className="uil-locate-item-label">{opt.label}</span>
                          <span className="uil-scope-item-sub">{opt.sub}</span>
                        </span>
                        {selected && <Icon name="check" size={12} stroke={2.2} />}
                      </button>
                    );
                  })}
                </div>
              )}
            </div>
          </div>

          <span className="uil-divider uil-topbar-secondary-divider" aria-hidden="true" />

          <div className="uil-topbar-actions-group">
            {/* Copy to other device scope action */}
            <div className="uil-locate-wrap" ref={copyRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-copy-scope-btn"
                data-testid="uil-copy-scope-trigger"
                disabled={!canWritePlacements}
                aria-expanded={copyMenuOpen}
                aria-haspopup="menu"
                title={t("settings-ui-layout.copy_scope_title")}
                onClick={() => {
                  setLocateOpen(false);
                  setScopeMenuOpen(false);
                  setHistoryOpen(false);
                  setConfirmClearHistory(false);
                  setRestoreOpen(false);
                  setCopyMenuOpen((v) => !v);
                }}
              >
                <Icon name="copy" size={12} />
                <span>{t("settings-ui-layout.copy_scope_short")}</span>
              </button>
              {copyMenuOpen && (
                <div className="uil-locate-menu uil-scope-menu" role="menu" aria-label={t("settings-ui-layout.copy_scope_title")}>
                  <div className="uil-locate-group-label">
                    {t("settings-ui-layout.copy_scope_from", { source: scopeLabelFor(effectiveScope) })}
                  </div>
                  {copyTargets.map((opt) => (
                    <button
                      key={opt.scope}
                      type="button"
                      role="menuitem"
                      data-copy-target={opt.scope}
                      className="uil-locate-item"
                      onClick={() => handleCopyToScope(opt.scope)}
                    >
                      <span className="uil-locate-item-label">{t(opt.labelKey)}</span>
                    </button>
                  ))}
                </div>
              )}
            </div>

            {/* Local Layout History popover */}
            <div className="uil-locate-wrap" ref={historyRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-history-btn"
                data-testid="uil-history-trigger"
                data-active={historyOpen ? "true" : undefined}
                aria-expanded={historyOpen}
                aria-haspopup="dialog"
                title={t("settings-ui-layout.history_title")}
                onClick={toggleHistoryPopover}
              >
                <Icon name="history" size={12} />
                <span>{t("settings-ui-layout.history_trigger")}</span>
                {historyEntries.length > 0 && (
                  <span className="uil-toolbar-count" data-testid="uil-history-count">
                    {historyEntries.length}
                  </span>
                )}
              </button>
              {historyOpen && (() => {
                const nowMs = Date.now();
                return (
                  <div
                    className="uil-locate-menu uil-history-popover"
                    data-testid="uil-history-popover"
                    data-align={historyAlignRight ? "right" : undefined}
                    role="dialog"
                    aria-label={t("settings-ui-layout.history_title")}
                  >
                    <div className="uil-pop-header">
                      <div className="uil-pop-title-group">
                        <Icon name="history" size={13} stroke={1.9} />
                        <span className="uil-pop-title">{t("settings-ui-layout.history_title")}</span>
                        <span className="uil-pop-scope-pill">{scopeLabelFor(effectiveScope)}</span>
                      </div>
                      <div className="uil-pop-header-actions">
                        {historyEntries.length > 0 && (
                          confirmClearHistory ? (
                            <>
                              <button
                                type="button"
                                className="uil-pop-danger-link"
                                data-testid="uil-history-clear-confirm"
                                onClick={() => {
                                  layoutHistoryStore.clearScope(effectiveScope);
                                  setConfirmClearHistory(false);
                                  toast(
                                    t("settings-ui-layout.history_cleared", { scope: scopeLabelFor(effectiveScope) }),
                                    "info",
                                  );
                                }}
                              >
                                {t("settings-ui-layout.history_clear_confirm")}
                              </button>
                              <button
                                type="button"
                                className="uil-subtle-btn"
                                onClick={() => setConfirmClearHistory(false)}
                              >
                                {t("settings-ui-layout.nav_group_cancel")}
                              </button>
                            </>
                          ) : (
                            <button
                              type="button"
                              className="uil-subtle-btn"
                              data-testid="uil-history-clear"
                              onClick={() => setConfirmClearHistory(true)}
                            >
                              {t("settings-ui-layout.history_clear_btn")}
                            </button>
                          )
                        )}
                        <button
                          type="button"
                          className="uil-float-close"
                          aria-label={t("settings-ui-layout.popover_close")}
                          onClick={() => {
                            setHistoryOpen(false);
                            setConfirmClearHistory(false);
                          }}
                        >
                          <Icon name="x" size={12} stroke={2.1} />
                        </button>
                      </div>
                    </div>

                    <p className="uil-pop-hint">
                      {t("settings-ui-layout.history_hint", { scope: scopeLabelFor(effectiveScope) })}
                    </p>

                    {historyEntries.length === 0 ? (
                      <p className="uil-pop-empty" data-testid="uil-history-empty">
                        {t("settings-ui-layout.history_empty", { scope: scopeLabelFor(effectiveScope) })}
                      </p>
                    ) : (
                      <div className="uil-history-list" role="list" data-testid="uil-history-list">
                        {historyEntries.map((entry) => {
                          const isCurrent = entry.fingerprint === currentPayloadFingerprint;
                          const exact = formatHistoryExactTime(entry.createdAt, nowMs);
                          const rel = formatHistoryRelativeTime(entry.createdAt, nowMs);
                          const summaryText = formatHistorySummary(entry);
                          const busy = saving || privateSaving || restoringAll || restoringHistoryId !== null;
                          return (
                            <div
                              key={entry.id}
                              role="listitem"
                              className="uil-history-item"
                              data-history-entry={entry.id}
                              data-history-reason={entry.reason}
                              data-current={isCurrent ? "true" : undefined}
                            >
                              <div className="uil-history-item-main">
                                <div className="uil-history-item-top">
                                  <span className="uil-history-reason">{historyReasonLabel(entry.reason)}</span>
                                  <span className="uil-history-time" title={exact.full}>
                                    {rel} · {exact.short}
                                  </span>
                                </div>
                                <div className="uil-history-summary" title={summaryText}>{summaryText}</div>
                              </div>
                              <div className="uil-history-item-actions">
                                {isCurrent ? (
                                  <span className="uil-history-current-pill">
                                    {t("settings-ui-layout.history_current_badge")}
                                  </span>
                                ) : (
                                  <button
                                    type="button"
                                    className="uil-history-restore-btn"
                                    data-history-restore={entry.id}
                                    disabled={busy}
                                    onClick={() => void handleRollbackSnapshot(entry)}
                                  >
                                    {t("settings-ui-layout.history_restore_btn")}
                                  </button>
                                )}
                                <button
                                  type="button"
                                  className="uil-history-del-btn"
                                  data-history-delete={entry.id}
                                  aria-label={t("settings-ui-layout.history_delete_entry")}
                                  title={t("settings-ui-layout.history_delete_entry")}
                                  disabled={busy}
                                  onClick={() => layoutHistoryStore.removeEntry(effectiveScope, entry.id)}
                                >
                                  <Icon name="trash" size={11} />
                                </button>
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                );
              })()}
            </div>

            {/* One-Click Restore All Defaults (Active Scope) */}
            <div className="uil-locate-wrap" ref={restoreRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-restore-all-btn"
                data-testid="uil-restore-all-trigger"
                data-active={restoreOpen ? "true" : undefined}
                disabled={!resetPlan.hasAnyCustomized || saving || privateSaving || restoringAll || restoringHistoryId !== null}
                aria-expanded={restoreOpen}
                aria-haspopup="dialog"
                title={
                  resetPlan.hasAnyCustomized
                    ? t("settings-ui-layout.restore_all_title", { scope: scopeLabelFor(effectiveScope) })
                    : t("settings-ui-layout.restore_all_already_default")
                }
                onClick={openRestoreDialog}
              >
                <Icon name="rotateLeft" size={12} />
                <span>{t("settings-ui-layout.restore_all_trigger")}</span>
              </button>
              {restoreOpen && (
                <div
                  className="uil-locate-menu uil-restore-popover"
                  data-testid="uil-restore-all-dialog"
                  data-align={restoreAlignRight ? "right" : undefined}
                  role="dialog"
                  aria-label={t("settings-ui-layout.restore_all_dialog_title", {
                    scope: scopeLabelFor(effectiveScope),
                  })}
                >
                  <div className="uil-pop-header">
                    <div className="uil-pop-title-group">
                      <Icon name="rotateLeft" size={13} stroke={1.9} />
                      <span className="uil-pop-title">
                        {t("settings-ui-layout.restore_all_dialog_title", {
                          scope: scopeLabelFor(effectiveScope),
                        })}
                      </span>
                    </div>
                    <button
                      type="button"
                      className="uil-float-close"
                      aria-label={t("settings-ui-layout.popover_close")}
                      onClick={() => setRestoreOpen(false)}
                    >
                      <Icon name="x" size={12} stroke={2.1} />
                    </button>
                  </div>

                  <div className="uil-restore-body">
                    <p className="uil-restore-summary" data-testid="uil-restore-public-summary">
                      {resetPlan.publicOps.length > 0
                        ? t("settings-ui-layout.restore_all_public_summary", {
                            regions: t("settings-ui-layout.history_summary_regions", { count: resetPlan.publicRegionCount }),
                            overrides: t("settings-ui-layout.history_summary_overrides", { count: resetPlan.publicOverrideCount }),
                          })
                        : t("settings-ui-layout.restore_all_public_none")}
                    </p>

                    {(resetPlan.privateOps.length > 0 || resetPlan.sidebarCustomized || resetPlan.overviewCustomized) && (
                      <div className="uil-restore-options">
                        {resetPlan.privateOps.length > 0 && (
                          <label className="uil-restore-check">
                            <input
                              type="checkbox"
                              data-testid="uil-restore-opt-private"
                              checked={restoreIncludePrivate}
                              onChange={(e) => setRestoreIncludePrivate(e.target.checked)}
                            />
                            <span>
                              {t("settings-ui-layout.restore_all_opt_private", {
                                assistant: assistantName,
                                count: resetPlan.privateOverrideCount,
                              })}
                            </span>
                          </label>
                        )}
                        {resetPlan.sidebarCustomized && (
                          <label className="uil-restore-check">
                            <input
                              type="checkbox"
                              data-testid="uil-restore-opt-sidebar"
                              checked={restoreIncludeSidebar}
                              onChange={(e) => setRestoreIncludeSidebar(e.target.checked)}
                            />
                            <span>{t("settings-ui-layout.restore_all_opt_sidebar")}</span>
                          </label>
                        )}
                        {resetPlan.overviewCustomized && (
                          <label className="uil-restore-check">
                            <input
                              type="checkbox"
                              data-testid="uil-restore-opt-overview"
                              checked={restoreIncludeOverview}
                              onChange={(e) => setRestoreIncludeOverview(e.target.checked)}
                            />
                            <span>{t("settings-ui-layout.restore_all_opt_overview")}</span>
                          </label>
                        )}
                      </div>
                    )}

                    <div className="uil-restore-reassurance">
                      <Icon name="info" size={12} className="shrink-0" />
                      <span>{t("settings-ui-layout.restore_all_history_note")}</span>
                    </div>
                  </div>

                  <div className="uil-restore-footer">
                    <button
                      type="button"
                      className="uil-subtle-btn"
                      data-testid="uil-restore-all-cancel"
                      onClick={() => setRestoreOpen(false)}
                    >
                      {t("settings-ui-layout.nav_group_cancel")}
                    </button>
                    <button
                      type="button"
                      className="uil-restore-confirm-btn"
                      data-testid="uil-restore-all-confirm"
                      disabled={!canConfirmRestoreAll}
                      onClick={() => void handleConfirmRestoreAll()}
                    >
                      {t("settings-ui-layout.restore_all_confirm")}
                    </button>
                  </div>
                </div>
              )}
            </div>
          </div>
        </div>

        <div className="uil-topbar-secondary-right">
          {/* Proportional Zoom Micro-Control */}
          <div className="uil-zoom-pill" data-testid="uil-zoom-control">
            <button
              type="button"
              className="uil-zoom-btn"
              data-testid="uil-zoom-out"
              aria-label={t("settings-ui-layout.zoom_out")}
              title={t("settings-ui-layout.zoom_out")}
              disabled={effectiveScale <= MIN_SCALE + 0.005}
              onClick={() => setCustomScale(Math.max(MIN_SCALE, Math.round((effectiveScale - ZOOM_STEP) * 100) / 100))}
            >
              <Icon name="minus" size={11} stroke={2.2} />
            </button>
            <button
              type="button"
              className="uil-zoom-readout"
              data-testid="uil-zoom-reset"
              title={t("settings-ui-layout.zoom_fit")}
              onClick={() => setCustomScale(null)}
            >
              {zoomPercent}%
            </button>
            <button
              type="button"
              className="uil-zoom-btn"
              data-testid="uil-zoom-in"
              aria-label={t("settings-ui-layout.zoom_in")}
              title={t("settings-ui-layout.zoom_in")}
              disabled={effectiveScale >= MAX_SCALE - 0.005}
              onClick={() => setCustomScale(Math.min(MAX_SCALE, Math.round((effectiveScale + ZOOM_STEP) * 100) / 100))}
            >
              <Icon name="plus" size={11} stroke={2.2} />
            </button>
          </div>

          {/* Show hidden X-Ray toggle */}
          <button
            type="button"
            className="uil-xray-btn"
            data-testid="uil-show-hidden-toggle"
            aria-pressed={showHidden}
            onClick={() => setShowHidden((v) => !v)}
          >
            <Icon name="eye" size={13} />
            <span>{t("settings-ui-layout.show_hidden_toggle", { count: totalHiddenCount })}</span>
          </button>
        </div>
      </div>
    </div>
  );

  // ── Proportionally Scaled 1:1 Real Pure Preview Stage ──
  const stageEl = (
    <div
      ref={stageViewportRef}
      className={previewDark ? "uil-stage-viewport dark" : "uil-stage-viewport"}
      data-theme={previewDark ? "dark" : "light"}
      data-testid="uil-canvas"
      data-zoom={String(zoomPercent)}
    >
      <div
        className="uil-scale-box"
        data-testid="uil-scale-box"
        style={{ width: scaledW, height: scaledH }}
      >
        <div
          className="uil-scale-inner"
          style={{
            width: baseW,
            height: baseH,
            transform: `scale(${effectiveScale})`,
          }}
        >
          <InterfaceLayoutPreview
            assistantName={assistantName}
            formFactor={formFactor}
            scene={scene}
            regionsById={regionsById}
            navArrangement={navArrangement}
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            showHidden={showHidden}
            pinnedSavedPrompts={previewPinnedSavedPrompts}
            onSelectZone={handleSelectZone}
            onSelectItem={handleSelectItem}
          />
        </div>
      </div>
    </div>
  );

  // ── Shared Linear 40px Region Body (used in BOTH Full-Site Feed & Fullscreen 340px Inspector) ──
  const renderRegionBody = (resolved: ResolvedWorkbenchRegion, opts: { compact: boolean; onlyHidden?: boolean }) => {
    const { region, items, limit, variant, offeredVariants, hubBacked } = resolved;
    const { compact, onlyHidden = false } = opts;

    const limitOptions = region.limitConfig?.options ?? [];
    const limitIdx = limit !== undefined ? limitOptions.indexOf(limit) : -1;
    const limitEditable = canWritePlacements && hubBacked && Boolean(region.limitConfig);

    const stepLimit = (delta: -1 | 1) => {
      if (!limitEditable || limitIdx < 0) return;
      const nextIdx = limitIdx + delta;
      if (nextIdx < 0 || nextIdx >= limitOptions.length) return;
      syncCanvasToRegion(region.id);
      handleLimitChange(region, limitOptions[nextIdx]!);
    };

    const hiddenCount = items.filter((e) => e.visibility === "hidden").length;
    const showOnlyHidden = onlyHidden || (compact && deckFilter === "hidden");
    const visibleItems = showOnlyHidden ? items.filter((e) => e.visibility === "hidden") : items;
    const modes = visibilityModesFor(region);

    const isOverviewCards = region.containerKind === "overview_cards";
    const reorderableCount = isOverviewCards
      ? items.length
      : items.filter((e) => !e.item.hostProtected && (e.source === "live" || e.source === "adoptable")).length;

    const renderActionRow = (entry: ResolvedWorkbenchItem) => {
      const { item, visibility, source } = entry;
      const isFocused = focusedItemId === item.id;
      const isLive = source === "live";
      const isAdoptable = source === "adoptable";
      const isDraggable = isOverviewCards
        ? items.length > 1
        : (isLive || isAdoptable) && canWritePlacements && reorderableCount > 1;
      const isDragging = dragId === item.id;
      const dropPos = dropTarget?.id === item.id ? dropTarget.pos : undefined;
      const canEditRow = isOverviewCards ? true : canWritePlacements && (isLive || isAdoptable);

      return (
        <div
          key={item.id}
          role="listitem"
          draggable={isDraggable}
          className="uil-linear-row"
          data-deck-row={item.id}
          data-entry-source={source}
          data-focused={isFocused ? "true" : undefined}
          data-dragging={isDragging ? "true" : undefined}
          data-drop-pos={dropPos}
          onDragStart={(e) => {
            if (!isDraggable) return;
            setDragId(item.id);
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("text/plain", item.id);
          }}
          onDragOver={(e) => {
            if (!isDraggable || !dragId || dragId === item.id) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = "move";
            const rect = e.currentTarget.getBoundingClientRect();
            const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
            setDropTarget((prev) => (prev && prev.id === item.id && prev.pos === pos ? prev : { id: item.id, pos }));
          }}
          onDrop={(e) => {
            if (!isDraggable) return;
            e.preventDefault();
            const sourceId = dragId || e.dataTransfer.getData("text/plain");
            if (sourceId && sourceId !== item.id) {
              syncCanvasToRegion(region.id);
              if (isOverviewCards) handleOverviewMoveItem(sourceId, item.id, dropPos ?? "before");
              else handleMoveItem(resolved, sourceId, item.id, dropPos ?? "before");
            }
            setDragId(null);
            setDropTarget(null);
          }}
          onDragEnd={() => {
            setDragId(null);
            setDropTarget(null);
          }}
        >
          {/* Column 1: Drag handle + Icon + Concise Name */}
          <div className="uil-linear-main" title={t(item.descKey)}>
            <button
              type="button"
              className="uil-drag-handle"
              disabled={!isDraggable}
              aria-label={t("settings-ui-layout.drag_reorder_hint")}
              title={t("settings-ui-layout.drag_reorder_hint")}
              onKeyDown={(e) => {
                if (!isDraggable) return;
                if (e.key === "ArrowUp") {
                  e.preventDefault();
                  syncCanvasToRegion(region.id);
                  if (isOverviewCards) handleOverviewReorder(item.id, -1);
                  else handleReorder(resolved, item.id, -1);
                } else if (e.key === "ArrowDown") {
                  e.preventDefault();
                  syncCanvasToRegion(region.id);
                  if (isOverviewCards) handleOverviewReorder(item.id, 1);
                  else handleReorder(resolved, item.id, 1);
                }
              }}
            >
              <Icon name="grip" size={12} />
            </button>
            <span className="uil-linear-icon">
              <Icon name={item.icon} size={14} stroke={1.85} />
            </span>
            <span className="uil-linear-name">{t(item.titleKey)}</span>
            {isAdoptable && visibility === "hidden" && (
              <span
                className="uil-new-dot"
                data-default-hidden-badge={item.id}
                title={t("settings-ui-layout.default_hidden_hint")}
              >
                {t("settings-ui-layout.new_badge")}
              </span>
            )}
            {!compact && <span className="uil-linear-sub">{t(item.descKey)}</span>}
          </div>

          {/* Column 2: Honest container-archetype placement switch (or host-protected lock) */}
          <div className="uil-linear-state">
            {source === "protected" || item.visibilityLocked ? (
              <span
                className="uil-lock-pill"
                data-visibility-locked={item.visibilityLocked ? "true" : undefined}
                title={t(item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
              >
                <Icon name="lock" size={11} />
                <span>{t("settings-ui-layout.protected_short")}</span>
              </span>
            ) : (
              <div
                className="uil-seg uil-seg-compact"
                data-disabled={!canEditRow ? "true" : undefined}
                role="group"
                aria-label={t(item.titleKey)}
              >
                {modes.map((mode) => (
                  <button
                    key={mode}
                    type="button"
                    className="uil-seg-btn"
                    disabled={!canEditRow}
                    data-vis-btn={`${item.id}:${mode}`}
                    aria-pressed={visibility === mode}
                    onClick={() => {
                      syncCanvasToRegion(region.id);
                      if (isOverviewCards) handleOverviewVisibilityChange(item.id, mode);
                      else handleVisibilityChange(region, entry, mode);
                    }}
                  >
                    {visibilityLabelFor(region, mode)}
                  </button>
                ))}
              </div>
            )}
          </div>

          {/* Column 3: Fixed-width named settings/capability management jump column (zero pseudo switches) */}
          <div className="uil-setting-col">
            {item.management && (
              <button
                type="button"
                className="uil-setting-link"
                data-jump-setting={item.management.route.category}
                title={formatLinkTitle(item.management)}
                onClick={() => jumpToManagement(item.management!, t(item.titleKey))}
              >
                <span>{formatLinkText(item.management, compact)}</span>
                <Icon name="arrowUpRight" size={11} stroke={2} />
              </button>
            )}
          </div>
        </div>
      );
    };

    return (
      <>
        {/* Compact 1-row visual style thumbnails */}
        {!onlyHidden && region.variants.length > 1 && (
          <div
            className="uil-inspector-block"
            data-testid={compact ? "uil-variants-section" : `uil-variants-${region.id}`}
          >
            <div className="uil-block-label">{t("settings-ui-layout.style_section")}</div>
            <div className="uil-style-strip">
              {region.variants.map((v) => {
                const selected = variant === v.id;
                const variantSelectable =
                  canWritePlacements && (v.id === "default" ? offeredVariants.length > 0 : offeredVariants.includes(v.id));
                return (
                  <button
                    key={v.id}
                    type="button"
                    className="uil-style-chip"
                    disabled={!variantSelectable && !selected}
                    data-variant-card={v.id}
                    data-slot-variant={`${region.id}:${v.id}`}
                    data-selected={selected ? "true" : undefined}
                    title={t(v.descKey)}
                    onClick={() => {
                      if (!variantSelectable) return;
                      syncCanvasToRegion(region.id);
                      handleVariantChange(region, v.id);
                    }}
                  >
                    <VariantThumb kind={v.thumb} />
                    <span className="uil-style-chip-label">{t(v.titleKey)}</span>
                  </button>
                );
              })}
            </div>
          </div>
        )}

        {/* Compact single-row display limit stepper */}
        {!onlyHidden && region.limitConfig && limit !== undefined && (
          <div className="uil-limit-row" data-testid={compact ? "uil-limit-control" : `uil-limit-${region.id}`}>
            <span className="uil-limit-row-label">{t(region.limitConfig.labelKey)}</span>
            <div className="uil-stepper" role="group" aria-label={t(region.limitConfig.labelKey)}>
              <button
                type="button"
                className="uil-step-btn"
                data-limit-step="dec"
                data-slot-limit-step={`${region.id}:dec`}
                aria-label={t("settings-ui-layout.limit_dec")}
                disabled={!limitEditable || limitIdx <= 0}
                onClick={() => stepLimit(-1)}
              >
                <Icon name="minus" size={11} stroke={2.2} />
              </button>
              <span className="uil-step-val" data-limit-value={String(limit)}>
                {formatLimitTextFor(region, limit)}
              </span>
              <button
                type="button"
                className="uil-step-btn"
                data-limit-step="inc"
                data-slot-limit-step={`${region.id}:inc`}
                aria-label={t("settings-ui-layout.limit_inc")}
                disabled={!limitEditable || limitIdx < 0 || limitIdx >= limitOptions.length - 1}
                onClick={() => stepLimit(1)}
              >
                <Icon name="plus" size={11} stroke={2.2} />
              </button>
            </div>
          </div>
        )}

        {/* Archetype 1: Grouped Navigation (`core/navigation.sidebar-pages`) — real sidebar-pages.ts delegation */}
        {region.containerKind === "grouped_nav" ? (
          !onlyHidden && (
            <div className="uil-list-section" data-testid="uil-placements-section">
              {creatingGroup && (
                <form
                  className="uil-new-group-bar"
                  data-testid="uil-new-group-form"
                  onSubmit={(e) => {
                    e.preventDefault();
                    syncCanvasToRegion(region.id);
                    handleCreateNavGroup();
                  }}
                >
                  <input
                    type="text"
                    className="uil-new-group-input"
                    data-testid="uil-new-group-input"
                    autoFocus
                    value={newGroupName}
                    placeholder={t("settings-ui-layout.nav_new_group_placeholder")}
                    onChange={(e) => setNewGroupName(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Escape") {
                        e.stopPropagation();
                        setCreatingGroup(false);
                        setNewGroupName("");
                      }
                    }}
                  />
                  <button
                    type="submit"
                    className="uil-new-group-submit"
                    data-testid="uil-new-group-submit"
                    disabled={!newGroupName.trim()}
                  >
                    {t("settings-ui-layout.nav_group_create")}
                  </button>
                  <button
                    type="button"
                    className="uil-subtle-btn"
                    onClick={() => {
                      setCreatingGroup(false);
                      setNewGroupName("");
                    }}
                  >
                    {t("settings-ui-layout.nav_group_cancel")}
                  </button>
                </form>
              )}

              <div className="uil-list-head">
                <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
                <button
                  type="button"
                  className="uil-subtle-btn uil-new-group-trigger"
                  data-testid="uil-new-group-btn"
                  onClick={() => {
                    syncCanvasToRegion(region.id);
                    setCreatingGroup((v) => !v);
                  }}
                >
                  <Icon name="plus" size={11} stroke={2.2} />
                  <span>{t("settings-ui-layout.nav_new_group")}</span>
                </button>
              </div>

              <div className="uil-nav-groups" data-testid="uil-nav-groups">
                {[
                  { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false, pages: navArrangement.top },
                  ...navArrangement.groups.map((g) => ({
                    id: g.id,
                    label: g.title || g.id,
                    custom: g.id.startsWith("u:"),
                    pages: g.pages,
                  })),
                  { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false, pages: navArrangement.more },
                ].map((group) => (
                  <div
                    key={group.id || "__top__"}
                    className="uil-nav-group-sec"
                    data-nav-group-section={group.id || "top"}
                    data-group-drop={dropGroupId === group.id ? "true" : undefined}
                    onDragOver={(e) => {
                      if (!dragId) return;
                      e.preventDefault();
                      e.dataTransfer.dropEffect = "move";
                      if (dropGroupId !== group.id) setDropGroupId(group.id);
                    }}
                    onDragLeave={(e) => {
                      if (e.currentTarget.contains(e.relatedTarget as Node | null)) return;
                      if (dropGroupId === group.id) setDropGroupId(null);
                    }}
                    onDrop={(e) => {
                      e.preventDefault();
                      const sourceKey = dragId || e.dataTransfer.getData("text/plain");
                      if (sourceKey && !dropTarget) {
                        syncCanvasToRegion(region.id);
                        const pre = latestSessionRef.current.payload;
                        movePageIn(navArrangement, sourceKey, { to: group.id, first: true });
                        recordSyncEdit(pre);
                      }
                      setDragId(null);
                      setDropTarget(null);
                      setDropGroupId(null);
                    }}
                  >
                    <div className="uil-nav-group-head">
                      {renamingGroupId === group.id ? (
                        <form
                          className="flex flex-1 items-center gap-1.5"
                          onSubmit={(e) => {
                            e.preventDefault();
                            handleCommitRenameGroup(group.id);
                          }}
                        >
                          <input
                            type="text"
                            className="uil-new-group-input h-5"
                            autoFocus
                            value={renameGroupValue}
                            onChange={(e) => setRenameGroupValue(e.target.value)}
                            onKeyDown={(e) => {
                              if (e.key === "Escape") {
                                e.stopPropagation();
                                setRenamingGroupId(null);
                              }
                            }}
                          />
                          <button type="submit" className="uil-subtle-btn">
                            {t("settings-ui-layout.nav_group_save")}
                          </button>
                        </form>
                      ) : (
                        <>
                          <span className="uil-nav-group-name">{group.label}</span>
                          <span className="uil-nav-group-count">{group.pages.length}</span>
                          {group.custom && (
                            <div className="ml-auto flex items-center gap-0.5">
                              <button
                                type="button"
                                className="uil-nav-group-action"
                                data-rename-group={group.id}
                                aria-label={t("settings-ui-layout.nav_group_rename")}
                                title={t("settings-ui-layout.nav_group_rename")}
                                onClick={() => {
                                  setRenamingGroupId(group.id);
                                  setRenameGroupValue(group.label);
                                }}
                              >
                                <Icon name="pencil" size={11} />
                              </button>
                              <button
                                type="button"
                                className="uil-nav-group-del"
                                data-delete-group={group.id}
                                aria-label={t("settings-ui-layout.nav_group_delete")}
                                title={t("settings-ui-layout.nav_group_delete")}
                                onClick={() => {
                                  syncCanvasToRegion(region.id);
                                  handleDeleteNavGroup(group.id);
                                }}
                              >
                                <Icon name="trash" size={12} />
                              </button>
                            </div>
                          )}
                        </>
                      )}
                    </div>

                    {group.pages.length === 0 ? (
                      <div className="uil-nav-group-empty">{t("settings-ui-layout.nav_group_empty")}</div>
                    ) : (
                      <div className="uil-linear-list" role="list">
                        {group.pages.map((page) => {
                          const itemId = navPagePlacementId(page.k);
                          const management = SIDEBAR_PAGE_MANAGEMENT[page.k];
                          const isFocused = focusedItemId === itemId;
                          const isDragging = dragId === page.k;
                          const dropPos = dropTarget?.id === page.k ? dropTarget.pos : undefined;
                          const currentGroup = navPageGroupOf(page.k);

                          return (
                            <div
                              key={page.k}
                              role="listitem"
                              draggable
                              className="uil-linear-row uil-linear-nav-row"
                              data-deck-row={itemId}
                              data-nav-page-key={page.k}
                              data-focused={isFocused ? "true" : undefined}
                              data-dragging={isDragging ? "true" : undefined}
                              data-drop-pos={dropPos}
                              onDragStart={(e) => {
                                setDragId(page.k);
                                e.dataTransfer.effectAllowed = "move";
                                e.dataTransfer.setData("text/plain", page.k);
                              }}
                              onDragOver={(e) => {
                                if (!dragId || dragId === page.k) return;
                                e.preventDefault();
                                e.stopPropagation();
                                e.dataTransfer.dropEffect = "move";
                                const rect = e.currentTarget.getBoundingClientRect();
                                const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                                setDropTarget((prev) => (prev && prev.id === page.k && prev.pos === pos ? prev : { id: page.k, pos }));
                                if (dropGroupId !== group.id) setDropGroupId(group.id);
                              }}
                              onDrop={(e) => {
                                e.preventDefault();
                                e.stopPropagation();
                                const sourceKey = dragId || e.dataTransfer.getData("text/plain");
                                if (sourceKey && sourceKey !== page.k) {
                                  syncCanvasToRegion(region.id);
                                  const pre = latestSessionRef.current.payload;
                                  movePageIn(navArrangement, sourceKey, {
                                    near: page.k,
                                    after: dropPos === "after",
                                  });
                                  recordSyncEdit(pre);
                                }
                                setDragId(null);
                                setDropTarget(null);
                                setDropGroupId(null);
                              }}
                              onDragEnd={() => {
                                setDragId(null);
                                setDropTarget(null);
                                setDropGroupId(null);
                              }}
                            >
                              <div className="uil-linear-main" title={page.label}>
                                <button
                                  type="button"
                                  className="uil-drag-handle"
                                  aria-label={t("settings-ui-layout.drag_reorder_hint")}
                                  title={t("settings-ui-layout.drag_reorder_hint")}
                                  onKeyDown={(e) => {
                                    if (e.key === "ArrowUp") {
                                      e.preventDefault();
                                      syncCanvasToRegion(region.id);
                                      const pre = latestSessionRef.current.payload;
                                      movePage(navArrangement.keys, page.k, -1);
                                      recordSyncEdit(pre);
                                    } else if (e.key === "ArrowDown") {
                                      e.preventDefault();
                                      syncCanvasToRegion(region.id);
                                      const pre = latestSessionRef.current.payload;
                                      movePage(navArrangement.keys, page.k, 1);
                                      recordSyncEdit(pre);
                                    }
                                  }}
                                >
                                  <Icon name="grip" size={12} />
                                </button>
                                <span className="uil-linear-icon">
                                  <Icon name={page.icon} size={14} stroke={1.85} />
                                </span>
                                <span className="uil-linear-name">{page.label}</span>
                              </div>

                              <div className="uil-linear-state">
                                <select
                                  className="uil-group-select"
                                  data-group-select={page.k}
                                  aria-label={`${page.label} · ${t("settings-ui-layout.nav_move_group_aria")}`}
                                  value={currentGroup}
                                  onChange={(e) => {
                                    syncCanvasToRegion(region.id);
                                    handleMoveNavPageToGroup(page.k, e.target.value);
                                  }}
                                >
                                  {navGroupOptions.map((opt) => (
                                    <option key={opt.id || "__top__"} value={opt.id}>
                                      {opt.label}
                                    </option>
                                  ))}
                                </select>
                              </div>

                              <div className="uil-setting-col">
                                {management && (
                                  <button
                                    type="button"
                                    className="uil-setting-link"
                                    data-jump-setting={management.route.category}
                                    title={formatLinkTitle(management)}
                                    onClick={() => jumpToManagement(management, page.label)}
                                  >
                                    <span>{formatLinkText(management, compact)}</span>
                                    <Icon name="arrowUpRight" size={11} stroke={2} />
                                  </button>
                                )}
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </div>
          )
        ) : (
          items.length > 0 && (
            <div
              className="uil-list-section"
              data-testid={compact ? "uil-placements-section" : `uil-placements-${region.id}`}
            >
              {compact && (
                <div className="uil-list-head">
                  <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
                  <div className="uil-filter-tabs" role="group" aria-label={t("settings-ui-layout.deck_placements_title")}>
                    <button
                      type="button"
                      className="uil-filter-tab"
                      data-deck-filter="all"
                      aria-pressed={deckFilter === "all"}
                      onClick={() => setDeckFilter("all")}
                    >
                      {t("settings-ui-layout.filter_all")}
                    </button>
                    <button
                      type="button"
                      className="uil-filter-tab"
                      data-deck-filter="hidden"
                      aria-pressed={deckFilter === "hidden"}
                      onClick={() => setDeckFilter("hidden")}
                    >
                      {t("settings-ui-layout.filter_hidden", { count: hiddenCount })}
                    </button>
                  </div>
                </div>
              )}

              {visibleItems.length === 0 ? (
                <p className="uil-empty-note">{t("settings-ui-layout.filter_empty")}</p>
              ) : (() => {
                const hasOverflowSections =
                  !showOnlyHidden &&
                  region.containerKind === "ordered_with_more" &&
                  visibleItems.some((e) => e.visibility === "more" || e.item.defaultVisibility === "more");

                if (!hasOverflowSections) {
                  return (
                    <div className="uil-linear-list" role="list">
                      {visibleItems.map(renderActionRow)}
                    </div>
                  );
                }

                const pinnedList: ResolvedWorkbenchItem[] = [];
                const moreList: ResolvedWorkbenchItem[] = [];
                const hiddenList: ResolvedWorkbenchItem[] = [];
                for (const entry of visibleItems) {
                  if (entry.visibility === "pinned") pinnedList.push(entry);
                  else if (entry.visibility === "more") moreList.push(entry);
                  else hiddenList.push(entry);
                }
                const sections = [
                  { key: "pinned", label: t("settings-ui-layout.section_exposed"), items: pinnedList },
                  { key: "more", label: t("settings-ui-layout.section_in_more"), items: moreList },
                  { key: "hidden", label: t("settings-ui-layout.section_hidden"), items: hiddenList },
                ].filter((sec) => sec.items.length > 0);

                return (
                  <div className="uil-nav-groups" data-testid="uil-action-sections">
                    {sections.map((sec) => (
                      <div key={sec.key} className="uil-nav-group-sec" data-action-section={sec.key}>
                        <div className="uil-nav-group-head">
                          <span className="uil-nav-group-name">{sec.label}</span>
                          <span className="uil-nav-group-count">{sec.items.length}</span>
                        </div>
                        <div className="uil-linear-list" role="list">
                          {sec.items.map(renderActionRow)}
                        </div>
                      </div>
                    ))}
                  </div>
                );
              })()}
            </div>
          )
        )}
      </>
    );
  };

  // ── Assistant-Private Saved Prompts Body (shared between Feed card & Fullscreen Inspector) ──
  const renderPrivateSavedPromptsBody = (opts: { compact: boolean; onlyHidden?: boolean }) => {
    const { compact, onlyHidden = false } = opts;
    const showOnlyHidden = onlyHidden || (compact && deckFilter === "hidden");
    const visibleItems = showOnlyHidden
      ? privateResolved.items.filter((entry) => entry.visibility === "hidden")
      : privateResolved.items;
    const modes: readonly UIPlacementVisibility[] = ["pinned", "more", "hidden"];

    const renderPromptRow = (entry: ResolvedSavedPromptPlacement) => {
      const isLive = entry.source === "live";
      const isDraggable = isLive && canWritePrivate && privateResolved.liveEntryIds.length > 1;
      const isDragging = dragId === entry.id;
      const dropPos = dropTarget?.id === entry.id ? dropTarget.pos : undefined;
      const displayLabel = entry.name ? `/${entry.name}` : t("settings-ui-layout.private_loading_prompt");

      return (
        <div
          key={entry.id}
          role="listitem"
          draggable={isDraggable}
          className="uil-linear-row"
          data-deck-row={entry.id}
          data-private-prompt-row={entry.promptId}
          data-entry-source={entry.source}
          data-dragging={isDragging ? "true" : undefined}
          data-drop-pos={dropPos}
          onDragStart={(e) => {
            if (!isDraggable) return;
            setDragId(entry.id);
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("text/plain", entry.id);
          }}
          onDragOver={(e) => {
            if (!isDraggable || !dragId || dragId === entry.id) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = "move";
            const rect = e.currentTarget.getBoundingClientRect();
            const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
            setDropTarget((prev) => (prev && prev.id === entry.id && prev.pos === pos ? prev : { id: entry.id, pos }));
          }}
          onDrop={(e) => {
            if (!isDraggable) return;
            e.preventDefault();
            const sourceId = dragId || e.dataTransfer.getData("text/plain");
            if (sourceId && sourceId !== entry.id) {
              handlePrivateMoveItem(sourceId, entry.id, dropPos ?? "before");
            }
            setDragId(null);
            setDropTarget(null);
          }}
          onDragEnd={() => {
            setDragId(null);
            setDropTarget(null);
          }}
        >
          <div className="uil-linear-main" title={entry.text || displayLabel}>
            <button
              type="button"
              className="uil-drag-handle"
              disabled={!isDraggable}
              aria-label={t("settings-ui-layout.drag_reorder_hint")}
              title={t("settings-ui-layout.drag_reorder_hint")}
              onKeyDown={(e) => {
                if (!isDraggable) return;
                if (e.key === "ArrowUp") {
                  e.preventDefault();
                  handlePrivateReorder(entry.id, -1);
                } else if (e.key === "ArrowDown") {
                  e.preventDefault();
                  handlePrivateReorder(entry.id, 1);
                }
              }}
            >
              <Icon name="grip" size={12} />
            </button>
            <span className="uil-linear-icon">
              <Icon name="spark" size={14} stroke={1.85} />
            </span>
            <span className="uil-linear-name">{displayLabel}</span>
            {!compact && entry.text && <span className="uil-linear-sub">{entry.text}</span>}
          </div>

          <div className="uil-linear-state">
            <div
              className="uil-seg uil-seg-compact"
              data-disabled={!canWritePrivate ? "true" : undefined}
              role="group"
              aria-label={displayLabel}
            >
              {modes.map((mode) => (
                <button
                  key={mode}
                  type="button"
                  className="uil-seg-btn"
                  disabled={!canWritePrivate}
                  data-vis-btn={`${entry.id}:${mode}`}
                  aria-pressed={entry.visibility === mode}
                  onClick={() => handlePrivateVisibilityChange(entry, mode)}
                >
                  {t(`settings-ui-layout.vis_${mode}`)}
                </button>
              ))}
            </div>
          </div>
        </div>
      );
    };

    const pinnedList: ResolvedSavedPromptPlacement[] = [];
    const moreList: ResolvedSavedPromptPlacement[] = [];
    const hiddenList: ResolvedSavedPromptPlacement[] = [];
    for (const entry of visibleItems) {
      if (entry.visibility === "pinned") pinnedList.push(entry);
      else if (entry.visibility === "more") moreList.push(entry);
      else hiddenList.push(entry);
    }
    const sections = [
      { key: "pinned", label: t("settings-ui-layout.section_exposed"), items: pinnedList },
      { key: "more", label: t("settings-ui-layout.section_in_more"), items: moreList },
      { key: "hidden", label: t("settings-ui-layout.section_hidden"), items: hiddenList },
    ].filter((sec) => sec.items.length > 0);

    return (
      <>
        <p className="uil-private-desc">
          {t("settings-ui-layout.private_saved_prompts_desc", { assistant: assistantName })}
        </p>

        {privateReadOnlyReason === "unsupported" && (
          <div className="uil-private-banner" role="status" data-testid="uil-private-readonly-banner" data-reason="unsupported">
            <Icon name="info" size={13} className="shrink-0 text-ink-2" />
            <span>{t("settings-ui-layout.private_readonly_unsupported", { assistant: assistantName })}</span>
          </div>
        )}
        {privateReadOnlyReason === "owner_unavailable" && (
          <div className="uil-private-banner" role="status" data-testid="uil-private-readonly-banner" data-reason="owner_unavailable">
            <Icon name="warning" size={13} className="shrink-0 text-orange" />
            <span>{t("settings-ui-layout.private_readonly_offline", { assistant: assistantName })}</span>
          </div>
        )}
        {privateConflictNotice && (
          <div className="uil-private-banner" role="status" data-testid="uil-private-conflict-banner">
            <Icon name="info" size={13} className="shrink-0 text-accent-ink" />
            <span>{privateConflictNotice}</span>
            <button
              type="button"
              className="uil-subtle-btn ml-auto"
              onClick={() => setPrivateConflictNotice(null)}
            >
              {t("settings-ui-layout.popover_close")}
            </button>
          </div>
        )}

        <div className="uil-list-section" data-testid="uil-private-saved-prompts-list">
          {visibleItems.length === 0 ? (
            <div className="uil-private-empty" data-testid="uil-private-saved-prompts-empty">
              <span>
                {showOnlyHidden
                  ? t("settings-ui-layout.filter_empty")
                  : t("settings-ui-layout.private_empty", { assistant: assistantName })}
              </span>
              {!showOnlyHidden && (
                <button
                  type="button"
                  className="uil-setting-link"
                  data-jump-setting="skills"
                  onClick={() =>
                    jumpToManagement(savedPromptsManagementLink, t("settings-ui-layout.slot_composer_saved_prompts"))
                  }
                >
                  <span>{formatLinkText(savedPromptsManagementLink, false)}</span>
                  <Icon name="arrowUpRight" size={11} stroke={2} />
                </button>
              )}
            </div>
          ) : (
            <div className="uil-nav-groups" data-testid="uil-private-action-sections">
              {sections.map((sec) => (
                <div key={sec.key} className="uil-nav-group-sec" data-action-section={sec.key}>
                  <div className="uil-nav-group-head">
                    <span className="uil-nav-group-name">{sec.label}</span>
                    <span className="uil-nav-group-count">{sec.items.length}</span>
                  </div>
                  <div className="uil-linear-list" role="list">
                    {sec.items.map(renderPromptRow)}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </>
    );
  };

  // ── Fullscreen Right 340px Inspector ───────────────────
  const isPrivateActive = activeRegionId === COMPOSER_SAVED_PROMPTS_REGION;
  const activePlatformHint = isPrivateActive
    ? t("settings-ui-layout.slot_composer_saved_prompts_hint", { assistant: assistantName })
    : t("settings-ui-layout.platforms_hint", {
        platforms: formatClients(activeRegion.clients),
      });
  const canResetActive = isPrivateActive
    ? canWritePrivate && privateResolved.modified
    : activeRegion.id === "core/navigation.sidebar-pages"
      ? sidebarNavModified
      : activeRegion.id === "core/overview.cards-and-sections"
        ? overviewModified
        : canWritePlacements && activeResolved.modified;

  const inspectorEl = (
    <section
      className="uil-inspector uil-inspector-side"
      data-testid="uil-control-deck"
      aria-label={t(isPrivateActive ? "settings-ui-layout.slot_composer_saved_prompts" : activeRegion.titleKey)}
    >
      <div className="uil-inspector-head" data-private-head={isPrivateActive ? "true" : undefined}>
        <div className="uil-inspector-title-wrap">
          <Icon name={isPrivateActive ? "spark" : activeRegion.icon} size={15} stroke={1.9} />
          <h2 className="uil-inspector-title">
            {t(isPrivateActive ? "settings-ui-layout.slot_composer_saved_prompts" : activeRegion.titleKey)}
          </h2>
          {isPrivateActive && (
            <span className="uil-private-badge" data-testid="uil-private-owner-badge">
              {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
            </span>
          )}
          <div className="uil-info-wrap">
            <button
              type="button"
              className="uil-info-btn"
              data-testid="uil-platform-info"
              aria-label={activePlatformHint}
              title={activePlatformHint}
              aria-expanded={openInfoRegionId === activeRegionId}
              onClick={() => setOpenInfoRegionId((cur) => (cur === activeRegionId ? null : activeRegionId))}
            >
              <Icon name="info" size={13} />
            </button>
            {openInfoRegionId === activeRegionId && (
              <div className="uil-info-pop" role="tooltip">
                {activePlatformHint}
              </div>
            )}
          </div>
        </div>

        <div className="uil-inspector-head-actions">
          <button
            type="button"
            className="uil-subtle-btn"
            onClick={() => setDeckTab((tab) => (tab === "all" ? "current" : "all"))}
          >
            {t(deckTab === "all" ? "settings-ui-layout.deck_back_area" : "settings-ui-layout.deck_all_areas")}
          </button>
          <button
            type="button"
            className="uil-subtle-btn"
            data-testid="uil-reset-slot"
            disabled={!canResetActive}
            onClick={() => (isPrivateActive ? handleResetPrivateSavedPrompts() : handleResetRegion(activeResolved))}
          >
            {t("settings-ui-layout.reset_slot")}
          </button>
        </div>
      </div>

      <div className="uil-inspector-body">
        {deckTab === "current" ? (
          isPrivateActive ? (
            renderPrivateSavedPromptsBody({ compact: true })
          ) : (
            renderRegionBody(activeResolved, { compact: true })
          )
        ) : (
          <div className="uil-all-list" data-testid="uil-all-regions-grid">
            {WORKBENCH_REGIONS.map((region) => (
              <button
                key={region.id}
                type="button"
                className="uil-all-row"
                data-active={region.id === activeRegionId ? "true" : undefined}
                onClick={() => focusRegion(region.id)}
              >
                <Icon name={region.icon} size={14} />
                <span className="uil-all-row-name">{t(region.titleKey)}</span>
                <span className="uil-all-row-desc">{t(region.descKey)}</span>
                {region.id === activeRegionId && <Icon name="check" size={13} />}
              </button>
            ))}
            <button
              type="button"
              className="uil-all-row"
              data-active={isPrivateActive ? "true" : undefined}
              onClick={() => focusRegion(COMPOSER_SAVED_PROMPTS_REGION)}
            >
              <Icon name="spark" size={14} />
              <span className="uil-all-row-name">{t("settings-ui-layout.slot_composer_saved_prompts")}</span>
              <span className="uil-all-row-desc">
                {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
              </span>
              {isPrivateActive && <Icon name="check" size={13} />}
            </button>
          </div>
        )}
      </div>
    </section>
  );

  // ── Non-Fullscreen Full-Site UI Components Vertical Feed ──
  const feedDomains = useMemo(() => {
    return WORKBENCH_DOMAINS.filter(
      (domain) =>
        feedFilter === "all" ||
        feedFilter === "modified" ||
        feedFilter === "hidden" ||
        feedFilter === domain.id,
    )
      .map((domain) => {
        const domainRegions = resolvedRegions.filter((res) => {
          if (res.region.domain !== domain.id) return false;
          if (feedFilter === "modified") return res.modified;
          if (feedFilter === "hidden") return res.items.some((e) => e.visibility === "hidden");
          return true;
        });
        return { domain, regions: domainRegions };
      })
      .filter((g) => g.regions.length > 0);
  }, [feedFilter, resolvedRegions]);

  const showPrivateSavedPromptsInFeed =
    feedFilter === "all" ||
    feedFilter === "chat" ||
    (feedFilter === "modified" && privateResolved.modified) ||
    (feedFilter === "hidden" && privateHiddenCount > 0);

  const privateSavedPromptsHint = t("settings-ui-layout.slot_composer_saved_prompts_hint", {
    assistant: assistantName,
  });

  const feedEl = (
    <div className="uil-feed" data-testid="uil-feed">
      <div
        className="uil-feed-bar"
        data-testid="uil-feed-filters"
        role="group"
        aria-label={t("settings-ui-layout.feed_aria")}
      >
        <button
          type="button"
          className="uil-feed-pill"
          data-feed-filter="all"
          aria-pressed={feedFilter === "all"}
          onClick={() => setFeedFilter("all")}
        >
          {t("settings-ui-layout.feed_all", { count: WORKBENCH_REGIONS.length + 1 })}
        </button>
        {WORKBENCH_DOMAINS.map((domain) => (
          <button
            key={domain.id}
            type="button"
            className="uil-feed-pill"
            data-feed-filter={domain.id}
            aria-pressed={feedFilter === domain.id}
            onClick={() => setFeedFilter(domain.id)}
          >
            {t(domain.titleKey)}
          </button>
        ))}
        <button
          type="button"
          className="uil-feed-pill"
          data-feed-filter="modified"
          aria-pressed={feedFilter === "modified"}
          onClick={() => setFeedFilter("modified")}
        >
          {t("settings-ui-layout.feed_modified", { count: modifiedRegionCount })}
        </button>
        <button
          type="button"
          className="uil-feed-pill"
          data-feed-filter="hidden"
          aria-pressed={feedFilter === "hidden"}
          onClick={() => setFeedFilter("hidden")}
        >
          {t("settings-ui-layout.feed_hidden", { count: totalHiddenCount })}
        </button>
      </div>

      {feedDomains.length === 0 && !showPrivateSavedPromptsInFeed ? (
        <div className="uil-feed-empty">
          <p className="uil-empty-note">
            {t(feedFilter === "modified" ? "settings-ui-layout.feed_empty_modified" : "settings-ui-layout.filter_empty")}
          </p>
        </div>
      ) : (
        <>
        {feedDomains.map(({ domain, regions }) => (
          <div key={domain.id} className="uil-feed-domain" data-feed-domain={domain.id}>
            <div className="uil-feed-domain-head">
              <span className="uil-feed-domain-title">{t(domain.titleKey)}</span>
              <span className="uil-feed-domain-count">{regions.length}</span>
            </div>

            <div className="uil-feed-cards">
              {regions.map((resolved) => {
                const { region, modified } = resolved;
                const regionPlatformHint = t("settings-ui-layout.platforms_hint", {
                  platforms: formatClients(region.clients),
                });
                const isActiveCard = region.id === activeRegionId;
                const canResetCard =
                  region.id === "core/navigation.sidebar-pages"
                    ? sidebarNavModified
                    : region.id === "core/overview.cards-and-sections"
                      ? overviewModified
                      : canWritePlacements && modified;

                return (
                  <section
                    key={region.id}
                    ref={(el) => {
                      feedCardRefs.current.set(region.id, el);
                    }}
                    className="uil-feed-card"
                    data-feed-slot={region.id}
                    data-active={isActiveCard ? "true" : undefined}
                    aria-label={t(region.titleKey)}
                  >
                    <div className="uil-inspector-head">
                      <div className="uil-inspector-title-wrap">
                        <Icon name={region.icon} size={15} stroke={1.9} />
                        <h3 className="uil-inspector-title">{t(region.titleKey)}</h3>
                        {modified && (
                          <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
                        )}
                        <div className="uil-info-wrap">
                          <button
                            type="button"
                            className="uil-info-btn"
                            data-testid={isActiveCard ? "uil-platform-info" : undefined}
                            data-slot-info={region.id}
                            aria-label={regionPlatformHint}
                            title={regionPlatformHint}
                            aria-expanded={openInfoRegionId === region.id}
                            onClick={() => setOpenInfoRegionId((cur) => (cur === region.id ? null : region.id))}
                          >
                            <Icon name="info" size={13} />
                          </button>
                          {openInfoRegionId === region.id && (
                            <div className="uil-info-pop" role="tooltip">
                              {regionPlatformHint}
                            </div>
                          )}
                        </div>
                      </div>

                      <div className="uil-inspector-head-actions">
                        <button
                          type="button"
                          className="uil-subtle-btn uil-locate-canvas-btn"
                          data-feed-locate={region.id}
                          onClick={() => focusRegion(region.id, { scrollCanvas: true })}
                        >
                          <Icon name="locate" size={12} stroke={1.9} />
                          <span>{t("settings-ui-layout.feed_locate_canvas")}</span>
                        </button>
                        <button
                          type="button"
                          className="uil-subtle-btn"
                          data-feed-reset={region.id}
                          disabled={!canResetCard}
                          onClick={() => handleResetRegion(resolved)}
                        >
                          {t("settings-ui-layout.reset_slot")}
                        </button>
                      </div>
                    </div>

                    <div className="uil-inspector-body">
                      {renderRegionBody(resolved, { compact: false, onlyHidden: feedFilter === "hidden" })}
                    </div>
                  </section>
                );
              })}
            </div>
          </div>
        ))}

        {showPrivateSavedPromptsInFeed && (
          <div
            className="uil-feed-domain"
            data-feed-domain="assistant-private"
            data-testid="uil-private-saved-prompts-section"
          >
            <div className="uil-feed-domain-head">
              <span className="uil-feed-domain-title">
                {t("settings-ui-layout.private_domain_title", { assistant: assistantName })}
              </span>
              <span className="uil-feed-domain-count">1</span>
            </div>

            <div className="uil-feed-cards">
              <section
                ref={(el) => {
                  feedCardRefs.current.set(COMPOSER_SAVED_PROMPTS_REGION, el);
                }}
                className="uil-feed-card"
                data-feed-slot={COMPOSER_SAVED_PROMPTS_REGION}
                data-owner-kind="assistant_private"
                data-owner-manager={shownManagerId}
                data-active={isPrivateActive ? "true" : undefined}
                aria-label={t("settings-ui-layout.slot_composer_saved_prompts")}
              >
                <div className="uil-inspector-head" data-private-head="true">
                  <div className="uil-inspector-title-wrap">
                    <Icon name="spark" size={15} stroke={1.9} />
                    <h3 className="uil-inspector-title">{t("settings-ui-layout.slot_composer_saved_prompts")}</h3>
                    <span className="uil-private-badge" data-testid="uil-private-owner-badge">
                      <Icon name="lock" size={10} />
                      <span>{t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}</span>
                    </span>
                    {privateResolved.modified && (
                      <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
                    )}
                    <div className="uil-info-wrap">
                      <button
                        type="button"
                        className="uil-info-btn"
                        data-slot-info={COMPOSER_SAVED_PROMPTS_REGION}
                        aria-label={privateSavedPromptsHint}
                        title={privateSavedPromptsHint}
                        aria-expanded={openInfoRegionId === COMPOSER_SAVED_PROMPTS_REGION}
                        onClick={() =>
                          setOpenInfoRegionId((cur) =>
                            cur === COMPOSER_SAVED_PROMPTS_REGION ? null : COMPOSER_SAVED_PROMPTS_REGION,
                          )
                        }
                      >
                        <Icon name="info" size={13} />
                      </button>
                      {openInfoRegionId === COMPOSER_SAVED_PROMPTS_REGION && (
                        <div className="uil-info-pop" role="tooltip">
                          {privateSavedPromptsHint}
                        </div>
                      )}
                    </div>
                  </div>

                  <div className="uil-inspector-head-actions">
                    <button
                      type="button"
                      className="uil-setting-link"
                      data-testid="uil-manage-saved-prompts"
                      data-jump-setting="skills"
                      title={formatLinkTitle(savedPromptsManagementLink)}
                      onClick={() =>
                        jumpToManagement(
                          savedPromptsManagementLink,
                          t("settings-ui-layout.slot_composer_saved_prompts"),
                        )
                      }
                    >
                      <span>{formatLinkText(savedPromptsManagementLink, false)}</span>
                      <Icon name="arrowUpRight" size={11} stroke={2} />
                    </button>
                    <button
                      type="button"
                      className="uil-subtle-btn"
                      data-testid="uil-private-reset"
                      data-feed-reset={COMPOSER_SAVED_PROMPTS_REGION}
                      disabled={!canWritePrivate || !privateResolved.modified}
                      onClick={handleResetPrivateSavedPrompts}
                    >
                      {t("settings-ui-layout.reset_slot")}
                    </button>
                  </div>
                </div>

                <div className="uil-inspector-body">
                  {renderPrivateSavedPromptsBody({ compact: false, onlyHidden: feedFilter === "hidden" })}
                </div>
              </section>
            </div>
          </div>
        )}
        </>
      )}
    </div>
  );

  const workbenchContent = (
    <div
      ref={workbenchRef}
      className="uil-root"
      data-interface-layout-page=""
      data-uil-fullscreen={fullscreen ? "true" : undefined}
      data-testid="interface-layout-page"
    >
      {fullscreen ? (
        <div className="uil-fs-shell">
          {topbarEl}
          {statusBannerEl}
          <div className="uil-fs-body">
            <div className="uil-fs-stage-col">{stageEl}</div>
            {inspectorOpen && <aside className="uil-fs-inspector-col">{inspectorEl}</aside>}
          </div>
        </div>
      ) : (
        <>
          {statusBannerEl}
          <div className="uil-workbench">
            {topbarEl}
            {stageEl}
          </div>
          {feedEl}
        </>
      )}
    </div>
  );

  // ── Notion-style 36px Independent Portal Floating Micro-Bar ──
  const floatNavKey = floatBar ? parseNavPagePlacementId(floatBar.itemId) : null;
  const floatNavPage = useMemo(
    () => (floatNavKey ? purePages.find((p) => p.k === floatNavKey) : undefined),
    [floatNavKey, purePages],
  );
  const floatCatalogItem = floatBar ? getWorkbenchItem(floatBar.itemId) : undefined;
  const floatResolvedRegion = floatBar ? regionsById.get(floatBar.regionId) : undefined;
  const floatResolvedItem = floatResolvedRegion?.items.find((e) => e.item.id === floatBar?.itemId);
  const floatLabel = floatNavPage?.label ?? (floatCatalogItem ? t(floatCatalogItem.item.titleKey) : "");
  const floatManagement = floatNavKey
    ? SIDEBAR_PAGE_MANAGEMENT[floatNavKey]
    : floatCatalogItem?.item.management;

  const floatBarPortal =
    floatBar && (floatResolvedItem || floatNavPage) && typeof document !== "undefined"
      ? createPortal(
          <div
            ref={floatBarRef}
            className="uil-float-bar"
            data-uil-float-bar="true"
            role="dialog"
            aria-label={floatLabel}
            data-testid="uil-quick-popover"
            style={
              floatCoords
                ? { left: floatCoords.left, top: floatCoords.top }
                : { left: 12, top: 12, visibility: "hidden" }
            }
          >
            {floatNavKey ? (
              <select
                className="uil-float-group-select"
                data-testid="uil-float-group-select"
                aria-label={t("settings-ui-layout.nav_move_group_aria")}
                value={navPageGroupOf(floatNavKey)}
                onChange={(e) => handleMoveNavPageToGroup(floatNavKey, e.target.value)}
              >
                {navGroupOptions.map((opt) => (
                  <option key={opt.id || "__top__"} value={opt.id}>
                    {opt.label}
                  </option>
                ))}
              </select>
            ) : floatResolvedItem?.source === "protected" ? (
              <span
                className="uil-float-protected"
                title={t(floatResolvedItem.item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
              >
                <Icon name="lock" size={12} />
                <span>{t("settings-ui-layout.protected_float_hint")}</span>
              </span>
            ) : floatResolvedItem?.item.visibilityLocked && floatResolvedRegion ? (
              (() => {
                const { order } = reorderableOrderOf(floatResolvedRegion);
                const idx = order.indexOf(uIPlacementID(floatResolvedItem.item.id));
                const canStep = canWritePlacements && order.length > 1 && idx >= 0;
                return (
                  <div className="uil-float-protected-reorder">
                    <span
                      className="uil-float-protected"
                      title={t(floatResolvedItem.item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
                    >
                      <Icon name="lock" size={12} />
                      <span>{t("settings-ui-layout.protected_reorder_only_hint")}</span>
                    </span>
                    <div className="uil-rpop-move-group">
                      <button
                        type="button"
                        className="uil-rpop-move-btn"
                        data-popover-move="up"
                        aria-label={t("settings-ui-layout.move_up")}
                        disabled={!canStep || idx <= 0}
                        onClick={() => handleReorder(floatResolvedRegion, floatResolvedItem.item.id, -1)}
                      >
                        <Icon name="arrowUp" size={11} stroke={2.1} />
                      </button>
                      <button
                        type="button"
                        className="uil-rpop-move-btn"
                        data-popover-move="down"
                        aria-label={t("settings-ui-layout.move_down")}
                        disabled={!canStep || idx >= order.length - 1}
                        onClick={() => handleReorder(floatResolvedRegion, floatResolvedItem.item.id, 1)}
                      >
                        <Icon name="arrowDown" size={11} stroke={2.1} />
                      </button>
                    </div>
                  </div>
                );
              })()
            ) : floatResolvedItem && floatResolvedRegion ? (
              <div
                className="uil-float-seg"
                role="group"
                aria-label={t("settings-ui-layout.inspector_placement")}
              >
                {visibilityModesFor(floatResolvedRegion.region).map((mode) => {
                  const isOverviewFloat = floatResolvedRegion.region.id === "core/overview.cards-and-sections";
                  const enabled = isOverviewFloat
                    ? true
                    : canWritePlacements &&
                      (floatResolvedItem.source === "live" || floatResolvedItem.source === "adoptable");
                  return (
                    <button
                      key={mode}
                      type="button"
                      className="uil-float-seg-btn"
                      disabled={!enabled}
                      data-popover-vis={mode}
                      aria-pressed={floatResolvedItem.visibility === mode}
                      onClick={() =>
                        isOverviewFloat
                          ? handleOverviewVisibilityChange(floatResolvedItem.item.id, mode)
                          : handleVisibilityChange(floatResolvedRegion.region, floatResolvedItem, mode)
                      }
                    >
                      {visibilityLabelFor(floatResolvedRegion.region, mode)}
                    </button>
                  );
                })}
              </div>
            ) : null}

            {floatManagement && (
              <>
                <span className="uil-float-div" aria-hidden="true" />
                <button
                  type="button"
                  className="uil-float-jump"
                  data-testid="uil-popover-jump"
                  title={formatLinkTitle(floatManagement)}
                  onClick={() => jumpToManagement(floatManagement, floatLabel)}
                >
                  <span>{formatLinkText(floatManagement, false)}</span>
                  <Icon name="arrowUpRight" size={11} stroke={2} />
                </button>
              </>
            )}

            <span className="uil-float-div" aria-hidden="true" />
            <button
              type="button"
              className="uil-float-close"
              aria-label={t("settings-ui-layout.popover_close")}
              onClick={() => setFloatBar(null)}
            >
              <Icon name="x" size={12} stroke={2.1} />
            </button>
          </div>,
          document.body,
        )
      : null;

  // ── Inline Region Quick-Edit Popover (anchored next to clicked PreviewZone) ──
  const popoverIsPrivate = regionPopover?.regionId === COMPOSER_SAVED_PROMPTS_REGION;
  const popoverResolved = !popoverIsPrivate && regionPopover ? regionsById.get(regionPopover.regionId) : undefined;
  const popoverCanRender = Boolean(regionPopover && (popoverIsPrivate || popoverResolved) && typeof document !== "undefined");

  const regionPopoverPortal = (() => {
    if (!popoverCanRender || !regionPopover) return null;

    const title = popoverIsPrivate
      ? t("settings-ui-layout.slot_composer_saved_prompts")
      : t(popoverResolved!.region.titleKey);
    const iconName = popoverIsPrivate ? "spark" : popoverResolved!.region.icon;
    const isModified = popoverIsPrivate ? privateResolved.modified : popoverResolved!.modified;
    const canResetPopover = popoverIsPrivate
      ? canWritePrivate && privateResolved.modified
      : popoverResolved!.region.id === "core/navigation.sidebar-pages"
        ? sidebarNavModified
        : popoverResolved!.region.id === "core/overview.cards-and-sections"
          ? overviewModified
          : canWritePlacements && popoverResolved!.modified;

    const limitRegion = !popoverIsPrivate ? popoverResolved!.region : undefined;
    const limitVal = !popoverIsPrivate ? popoverResolved!.limit : undefined;
    const limitOptions = limitRegion?.limitConfig?.options ?? [];
    const limitIdx = limitVal !== undefined ? limitOptions.indexOf(limitVal) : -1;
    const limitEditable = Boolean(
      limitRegion?.limitConfig && !popoverIsPrivate && canWritePlacements && popoverResolved!.hubBacked,
    );

    const offeredVariants = !popoverIsPrivate ? popoverResolved!.offeredVariants : [];
    const showVariantsControl = Boolean(
      !popoverIsPrivate && popoverResolved!.region.variants.length > 1 && offeredVariants.length > 0,
    );

    const navOrderedPages = [
      ...navArrangement.top,
      ...navArrangement.groups.flatMap((g) => g.pages),
      ...navArrangement.more,
    ];

    return createPortal(
      <div
        ref={regionPopoverRef}
        className="uil-region-popover"
        data-testid="uil-region-popover"
        data-popover-region={regionPopover.regionId}
        role="dialog"
        aria-label={title}
        style={
          regionPopoverCoords
            ? { left: regionPopoverCoords.left, top: regionPopoverCoords.top }
            : { left: 12, top: 12, visibility: "hidden" }
        }
      >
        <div className="uil-rpop-head">
          <div className="uil-rpop-title-wrap">
            <Icon name={iconName} size={14} stroke={1.9} className="shrink-0 text-ink-2" />
            <h3 className="uil-rpop-title" title={title}>{title}</h3>
            {popoverIsPrivate && (
              <span className="uil-private-badge uil-rpop-private-badge">
                {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
              </span>
            )}
            {isModified && (
              <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
            )}
          </div>
          <div className="uil-rpop-actions">
            {!fullscreen ? (
              <button
                type="button"
                className="uil-rpop-full-btn"
                data-testid="uil-region-popover-full"
                onClick={() => focusRegion(regionPopover.regionId, { scrollFeed: true })}
              >
                <span>{t("settings-ui-layout.popover_full_settings")}</span>
                <Icon name="cornerDownRight" size={11} stroke={2} />
              </button>
            ) : (
              <button
                type="button"
                className="uil-rpop-full-btn"
                data-testid="uil-region-popover-full"
                onClick={() => {
                  setRegionPopover(null);
                  setInspectorOpen(true);
                }}
              >
                <span>{t("settings-ui-layout.popover_open_inspector")}</span>
                <Icon name="sidebar" size={11} stroke={1.9} />
              </button>
            )}
            <button
              type="button"
              className="uil-rpop-reset-btn"
              data-testid="uil-region-popover-reset"
              disabled={!canResetPopover}
              onClick={() => {
                if (popoverIsPrivate) handleResetPrivateSavedPrompts();
                else if (popoverResolved) handleResetRegion(popoverResolved);
              }}
            >
              {t("settings-ui-layout.reset_slot")}
            </button>
            <button
              type="button"
              className="uil-float-close"
              data-testid="uil-region-popover-close"
              aria-label={t("settings-ui-layout.popover_close")}
              onClick={() => setRegionPopover(null)}
            >
              <Icon name="x" size={12} stroke={2.1} />
            </button>
          </div>
        </div>

        {/* High-frequency region-level controls (display limit / server-offered style variants) */}
        {!popoverIsPrivate && popoverResolved && (limitRegion?.limitConfig || showVariantsControl) && (
          <div className="uil-rpop-controls">
            {limitRegion?.limitConfig && limitVal !== undefined && (
              <div className="uil-rpop-control-row" data-testid="uil-rpop-limit">
                <span className="uil-rpop-control-label">{t(limitRegion.limitConfig.labelKey)}</span>
                <div className="uil-stepper" role="group" aria-label={t(limitRegion.limitConfig.labelKey)}>
                  <button
                    type="button"
                    className="uil-step-btn"
                    data-rpop-limit-step="dec"
                    aria-label={t("settings-ui-layout.limit_dec")}
                    disabled={!limitEditable || limitIdx <= 0}
                    onClick={() => {
                      if (!limitEditable || limitIdx <= 0) return;
                      handleLimitChange(limitRegion, limitOptions[limitIdx - 1]!);
                    }}
                  >
                    <Icon name="minus" size={11} stroke={2.2} />
                  </button>
                  <span className="uil-step-val" data-rpop-limit-value={String(limitVal)}>
                    {formatLimitTextFor(limitRegion, limitVal)}
                  </span>
                  <button
                    type="button"
                    className="uil-step-btn"
                    data-rpop-limit-step="inc"
                    aria-label={t("settings-ui-layout.limit_inc")}
                    disabled={!limitEditable || limitIdx < 0 || limitIdx >= limitOptions.length - 1}
                    onClick={() => {
                      if (!limitEditable || limitIdx < 0 || limitIdx >= limitOptions.length - 1) return;
                      handleLimitChange(limitRegion, limitOptions[limitIdx + 1]!);
                    }}
                  >
                    <Icon name="plus" size={11} stroke={2.2} />
                  </button>
                </div>
              </div>
            )}

            {showVariantsControl && (
              <div className="uil-rpop-control-row" data-testid="uil-rpop-variants">
                <span className="uil-rpop-control-label">{t("settings-ui-layout.style_section")}</span>
                <div
                  className="uil-seg uil-seg-compact"
                  role="group"
                  aria-label={t("settings-ui-layout.style_section")}
                >
                  {popoverResolved.region.variants.map((v) => {
                    const selected = popoverResolved.variant === v.id;
                    const selectable =
                      canWritePlacements &&
                      (v.id === "default" ? offeredVariants.length > 0 : offeredVariants.includes(v.id));
                    return (
                      <button
                        key={v.id}
                        type="button"
                        className="uil-seg-btn"
                        data-rpop-variant={v.id}
                        disabled={!selectable && !selected}
                        aria-pressed={selected}
                        title={t(v.descKey)}
                        onClick={() => {
                          if (!selectable) return;
                          handleVariantChange(popoverResolved.region, v.id);
                        }}
                      >
                        {t(v.titleKey)}
                      </button>
                    );
                  })}
                </div>
              </div>
            )}
          </div>
        )}

        {/* Scrollable compact entry list */}
        <div className="uil-rpop-body" data-testid="uil-rpop-list">
          {popoverIsPrivate ? (
            privateResolved.items.length === 0 ? (
              <p className="uil-rpop-empty">
                {t("settings-ui-layout.private_empty", { assistant: assistantName })}
              </p>
            ) : (
              <div className="uil-rpop-rows" role="list">
                {privateResolved.items.map((entry) => {
                  const displayLabel = entry.name ? `/${entry.name}` : t("settings-ui-layout.private_loading_prompt");
                  const modes: readonly UIPlacementVisibility[] = ["pinned", "more", "hidden"];
                  return (
                    <div
                      key={entry.id}
                      role="listitem"
                      className="uil-rpop-row"
                      data-rpop-row={entry.id}
                      data-entry-source={entry.source}
                    >
                      <div className="uil-rpop-row-main" title={entry.text || displayLabel}>
                        <Icon name="spark" size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                        <span className="uil-rpop-row-name">{displayLabel}</span>
                      </div>
                      <div
                        className="uil-seg uil-seg-compact"
                        data-disabled={!canWritePrivate ? "true" : undefined}
                        role="group"
                        aria-label={displayLabel}
                      >
                        {modes.map((mode) => (
                          <button
                            key={mode}
                            type="button"
                            className="uil-seg-btn"
                            disabled={!canWritePrivate}
                            data-rpop-vis={`${entry.id}:${mode}`}
                            aria-pressed={entry.visibility === mode}
                            onClick={() => handlePrivateVisibilityChange(entry, mode)}
                          >
                            {t(`settings-ui-layout.vis_${mode}`)}
                          </button>
                        ))}
                      </div>
                    </div>
                  );
                })}
              </div>
            )
          ) : popoverResolved!.region.containerKind === "grouped_nav" ? (
            <div className="uil-rpop-rows" role="list">
              {navOrderedPages.map((page) => (
                <div
                  key={page.k}
                  role="listitem"
                  className="uil-rpop-row"
                  data-rpop-nav-row={page.k}
                >
                  <div className="uil-rpop-row-main" title={page.label}>
                    <Icon name={page.icon} size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                    <span className="uil-rpop-row-name">{page.label}</span>
                  </div>
                  <select
                    className="uil-group-select"
                    data-rpop-group-select={page.k}
                    aria-label={`${page.label} · ${t("settings-ui-layout.nav_move_group_aria")}`}
                    value={navPageGroupOf(page.k)}
                    onChange={(e) => handleMoveNavPageToGroup(page.k, e.target.value)}
                  >
                    {navGroupOptions.map((opt) => (
                      <option key={opt.id || "__top__"} value={opt.id}>
                        {opt.label}
                      </option>
                    ))}
                  </select>
                </div>
              ))}
            </div>
          ) : popoverResolved!.items.length === 0 ? (
            <p className="uil-rpop-empty">{t(popoverResolved!.region.descKey)}</p>
          ) : (
            <div className="uil-rpop-rows" role="list">
              {(() => {
                const isOverviewCards = popoverResolved!.region.containerKind === "overview_cards";
                const popoverOrder: readonly string[] = isOverviewCards
                  ? popoverResolved!.items.map((e) => e.item.id)
                  : reorderableOrderOf(popoverResolved!).order;
                const showReorderInPopover =
                  popoverResolved!.region.id === "core/message.process-blocks" ||
                  popoverResolved!.region.id === "core/conversation.task-tray" ||
                  popoverResolved!.region.id === "core/composer.status-bar";
                return popoverResolved!.items.map((entry) => {
                  const { item, visibility, source } = entry;
                  const canEditRow = isOverviewCards
                    ? true
                    : canWritePlacements && (source === "live" || source === "adoptable");
                  const modes = visibilityModesFor(popoverResolved!.region);
                  const orderIdx = popoverOrder.indexOf(item.id);
                  const canReorderRow =
                    showReorderInPopover &&
                    !item.hostProtected &&
                    (isOverviewCards || (canWritePlacements && (source === "live" || source === "adoptable"))) &&
                    popoverOrder.length > 1 &&
                    orderIdx >= 0;
                  const isDraggingRow = dragId === item.id;
                  const dropPosRow = dropTarget?.id === item.id ? dropTarget.pos : undefined;
                  return (
                    <div
                      key={item.id}
                      role="listitem"
                      draggable={canReorderRow}
                      className="uil-rpop-row"
                      data-rpop-row={item.id}
                      data-entry-source={source}
                      data-dragging={isDraggingRow ? "true" : undefined}
                      data-drop-pos={dropPosRow}
                      onDragStart={(e) => {
                        if (!canReorderRow) return;
                        setDragId(item.id);
                        e.dataTransfer.effectAllowed = "move";
                        e.dataTransfer.setData("text/plain", item.id);
                      }}
                      onDragOver={(e) => {
                        if (!canReorderRow || !dragId || dragId === item.id) return;
                        e.preventDefault();
                        e.dataTransfer.dropEffect = "move";
                        const rect = e.currentTarget.getBoundingClientRect();
                        const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                        setDropTarget((prev) => (prev && prev.id === item.id && prev.pos === pos ? prev : { id: item.id, pos }));
                      }}
                      onDrop={(e) => {
                        if (!canReorderRow) return;
                        e.preventDefault();
                        const sourceId = dragId || e.dataTransfer.getData("text/plain");
                        if (sourceId && sourceId !== item.id) {
                          if (isOverviewCards) handleOverviewMoveItem(sourceId, item.id, dropPosRow ?? "before");
                          else handleMoveItem(popoverResolved!, sourceId, item.id, dropPosRow ?? "before");
                        }
                        setDragId(null);
                        setDropTarget(null);
                      }}
                      onDragEnd={() => {
                        setDragId(null);
                        setDropTarget(null);
                      }}
                    >
                      <div className="uil-rpop-row-main" title={t(item.descKey)}>
                        {showReorderInPopover && (
                          <span className="uil-rpop-grip" aria-hidden="true">
                            <Icon name="grip" size={11} />
                          </span>
                        )}
                        <Icon name={item.icon} size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                        <span className="uil-rpop-row-name">{t(item.titleKey)}</span>
                        {source === "adoptable" && visibility === "hidden" && (
                          <span
                            className="uil-new-dot"
                            title={t("settings-ui-layout.default_hidden_hint")}
                          >
                            {t("settings-ui-layout.new_badge")}
                          </span>
                        )}
                      </div>
                      <div className="uil-rpop-row-controls">
                        {showReorderInPopover && (
                          <div className="uil-rpop-move-group">
                            <button
                              type="button"
                              className="uil-rpop-move-btn"
                              data-rpop-move={`${item.id}:up`}
                              aria-label={t("settings-ui-layout.move_up")}
                              disabled={!canReorderRow || orderIdx <= 0}
                              onClick={() =>
                                isOverviewCards
                                  ? handleOverviewReorder(item.id, -1)
                                  : handleReorder(popoverResolved!, item.id, -1)
                              }
                            >
                              <Icon name="arrowUp" size={11} stroke={2.1} />
                            </button>
                            <button
                              type="button"
                              className="uil-rpop-move-btn"
                              data-rpop-move={`${item.id}:down`}
                              aria-label={t("settings-ui-layout.move_down")}
                              disabled={!canReorderRow || orderIdx >= popoverOrder.length - 1}
                              onClick={() =>
                                isOverviewCards
                                  ? handleOverviewReorder(item.id, 1)
                                  : handleReorder(popoverResolved!, item.id, 1)
                              }
                            >
                              <Icon name="arrowDown" size={11} stroke={2.1} />
                            </button>
                          </div>
                        )}
                        {source === "protected" || item.visibilityLocked ? (
                          <span
                            className="uil-lock-pill"
                            data-visibility-locked={item.visibilityLocked ? "true" : undefined}
                            title={t(item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
                          >
                            <Icon name="lock" size={11} />
                            <span>{t("settings-ui-layout.protected_short")}</span>
                          </span>
                        ) : (
                          <div
                            className="uil-seg uil-seg-compact"
                            data-disabled={!canEditRow ? "true" : undefined}
                            role="group"
                            aria-label={t(item.titleKey)}
                          >
                            {modes.map((mode) => (
                              <button
                                key={mode}
                                type="button"
                                className="uil-seg-btn"
                                disabled={!canEditRow}
                                data-rpop-vis={`${item.id}:${mode}`}
                                aria-pressed={visibility === mode}
                                onClick={() => {
                                  if (isOverviewCards) handleOverviewVisibilityChange(item.id, mode);
                                  else handleVisibilityChange(popoverResolved!.region, entry, mode);
                                }}
                              >
                                {visibilityLabelFor(popoverResolved!.region, mode)}
                              </button>
                            ))}
                          </div>
                        )}
                      </div>
                    </div>
                  );
                });
              })()}
            </div>
          )}
        </div>
      </div>,
      document.body,
    );
  })();

  if (fullscreen && typeof document !== "undefined") {
    return (
      <>
        {createPortal(workbenchContent, document.body)}
        {floatBarPortal}
        {regionPopoverPortal}
      </>
    );
  }
  return (
    <>
      {workbenchContent}
      {floatBarPortal}
      {regionPopoverPortal}
    </>
  );
}
