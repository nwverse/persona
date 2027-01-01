import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import {
  FRONT_LANE_RECEIPT_LEAD,
  FRONT_LANE_RECEIPT_REGION,
  FRONT_LANE_RECEIPT_BACK,
  frontLaneReceiptPlacementBinding,
  projectFrontLaneReceipt,
} from "./front-lane-receipt-placements";

function sheet(entries: Array<{ id: string; visibility: "pinned" | "hidden" | "more"; hosts?: string[] }>, scope = "web:regular"): PublicPlacements {
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") }, revision: uIPlacementRevision("r1"), baseline: [], overrides: [] },
    recommendation: { digest: "d1", baseline: [] },
    effective: [{
      scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(FRONT_LANE_RECEIPT_REGION),
      entries: entries.map((e) => ({ id: uIPlacementID(e.id), visibility: e.visibility, binding: { hosts: (e.hosts ?? ["web"]) as ("web" | "ios")[] } })),
    }],
  };
}

describe("front-lane-receipt placements", () => {
  it("declares pinned defaults and respects hidden overrides per form factor", () => {
    expect(frontLaneReceiptPlacementBinding.entries).toEqual({
      [FRONT_LANE_RECEIPT_LEAD]: { defaultVisibility: "pinned" },
      [FRONT_LANE_RECEIPT_BACK]: { defaultVisibility: "pinned" },
    });
    expect(projectFrontLaneReceipt(undefined, "regular")).toEqual({ leadChat: true, takeBack: true });
    expect(projectFrontLaneReceipt(undefined, "compact")).toEqual({ leadChat: true, takeBack: true });
    expect(projectFrontLaneReceipt(sheet([]), "regular")).toEqual({ leadChat: true, takeBack: true });
    expect(projectFrontLaneReceipt(sheet([{ id: FRONT_LANE_RECEIPT_LEAD, visibility: "hidden" }]), "regular")).toEqual({ leadChat: false, takeBack: true });
    expect(projectFrontLaneReceipt(sheet([{ id: FRONT_LANE_RECEIPT_BACK, visibility: "hidden" }]), "regular")).toEqual({ leadChat: true, takeBack: false });
    expect(projectFrontLaneReceipt(sheet([{ id: FRONT_LANE_RECEIPT_LEAD, visibility: "hidden", hosts: ["ios"] }]), "regular").leadChat).toBe(true);
    expect(projectFrontLaneReceipt(sheet([{ id: FRONT_LANE_RECEIPT_LEAD, visibility: "hidden" }], "web:regular"), "compact").leadChat).toBe(true);
  });
});
