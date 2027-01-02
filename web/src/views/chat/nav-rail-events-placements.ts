// Pure runtime projection for `core/conversation.nav-rail-events` (#53579): source filtering and the activity-events
// toggle inside the chat navigation rail and Important turns drawer (Settings › Labs › Timeline highlights). All three
// entries default to pinned under the default-off `timeline_highlights` parent gate.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const NAV_RAIL_EVENTS_REGION = "core/conversation.nav-rail-events" satisfies WebUIPlacementRegionID;
export const NAV_RAIL_SOURCE_FILTER = "core/conversation.nav-rail-source-filter" satisfies WebUIPlacementEntryID;
export const NAV_RAIL_EVENTS_TOGGLE = "core/conversation.nav-rail-events-toggle" satisfies WebUIPlacementEntryID;
export const TIMELINE_DRAWER_SOURCE_FILTER = "core/conversation.timeline-drawer-source-filter" satisfies WebUIPlacementEntryID;

export const navRailEventsPlacementBinding = {
  region: NAV_RAIL_EVENTS_REGION,
  entries: {
    [NAV_RAIL_SOURCE_FILTER]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_RAIL_EVENTS_TOGGLE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [TIMELINE_DRAWER_SOURCE_FILTER]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedNavRailEvents {
  /** Source filter options in the NavRail filter popover. */
  sourceFilter: boolean;
  /** "Show activity events" switch in the NavRail filter popover. */
  eventsToggle: boolean;
  /** Source filter chips in TimelineHighlightsDrawer. */
  drawerSourceFilter: boolean;
}

export function projectNavRailEvents(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedNavRailEvents {
  const entries = navRailEventsPlacementBinding.entries;
  const vis = new Map<string, UIPlacementVisibility>([
    [NAV_RAIL_SOURCE_FILTER, entries[NAV_RAIL_SOURCE_FILTER].defaultVisibility],
    [NAV_RAIL_EVENTS_TOGGLE, entries[NAV_RAIL_EVENTS_TOGGLE].defaultVisibility],
    [TIMELINE_DRAWER_SOURCE_FILTER, entries[TIMELINE_DRAWER_SOURCE_FILTER].defaultVisibility],
  ]);
  const region = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === NAV_RAIL_EVENTS_REGION);
  for (const entry of region?.entries ?? []) {
    if (vis.has(entry.id) && entry.visibility && entry.binding?.hosts.includes("web")) {
      vis.set(entry.id, entry.visibility);
    }
  }
  return {
    sourceFilter: vis.get(NAV_RAIL_SOURCE_FILTER) !== "hidden",
    eventsToggle: vis.get(NAV_RAIL_EVENTS_TOGGLE) !== "hidden",
    drawerSourceFilter: vis.get(TIMELINE_DRAWER_SOURCE_FILTER) !== "hidden",
  };
}
