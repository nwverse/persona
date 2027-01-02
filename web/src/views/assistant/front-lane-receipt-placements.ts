// Pure runtime projection for `core/conversation.front-lane-receipt` (#52083): the line under a message that went to a
// direction's lead (views/assistant/FrontLaneLine.tsx, Settings › Labs › Answer while Persona is busy). Opening the lead's
// chat and sending the message to Persona instead are the two entries. Both show by default (the lane itself is off by
// default); before placements are read, and on an older hub that does not publish the region yet, that default holds.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const FRONT_LANE_RECEIPT_REGION = "core/conversation.front-lane-receipt" satisfies WebUIPlacementRegionID;
export const FRONT_LANE_RECEIPT_LEAD = "core/conversation.front-lane-lead-chat" satisfies WebUIPlacementEntryID;
export const FRONT_LANE_RECEIPT_BACK = "core/conversation.front-lane-take-back" satisfies WebUIPlacementEntryID;

export const frontLaneReceiptPlacementBinding = {
  region: FRONT_LANE_RECEIPT_REGION,
  entries: {
    [FRONT_LANE_RECEIPT_LEAD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [FRONT_LANE_RECEIPT_BACK]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedFrontLaneReceipt {
  /** The lead's name opens its chat. */
  leadChat: boolean;
  /** Send to Persona instead shows while the lead has not taken the message. */
  takeBack: boolean;
}

export function projectFrontLaneReceipt(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedFrontLaneReceipt {
  const entries = frontLaneReceiptPlacementBinding.entries;
  const vis = new Map<string, UIPlacementVisibility>([
    [FRONT_LANE_RECEIPT_LEAD, entries[FRONT_LANE_RECEIPT_LEAD].defaultVisibility],
    [FRONT_LANE_RECEIPT_BACK, entries[FRONT_LANE_RECEIPT_BACK].defaultVisibility],
  ]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === FRONT_LANE_RECEIPT_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (vis.has(entry.id) && entry.visibility && entry.binding?.hosts.includes("web")) {
      vis.set(entry.id, entry.visibility);
    }
  }
  return {
    leadChat: vis.get(FRONT_LANE_RECEIPT_LEAD) !== "hidden",
    takeBack: vis.get(FRONT_LANE_RECEIPT_BACK) !== "hidden",
  };
}
