// Settings-only writes for sidebar-directions.ts preferences. Kept off the first screen (FIRST_SCREEN_BUDGET);
// first-screen readers hear of changes through the storage event dispatched here.
import {
  DIRECTIONS_MAX_VISIBLE_DEFAULT,
  DIRECTIONS_MAX_VISIBLE_KEY,
  getDirectionsMaxVisible,
} from "./sidebar-directions";

export const DIRECTIONS_MAX_VISIBLE_PRESETS = [0, 3, 5, 8, 10] as const;

export function setDirectionsMaxVisible(value: number): void {
  const normalized = Number.isSafeInteger(value) && value > 0 ? value : DIRECTIONS_MAX_VISIBLE_DEFAULT;
  const raw = normalized === DIRECTIONS_MAX_VISIBLE_DEFAULT ? null : String(normalized);
  try {
    if (raw !== null) localStorage.setItem(DIRECTIONS_MAX_VISIBLE_KEY, raw);
    else localStorage.removeItem(DIRECTIONS_MAX_VISIBLE_KEY);
  } catch {
    // storage unavailable: leave the previous value
  }
  if (typeof window !== "undefined") {
    try {
      window.dispatchEvent(new StorageEvent("storage", { key: DIRECTIONS_MAX_VISIBLE_KEY, newValue: raw }));
    } catch {
      window.dispatchEvent(new Event("storage"));
    }
  }
}

export function resetDirectionsMaxVisible(): number {
  const before = getDirectionsMaxVisible();
  setDirectionsMaxVisible(DIRECTIONS_MAX_VISIBLE_DEFAULT);
  return before;
}
