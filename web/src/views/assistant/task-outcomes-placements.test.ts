// Real-layout semantics for core/usage.task-outcomes (#33506).
//
// The Go catalog ships every new entry hidden (governance default-exposure rule).
// The product switch assistant.usage_task_outcomes is the explicit feature enablement;
// placement overrides are the owner's fine-grained choice. These tests pin the layer
// semantics so a factory hidden baseline can neither dead-lock a switched-on feature
// nor make controls disappear after the snapshot loads.
import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import {
  projectTaskOutcomes,
  TASK_OUTCOMES_FILTER_ALL,
  TASK_OUTCOMES_FILTER_OPEN,
  TASK_OUTCOMES_NATURE,
  TASK_OUTCOMES_OPEN_DETAIL,
  TASK_OUTCOMES_TYPE_FILTER,
} from "./task-outcomes-placements";

const REGION = "core/usage.task-outcomes";
const ALL_IDS = [
  TASK_OUTCOMES_FILTER_ALL,
  "core/usage.task-outcomes.filter-upgraded",
  "core/usage.task-outcomes.filter-unknown",
  TASK_OUTCOMES_FILTER_OPEN,
  TASK_OUTCOMES_NATURE,
  TASK_OUTCOMES_TYPE_FILTER,
  TASK_OUTCOMES_OPEN_DETAIL,
];

function bucket(scope: string, visibility: UIPlacementVisibility, ids: string[] = ALL_IDS) {
  return {
    scope,
    region_id: REGION,
    entries: ids.map((id) => ({ id, visibility, binding: { hosts: ["web"] } })),
  };
}

// Mirrors uiplacementsadapt.Initialize: a brand-new owner row seeds layout.baseline
// from the Go recommendation (all hidden) and an empty overrides layer.
function initializedHiddenSnapshot(): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub-public", hub_scope: "example-hub", manager_id: "carrier" },
      revision: "rev-1",
      baseline: [bucket("global", "hidden")],
      overrides: [],
    },
    recommendation: { digest: "digest-1", baseline: [bucket("global", "hidden")] },
  };
}

function withOverrides(overrides: PublicPlacements["layout"]["overrides"]): PublicPlacements {
  const base = initializedHiddenSnapshot();
  return { ...base, layout: { ...base.layout, overrides } };
}

describe("projectTaskOutcomes layout semantics", () => {
  it("before the placement snapshot loads (undefined): controls stay reachable", () => {
    const p = projectTaskOutcomes(undefined, "regular");
    expect(p).toMatchObject({
      filterAllVisible: true,
      natureVisible: true,
      typeFilterVisible: true,
      openDetailVisible: true,
    });
  });

  it("a real initialized snapshot with all factory-hidden baselines does not hide controls", () => {
    // The owner explicitly switched the feature on; the catalog's hidden factory
    // default is not an owner layout choice and must not dead-lock the region.
    const p = projectTaskOutcomes(initializedHiddenSnapshot(), "regular");
    expect(p.filterAllVisible).toBe(true);
    expect(p.filterOpenVisible).toBe(true);
    expect(p.natureVisible).toBe(true);
    expect(p.typeFilterVisible).toBe(true);
    expect(p.openDetailVisible).toBe(true);
  });

  it("an old-hub layout missing the region entirely keeps controls reachable", () => {
    const old: PublicPlacements = {
      layout: {
        owner: { kind: "hub-public" },
        revision: "rev-old",
        baseline: [{ scope: "global", region_id: "core/usage.popover", entries: [] }],
        overrides: [],
      },
      recommendation: { digest: "d", baseline: [] },
    };
    expect(projectTaskOutcomes(old, "regular").openDetailVisible).toBe(true);
  });

  it("a partial layout missing some entries shows the entries it does not override", () => {
    const snap = withOverrides([
      { scope: "global", region_id: REGION, entries: [
        { id: TASK_OUTCOMES_OPEN_DETAIL, visibility: "hidden" },
      ] },
    ]);
    const p = projectTaskOutcomes(snap, "regular");
    expect(p.openDetailVisible).toBe(false);
    expect(p.filterAllVisible).toBe(true);
    expect(p.natureVisible).toBe(true);
  });

  it("an explicit owner hidden override hides only that control", () => {
    const snap = withOverrides([
      { scope: "regular", region_id: REGION, entries: [
        { id: TASK_OUTCOMES_FILTER_ALL, visibility: "hidden" },
        { id: TASK_OUTCOMES_NATURE, visibility: "hidden" },
      ] },
    ]);
    const p = projectTaskOutcomes(snap, "regular");
    expect(p.filterAllVisible).toBe(false);
    expect(p.natureVisible).toBe(false);
    expect(p.filterOpenVisible).toBe(true);
    expect(p.typeFilterVisible).toBe(true);
    expect(p.openDetailVisible).toBe(true);
  });

  it("an explicit pinned/more override keeps the control visible", () => {
    const snap = withOverrides([
      { scope: "global", region_id: REGION, entries: [
        { id: TASK_OUTCOMES_TYPE_FILTER, visibility: "pinned" },
        { id: TASK_OUTCOMES_FILTER_OPEN, visibility: "more" },
      ] },
    ]);
    const p = projectTaskOutcomes(snap, "regular");
    expect(p.typeFilterVisible).toBe(true);
    expect(p.filterOpenVisible).toBe(true);
  });

  it("a narrow scope override wins over a broad global override", () => {
    const snap = withOverrides([
      { scope: "global", region_id: REGION, entries: [{ id: TASK_OUTCOMES_OPEN_DETAIL, visibility: "pinned" }] },
      { scope: "compact", region_id: REGION, entries: [{ id: TASK_OUTCOMES_OPEN_DETAIL, visibility: "hidden" }] },
    ]);
    expect(projectTaskOutcomes(snap, "compact").openDetailVisible).toBe(false);
    expect(projectTaskOutcomes(snap, "regular").openDetailVisible).toBe(true);
  });
});
