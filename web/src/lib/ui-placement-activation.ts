import type { UIPlacementFormFactor } from "./ui-placements-projection";

type Surface = "direct" | "overflow";
type Count = (form: UIPlacementFormFactor, region: string, id: string, surface: Surface) => void;
let count: Count | undefined;

/** The collector is installed after first messages and a supported owner handshake. */
export function installPlacementCounter(next: Count | undefined) {
  count = next;
}

/** Called once at the host's accepted action, never while projecting or previewing a layout. */
export function recordPlacementUse(form: UIPlacementFormFactor, region: string, id: string, surface: Surface) {
  try {
    count?.(form, region, id, surface);
  } catch {
    // Collecting a count must never change the outcome of the user's action.
  }
}

export function placementAction<A extends unknown[], R>(
  form: UIPlacementFormFactor, region: string, id: string, surface: Surface, run: (...args: A) => R,
) {
  return (...args: A) => {
    recordPlacementUse(form, region, id, surface);
    return run(...args);
  };
}
