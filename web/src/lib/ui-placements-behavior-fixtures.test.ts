import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { resolveComposerLayout, type ComposerEntry } from "../views/chat/composer-layout/resolve";
import { arrangeSections, readPrefs, readSidebarOmitted, type SidebarPrefs } from "./sidebar-pages";
import type { PublicPlacements } from "./ui-placements-client";
import { effectiveUIPlacements } from "./ui-placements-effective";
import { projectUIPlacements, type UIPlacementFormFactor } from "./ui-placements-projection";
import {
  uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket, type UIPlacementEntry, type UIPlacementEntryVariantID, type UIPlacementID,
  type UIPlacementScope, type UIPlacementSlotID, type UIPlacementVisibility,
} from "./ui-placements-wire";

const fixture: {
  web: {
    scopes: UIPlacementScope[];
    slots: UIPlacementSlotID[];
    choices: { id: UIPlacementID; variants: UIPlacementEntryVariantID[] }[];
    overflow: string[];
  };
  model: UIPlacementEntry;
  mobile: { scopes: UIPlacementScope[]; variants: UIPlacementEntryVariantID[] };
  unsupported: UIPlacementScope[];
  edit: UIPlacementEntry;
  cases: {
    name: string; baseline: UIPlacementBucket[]; before: UIPlacementID[]; after: UIPlacementID[];
    inComposer: string[]; bottomBar: string[];
  }[];
  mixed: { entry: UIPlacementEntry; after: UIPlacementID[]; steps: { visibility: UIPlacementVisibility; legacy: UIPlacementVisibility }[] };
  sidebar: { expected: { pages: SidebarPrefs; sidebar_omitted: string[] }; protected: string; shown: string[]; more: string[] };
} = JSON.parse(readFileSync(new URL("../../../spec/fixtures/ui-placements/behavior.json", import.meta.url), "utf8"));

const globalScope = uIPlacementScope("global");
const actions = uIPlacementRegionID("core/composer.actions");
const status = uIPlacementRegionID("core/composer.status-bar");
const webEntry = (id: UIPlacementID): UIPlacementEntry => ({ id, binding: { hosts: ["web"] }, visibility: "pinned" });
const webCatalog = fixture.web.choices.map(({ id }) => webEntry(id));
const ids = (entries: readonly ComposerEntry[]) => entries.map(({ id }) => id);

function snapshot(baseline: UIPlacementBucket[], overrides: UIPlacementBucket[] = []): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("carrier") },
      revision: uIPlacementRevision("first"), baseline, overrides,
    },
    recommendation: { digest: "catalog", baseline: [{ scope: globalScope, region_id: actions, entries: webCatalog }] },
  };
}

function negotiated(source: PublicPlacements, scope: UIPlacementScope, expected: UIPlacementEntry[]) {
  const effective = expected.length ? [{ scope, region_id: actions, entries: expected }] : [];
  expect(projectUIPlacements(source.layout, source.recommendation, scope)).toEqual(effective);
  const inherited = projectUIPlacements(source.layout, source.recommendation, globalScope);
  const saved = { ...source, effective: [...inherited, ...effective] };
  expect(effectiveUIPlacements(saved, scope)).toEqual(effective);
  return saved;
}

describe.each(fixture.web.scopes)("%s Composer behavior", (scope) => {
  const factor = scope.split(":")[1] as UIPlacementFormFactor;

  it.each(fixture.cases)("preserves $name history and only adopts the meter if missing", (sample) => {
    const legacy = snapshot(sample.baseline);
    legacy.recommendation.baseline = sample.baseline;
    expect(effectiveUIPlacements(legacy, scope).flatMap((bucket) => bucket.entries ?? [])).toEqual(sample.before.map(webEntry));
    const entries = sample.baseline.flatMap((bucket) => bucket.entries ?? []);
    const baseline = entries.length ? [{ scope: globalScope, region_id: actions, entries, order: sample.before }] : [];
    const before = negotiated(snapshot(baseline), scope, sample.before.map(webEntry));
    const accepted: UIPlacementBucket[] = [...baseline];
    if (!sample.before.includes(fixture.edit.id)) {
      accepted.push({ scope, region_id: actions, entries: [webEntry(fixture.edit.id)] });
    }
    const edited = snapshot(accepted, [{ scope, region_id: actions, entries: [fixture.edit] }]);
    const after = negotiated(edited, scope, sample.after.map((id) =>
      id === fixture.edit.id ? { ...webEntry(id), ...fixture.edit } : webEntry(id)));
    for (const scene of ["agent", "assistant"] as const) {
      const original = resolveComposerLayout(legacy, factor, scene);
      expect(resolveComposerLayout(before, factor, scene)).toEqual(original);
      const saved = resolveComposerLayout(after, factor, scene);
      expect(ids(saved.inComposer)).toEqual(sample.inComposer);
      expect(ids(saved.bottomBar)).toEqual(scene === "agent" ? sample.bottomBar : ["core/composer.status-source", fixture.edit.id]);
      expect(ids(saved.overflow)).toEqual(fixture.web.overflow);
      expect(saved.hidden).toEqual([]);
      expect(saved.variants).toEqual({ [fixture.edit.id]: fixture.edit.variant });
      expect(ids(saved.bottomBar)).toEqual(ids(original.bottomBar));
      expect(saved.inComposer).toEqual(original.inComposer);
    }
  });

  it.each(fixture.web.slots)("retains %s through overflow, hiding and restoration", (slot) => {
    const both = fixture.cases.find(({ name }) => name === "both")!;
    const baseline = [{ scope: globalScope, region_id: actions, entries: both.baseline.flatMap((bucket) => bucket.entries ?? []), order: both.before }];
    const statusOrder = fixture.mixed.after.filter((id) => id.startsWith("core/composer.status-"));
    for (const { visibility } of fixture.mixed.steps) {
      const entries = fixture.web.choices.map(({ id, variants }) => ({ id, slot, visibility, variant: variants.at(-1) }));
      const source = snapshot(baseline, [{ scope, region_id: actions, entries, order: statusOrder }]);
      const ordered = fixture.mixed.after.map((key) => entries.find(({ id }) => id === key)!);
      const saved = negotiated(source, scope, ordered.map((item) => ({ ...webEntry(item.id), ...item })));
      const plan = resolveComposerLayout(saved, factor);
      const groups = { "in-composer": plan.inComposer, "bottom-bar": plan.bottomBar, more: plan.overflow, hidden: plan.hidden };
      for (const [group, items] of Object.entries(groups)) {
        const managed = items.filter((item) => entries.some(({ id }) => id === item.id));
        expect(managed).toEqual(group === (visibility === "pinned" ? slot : visibility) ? ordered : []);
      }
    }
  });

  it("uses the V1 status fallback only without negotiation", () => {
    const { entry, steps } = fixture.mixed;
    for (const { visibility, legacy } of steps) {
      const old = snapshot([{ scope: globalScope, region_id: status, entries: [{ ...webEntry(entry.id), visibility }] }]);
      old.recommendation.baseline = old.layout.baseline;
      const original = resolveComposerLayout(old, factor);
      const current = { ...entry, visibility };
      const source = snapshot([{ scope: globalScope, region_id: actions, entries: [webEntry(entry.id)] }],
        [{ scope, region_id: actions, entries: [current] }]);
      const saved = negotiated(source, scope, [{ ...webEntry(entry.id), ...current }]);
      const plan = resolveComposerLayout(saved, factor);
      expect(original.visibility["core/composer.status-source"]).toBe(legacy);
      expect([...plan.inComposer, ...plan.overflow, ...plan.hidden]).toContainEqual(current);
    }
  });
});

it.each(fixture.mobile.scopes)("projects model variants only in the edited scope: %s", (scope) => {
  const { model } = fixture;
  const baseline = [{ scope: globalScope, region_id: actions, entries: [model] }];
  for (const variant of fixture.mobile.variants) {
    const source = snapshot(baseline, [{ scope, region_id: actions, entries: [{ id: model.id, variant, visibility: "more" }] }]);
    source.recommendation.baseline = baseline;
    for (const target of [...fixture.mobile.scopes, ...fixture.unsupported]) {
      const projected = projectUIPlacements(source.layout, source.recommendation, target);
      expect(effectiveUIPlacements({ ...source, effective: [] }, target)).toEqual(projected);
      const hosted = projected.flatMap((bucket) => bucket.entries ?? []).filter((entry) => entry.binding?.hosts.includes(target.split(":")[0]));
      const expected = target === scope ? { ...model, variant, visibility: "more" } : model;
      expect(hosted).toEqual(fixture.unsupported.includes(target) ? [] : [expected]);
    }
  }
});

it("keeps omitted pages out of both lists without losing More or Settings after a V1 reorder", () => {
  const { expected, protected: settings, shown, more } = fixture.sidebar;
  const prefs = readPrefs(expected.pages);
  const omitted = readSidebarOmitted([...expected.sidebar_omitted, settings]);
  expect([...omitted]).toEqual(expected.sidebar_omitted);
  const pages = prefs.order.map((k) => ({ k }));
  const plan = arrangeSections(pages, prefs, omitted);
  expect(plan.sections.flatMap((section) => section.pages.map((page) => page.k))).toEqual(shown);
  expect(plan.more.map((page) => page.k)).toEqual(more);
  expect(arrangeSections(pages, prefs).keys).toEqual(expected.pages.order);
});
