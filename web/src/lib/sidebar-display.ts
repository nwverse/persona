// Local display preferences for the Web sidebar (#27527). Read-only hooks & storage sync stay here for the first screen;
// Settings/menu writers live in sidebar-display-settings.ts to keep them off FIRST_SCREEN_BUDGET.
import { useSyncExternalStore } from "react";
import { useStore } from "./store";
import { usePublicUIPlacementsReadOnly } from "./ui-placements-client";

export const ROW_DISPLAY_KEY = "persona.sidebar-row-display";
export const HIDDEN_NAV_PAGES_KEY = "persona.sidebar-hidden-pages";

export type SidebarRowDisplayKey = keyof SidebarRowDisplayPrefs;

export type SidebarRowDisplayPrefs = {
  todoTag: boolean;
  /** Direction indicator icon (`data-direction-indicator`), hidden by default (#33332). */
  directionBadge: boolean;
  /** Execution-machine / host name capsule (`data-execution-machine`). */
  machineBadge: boolean;
  /** Fork / branch origin icon (`OriginMark`, including spawned fork icon and origin marks). */
  originMark: boolean;
  /** Trailing relative timestamp (`<When>`). */
  timestamp: boolean;
  /** Secondary resting status / count hints (`directionHint`, resting secondary badges). */
  secondaryHints: boolean;
};

export const DEFAULT_ROW_DISPLAY: SidebarRowDisplayPrefs = Object.freeze({
  todoTag: true,
  directionBadge: false,
  machineBadge: true,
  originMark: true,
  timestamp: true,
  secondaryHints: true,
});

const ROW_KEYS = Object.keys(DEFAULT_ROW_DISPLAY) as SidebarRowDisplayKey[];

/** Core navigation keys that cannot be hidden from the sidebar / More list so essential recovery paths stay reachable. */
export const PROTECTED_NAV_PAGES: ReadonlySet<string> = new Set(["settings"]);

export const isProtectedNavPage = (k: string): boolean => PROTECTED_NAV_PAGES.has(k);

export function parseRowDisplay(raw: string | null): SidebarRowDisplayPrefs {
  if (!raw) return DEFAULT_ROW_DISPLAY;
  try {
    const o = JSON.parse(raw) as Record<string, unknown> | null;
    if (!o || typeof o !== "object") return DEFAULT_ROW_DISPLAY;
    const next = { ...DEFAULT_ROW_DISPLAY };
    let changed = false;
    for (const key of ROW_KEYS) {
      if (typeof o[key] === "boolean") {
        next[key] = o[key];
        if (next[key] !== DEFAULT_ROW_DISPLAY[key]) changed = true;
      }
    }
    return changed ? next : DEFAULT_ROW_DISPLAY;
  } catch {
    return DEFAULT_ROW_DISPLAY;
  }
}

const EMPTY_HIDDEN: ReadonlySet<string> = new Set();

export function parseHiddenNavPages(raw: string | null): ReadonlySet<string> {
  if (!raw) return EMPTY_HIDDEN;
  try {
    const list = JSON.parse(raw) as unknown;
    if (!Array.isArray(list)) return EMPTY_HIDDEN;
    const cleaned = list.filter((x): x is string => typeof x === "string" && x.length > 0 && !PROTECTED_NAV_PAGES.has(x));
    return cleaned.length > 0 ? new Set(cleaned) : EMPTY_HIDDEN;
  } catch {
    return EMPTY_HIDDEN;
  }
}

// ── row display store ────────────────────────────────────

const rowListeners = new Set<() => void>();
let rowCached: { raw: string | null; prefs: SidebarRowDisplayPrefs } = { raw: null, prefs: DEFAULT_ROW_DISPLAY };

const notifyRow = () => rowListeners.forEach((l) => l());
const subscribeRow = (l: () => void) => {
  rowListeners.add(l);
  return () => void rowListeners.delete(l);
};

export function getSidebarRowDisplay(): SidebarRowDisplayPrefs {
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(ROW_DISPLAY_KEY);
  } catch {
    // storage blocked: defaults
  }
  if (raw !== rowCached.raw) rowCached = { raw, prefs: parseRowDisplay(raw) };
  return rowCached.prefs;
}

export function useSidebarRowDisplay(projected = DEFAULT_ROW_DISPLAY): SidebarRowDisplayPrefs {
  const local = useSyncExternalStore(subscribeRow, getSidebarRowDisplay, () => DEFAULT_ROW_DISPLAY);
  return usePublicUIPlacementsReadOnly() ? local : projected;
}

// ── hidden navigation pages store ────────────────────────

const navListeners = new Set<() => void>();
let navCached: { raw: string | null; hidden: ReadonlySet<string> } = { raw: null, hidden: EMPTY_HIDDEN };

const notifyNav = () => navListeners.forEach((l) => l());
const subscribeNav = (l: () => void) => {
  navListeners.add(l);
  return () => void navListeners.delete(l);
};

export function getHiddenNavPages(): ReadonlySet<string> {
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(HIDDEN_NAV_PAGES_KEY);
  } catch {
    // storage blocked: none hidden
  }
  if (raw !== navCached.raw) navCached = { raw, hidden: parseHiddenNavPages(raw) };
  return navCached.hidden;
}

export function isNavPageHidden(key: string): boolean {
  return !PROTECTED_NAV_PAGES.has(key) && getHiddenNavPages().has(key);
}

export const hasSidebarVisibility = (features: readonly string[]) => features.includes("navigation_sidebar_visibility_v1");
export const useSyncedSidebarVisibility = () => useStore((state) => state.conn === "online" && hasSidebarVisibility(state.features));

export function useHiddenNavPages(): ReadonlySet<string> {
  const local = useSyncExternalStore(subscribeNav, getHiddenNavPages, () => EMPTY_HIDDEN);
  return useSyncedSidebarVisibility() ? EMPTY_HIDDEN : local;
}

// Sync across browser tabs (including storage.clear(), where e.key === null).
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === ROW_DISPLAY_KEY) {
      rowCached = { raw: null, prefs: DEFAULT_ROW_DISPLAY };
      notifyRow();
    }
    if (e.key === null || e.key === HIDDEN_NAV_PAGES_KEY) {
      navCached = { raw: null, hidden: EMPTY_HIDDEN };
      notifyNav();
    }
  });
}
