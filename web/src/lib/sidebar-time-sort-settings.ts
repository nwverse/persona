// Settings-only writes for sidebar-time-sort.ts preferences. Kept off the first screen (FIRST_SCREEN_BUDGET);
// first-screen readers hear of changes through the storage event dispatched here, just like cross-tab updates.
import {
  DIRECTIONS_ORDER_DEFAULT,
  DIRECTIONS_ORDER_KEY,
  getDirectionsOrder,
  getSidebarTimeSort,
  TIME_SORT_DEFAULT,
  TIME_SORT_KEY,
  type DirectionsOrder,
  type SidebarTimeSortMode,
} from "./sidebar-time-sort";

export const DIRECTIONS_ORDER_OPTIONS = ["manual", "recent"] as const;
export const TIME_SORT_MODES = ["off", "minute", "hour", "day"] as const;

function writeLocal(key: string, raw: string | null) {
  try {
    if (raw !== null) localStorage.setItem(key, raw);
    else localStorage.removeItem(key);
  } catch {
    // storage unavailable: leave the previous value
  }
  if (typeof window !== "undefined") {
    try {
      window.dispatchEvent(new StorageEvent("storage", { key, newValue: raw }));
    } catch {
      window.dispatchEvent(new Event("storage"));
    }
  }
}

export function setDirectionsOrder(order: DirectionsOrder): void {
  const normalized: DirectionsOrder = order === "recent" ? "recent" : DIRECTIONS_ORDER_DEFAULT;
  writeLocal(DIRECTIONS_ORDER_KEY, normalized === DIRECTIONS_ORDER_DEFAULT ? null : normalized);
}

export function resetDirectionsOrder(): DirectionsOrder {
  const before = getDirectionsOrder();
  setDirectionsOrder(DIRECTIONS_ORDER_DEFAULT);
  return before;
}

export function setSidebarTimeSort(mode: SidebarTimeSortMode): void {
  const raw = mode === "minute" || mode === "hour" || mode === "day" ? mode : null;
  writeLocal(TIME_SORT_KEY, raw);
}

export function resetSidebarTimeSort(): SidebarTimeSortMode {
  const before = getSidebarTimeSort();
  setSidebarTimeSort(TIME_SORT_DEFAULT);
  return before;
}
