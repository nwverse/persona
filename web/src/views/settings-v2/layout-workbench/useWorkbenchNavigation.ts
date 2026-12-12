import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import type { SettingsV2Route } from "../../../lib/settings/compat-routes";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import type { UIPlacementScope } from "../../../lib/ui-placements-wire";
import { scrollBehavior } from "../../../ui/stream/motion";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import {
  getWorkbenchRegion,
  type WorkbenchManagementLink,
  type WorkbenchScene,
} from "../interface-layout-catalog";
import { resolveEffectiveScope, type TargetScopeMode } from "../interface-layout-model";
import type { FeedFilter } from "./projection";

export interface InterfaceLayoutPageProps {
  onNavigate?: (
    route: SettingsV2Route,
    opts?: { returnToLayout?: { sourceLabel: string } },
  ) => void;
}

export interface FloatBarState {
  regionId: string;
  itemId: string;
  anchor: HTMLElement;
}

export interface RegionPopoverState {
  regionId: string;
  anchor: HTMLElement;
}

type ToolbarMenu = "locate" | "scope" | "copy" | "history" | "restore";

export function scopeLabelFor(scope: UIPlacementScope): string {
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

export function useWorkbenchNavigation({ onNavigate }: InterfaceLayoutPageProps) {
  const [menu, setMenu] = useState<ToolbarMenu | null>(null);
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
  const [historyAlignRight, setHistoryAlignRight] = useState(false);
  const [confirmClearHistory, setConfirmClearHistory] = useState(false);
  const [restoreAlignRight, setRestoreAlignRight] = useState(false);
  const [, setHistoryClockTick] = useState(0);
  const [openInfoRegionId, setOpenInfoRegionId] = useState<string | null>(null);
  const [activeRegionId, setActiveRegionId] = useState<string>("core/conversation.header");
  const [focusedItemId, setFocusedItemId] = useState<string | null>(null);
  const [floatBar, setFloatBar] = useState<FloatBarState | null>(null);
  const [regionPopover, setRegionPopover] = useState<RegionPopoverState | null>(null);

  const workbenchRef = useRef<HTMLDivElement>(null);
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

  const closeMenu = useCallback((name: ToolbarMenu) => {
    setMenu((current) => current === name ? null : current);
    if (name === "history") setConfirmClearHistory(false);
  }, []);

  const toggleMenu = useCallback((name: ToolbarMenu) => {
    setConfirmClearHistory(false);
    if (name === "history" || name === "restore") {
      setFloatBar(null);
      setRegionPopover(null);
      const viewportWidth = typeof window !== "undefined" ? window.innerWidth : 1280;
      if (name === "history") {
        const rect = historyRef.current?.getBoundingClientRect();
        setHistoryAlignRight(Boolean(rect && rect.left + 372 > viewportWidth - 12));
      } else {
        const rect = restoreRef.current?.getBoundingClientRect();
        setRestoreAlignRight(Boolean(rect && rect.left + 360 > viewportWidth - 12));
      }
    }
    setMenu((current) => current === name ? null : name);
  }, []);

  const selectScope = (mode: TargetScopeMode) => {
    setScopeMode(mode);
    closeMenu("scope");
  };

  useEffect(() => {
    closeMenu("restore");
    setConfirmClearHistory(false);
  }, [closeMenu, effectiveScope]);

  const historyOpen = menu === "history";
  useEffect(() => {
    if (!historyOpen) return;
    const timer = window.setInterval(() => setHistoryClockTick((v) => v + 1), 60_000);
    return () => window.clearInterval(timer);
  }, [historyOpen]);

  useEffect(() => {
    if (fullscreen && inspectorOpen) {
      setRegionPopover(null);
    }
  }, [fullscreen, inspectorOpen]);

  useEffect(() => {
    setRegionPopover(null);
  }, [scene, formFactor]);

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
      if (menu) {
        e.preventDefault();
        closeMenu(menu);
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
      const menuRefs = { locate: locateRef, scope: scopeRef, copy: copyRef, history: historyRef, restore: restoreRef };
      const menuRef = menu && menuRefs[menu];
      if (menu && menuRef?.current && target && !menuRef.current.contains(target)) closeMenu(menu);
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
  }, [closeMenu, floatBar, fullscreen, menu, openInfoRegionId, regionPopover]);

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
      closeMenu("locate");
      setOpenInfoRegionId(null);
      setScene("chat");
      return;
    }
    const region = getWorkbenchRegion(regionId);
    if (!region) return;
    setActiveRegionId(region.id);
    setDeckTab("current");
    closeMenu("locate");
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
  }, [closeMenu]);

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

  return {
    formFactor, setFormFactor, scopeMode, selectScope, effectiveScope, scene, setScene,
    fullscreen, setFullscreen, inspectorOpen, setInspectorOpen, deckTab, setDeckTab, deckFilter, setDeckFilter,
    feedFilter, setFeedFilter, showHidden, setShowHidden, openInfoRegionId, setOpenInfoRegionId,
    activeRegionId, focusedItemId, floatBar, setFloatBar, regionPopover, setRegionPopover,
    workbenchRef, feedCardRefs, floatBarRef, regionPopoverRef,
    syncCanvasToRegion, focusRegion, handleSelectZone, handleSelectItem, jumpToManagement,
    toolbar: {
      toggleMenu, closeMenu, locateRef, scopeRef, copyRef, historyRef, restoreRef,
      locateOpen: menu === "locate", scopeMenuOpen: menu === "scope", copyMenuOpen: menu === "copy",
      historyOpen, historyAlignRight, confirmClearHistory, setConfirmClearHistory,
      restoreOpen: menu === "restore", restoreAlignRight,
    },
  };
}

export type WorkbenchNavigation = ReturnType<typeof useWorkbenchNavigation>;
