// Settings-only writes for sidebar-display.ts preferences. Kept off the first screen (FIRST_SCREEN_BUDGET);
// first-screen readers hear of changes through the storage event dispatched here.
import {
  DEFAULT_ROW_DISPLAY,
  getHiddenNavPages,
  getSidebarRowDisplay,
  HIDDEN_NAV_PAGES_KEY,
  PROTECTED_NAV_PAGES,
  ROW_DISPLAY_KEY,
  type SidebarRowDisplayKey,
  type SidebarRowDisplayPrefs,
} from "./sidebar-display";

const ROW_KEYS = Object.keys(DEFAULT_ROW_DISPLAY) as SidebarRowDisplayKey[];

export const isDefaultRowDisplay = (prefs: SidebarRowDisplayPrefs): boolean =>
  ROW_KEYS.every((key) => prefs[key] === DEFAULT_ROW_DISPLAY[key]);

export function serializeRowDisplay(p: SidebarRowDisplayPrefs): string | null {
  if (isDefaultRowDisplay(p)) return null;
  const out: Partial<SidebarRowDisplayPrefs> = {};
  for (const k of ROW_KEYS) {
    if (p[k] !== DEFAULT_ROW_DISPLAY[k]) out[k] = p[k];
  }
  return JSON.stringify(out);
}

export function serializeHiddenNavPages(set: ReadonlySet<string>): string | null {
  const cleaned = [...set].filter((k) => k.length > 0 && !PROTECTED_NAV_PAGES.has(k)).sort();
  return cleaned.length > 0 ? JSON.stringify(cleaned) : null;
}

function writeAndNotify(key: string, raw: string | null) {
  try {
    if (raw !== null) localStorage.setItem(key, raw);
    else localStorage.removeItem(key);
  } catch {
    // storage unavailable
  }
  if (typeof window !== "undefined") {
    try {
      window.dispatchEvent(new StorageEvent("storage", { key, newValue: raw }));
    } catch {
      window.dispatchEvent(new Event("storage"));
    }
  }
}

function saveRowDisplay(next: SidebarRowDisplayPrefs) {
  const normalized = isDefaultRowDisplay(next) ? DEFAULT_ROW_DISPLAY : { ...next };
  writeAndNotify(ROW_DISPLAY_KEY, serializeRowDisplay(normalized));
}

export function setSidebarRowDisplayOption(key: SidebarRowDisplayKey, visible: boolean) {
  const cur = getSidebarRowDisplay();
  if (cur[key] === visible) return;
  saveRowDisplay({ ...cur, [key]: visible });
}

export function toggleSidebarRowDisplayOption(key: SidebarRowDisplayKey) {
  const cur = getSidebarRowDisplay();
  saveRowDisplay({ ...cur, [key]: !cur[key] });
}

export function restoreSidebarRowDisplay(prefs: SidebarRowDisplayPrefs) {
  saveRowDisplay(prefs);
}

export function resetSidebarRowDisplay(): SidebarRowDisplayPrefs {
  const before = getSidebarRowDisplay();
  saveRowDisplay(DEFAULT_ROW_DISPLAY);
  return before;
}

function saveHiddenNavPages(keys: Iterable<string>) {
  const nextSet = new Set<string>();
  for (const k of keys) {
    if (k && !PROTECTED_NAV_PAGES.has(k)) nextSet.add(k);
  }
  writeAndNotify(HIDDEN_NAV_PAGES_KEY, serializeHiddenNavPages(nextSet));
}

export function setNavPageHidden(key: string, hidden: boolean) {
  if (!key || PROTECTED_NAV_PAGES.has(key)) return;
  const cur = getHiddenNavPages();
  if (cur.has(key) === hidden) return;
  const next = new Set(cur);
  if (hidden) next.add(key);
  else next.delete(key);
  saveHiddenNavPages(next);
}

export function toggleNavPageHidden(key: string) {
  if (!key || PROTECTED_NAV_PAGES.has(key)) return;
  setNavPageHidden(key, !getHiddenNavPages().has(key));
}

export function restoreHiddenNavPages(keys: readonly string[]) {
  saveHiddenNavPages(keys);
}

export function resetHiddenNavPages(): string[] {
  const before = [...getHiddenNavPages()];
  saveHiddenNavPages([]);
  return before;
}
