import type { OverviewEntry } from "../../../lib/overview-cards";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../../lib/ui-placements-effective";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import { uIPlacementID, type UIPlacementID, type UIPlacementScope } from "../../../lib/ui-placements-wire";
import { WORKBENCH_DOMAINS, WORKBENCH_REGIONS, type WorkbenchDomainId } from "../interface-layout-catalog";
import {
  resolveOverviewWorkbenchRegion,
  resolveWorkbenchRegion,
  type ResolvedWorkbenchRegion,
} from "../interface-layout-model";

export type FeedFilter = "all" | WorkbenchDomainId | "modified" | "hidden";

function partitionSnapshot({ layout, recommendation, effective }: PublicPlacements) {
  const partitions = new Map<string, PublicPlacements>();
  function partition(regionId: string) {
    let part = partitions.get(regionId);
    if (!part) {
      part = {
        layout: { ...layout, baseline: [], overrides: [] },
        recommendation: { ...recommendation, baseline: [], variant_choices: [], entry_choices: [] },
        effective,
      };
      partitions.set(regionId, part);
    }
    return part;
  }
  for (const bucket of layout.baseline) partition(bucket.region_id).layout.baseline.push(bucket);
  for (const bucket of layout.overrides) partition(bucket.region_id).layout.overrides.push(bucket);
  for (const bucket of recommendation.baseline) partition(bucket.region_id).recommendation.baseline.push(bucket);
  for (const choice of recommendation.variant_choices ?? []) {
    partition(choice.region_id).recommendation.variant_choices!.push(choice);
  }
  for (const choice of recommendation.entry_choices ?? []) {
    partition(choice.region_id).recommendation.entry_choices!.push(choice);
  }
  if (effective) {
    partition("core/composer.actions");
    partition("core/composer.status-bar");
  }
  return partitions;
}

export function createWorkbenchProjection(snapshot: PublicPlacements | undefined) {
  const partitions = snapshot && partitionSnapshot(snapshot);
  const cache = new Map<string, readonly ResolvedWorkbenchRegion[]>();
  return (scope: UIPlacementScope, formFactor: UIPlacementFormFactor) => {
    const key = `${scope}/${formFactor}`;
    let regions = cache.get(key);
    if (!regions) {
      const sheet = effectiveUIPlacements(snapshot, scope);
      regions = WORKBENCH_REGIONS.map((region) =>
        resolveWorkbenchRegion(region, partitions?.get(region.id), scope, formFactor, sheet),
      );
      cache.set(key, regions);
    }
    return regions;
  };
}

export function withNavigationPreferences(
  regions: readonly ResolvedWorkbenchRegion[],
  overviewPrefs: readonly OverviewEntry[],
  sidebarModified: boolean,
) {
  const resolvedRegions = regions.map((resolved) => {
    switch (resolved.region.id) {
      case "core/overview.cards-and-sections":
        return resolveOverviewWorkbenchRegion(resolved.region, overviewPrefs);
      case "core/navigation.sidebar-pages":
        return { ...resolved, modified: sidebarModified };
      default:
        return resolved;
    }
  });
  const regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion> = new Map(
    resolvedRegions.map((resolved) => [resolved.region.id, resolved]),
  );
  return {
    resolvedRegions,
    regionsById,
    overviewModified: regionsById.get("core/overview.cards-and-sections")?.modified ?? false,
    activeRegion: (regionId: string) => regionsById.get(regionId) ?? resolvedRegions[0]!,
  };
}

export function selectFeedDomains(regions: readonly ResolvedWorkbenchRegion[], filter: FeedFilter) {
  return WORKBENCH_DOMAINS.filter(
    (domain) => filter === "all" || filter === "modified" || filter === "hidden" || filter === domain.id,
  )
    .map((domain) => ({
      domain,
      regions: regions.filter((resolved) => {
        if (resolved.region.domain !== domain.id) return false;
        if (resolved.region.id === "core/composer.status-bar" && !resolved.items.length) return false;
        if (filter === "modified") return resolved.modified;
        if (filter === "hidden") return resolved.items.some((entry) => entry.visibility === "hidden");
        return true;
      }),
    }))
    .filter((group) => group.regions.length > 0);
}

export function reorderableOrderOf(resolved: ResolvedWorkbenchRegion) {
  const order: UIPlacementID[] = [];
  const adoptable: UIPlacementID[] = [];
  for (const entry of resolved.items) {
    if (entry.item.hostProtected) continue;
    if (entry.source !== "live" && entry.source !== "adoptable") continue;
    const pid = uIPlacementID(entry.item.id);
    order.push(pid);
    if (entry.source === "adoptable") adoptable.push(pid);
  }
  return { order, adoptable };
}
