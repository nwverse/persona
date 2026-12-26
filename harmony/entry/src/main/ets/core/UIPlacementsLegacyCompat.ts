import type {
  UIPlacementLayout,
  UIPlacementOwnerRef,
  UIPlacementPlan,
  UIPlacementPlanChange,
  UIPlacementPlanChangeState,
  UIPlacementPlanSource,
  UIPlacementPlanSourceKind,
  UIPlacementProtectedUndo,
  UIPlacementRecommendation,
} from '../models/UIPlacementsWire';

export const UI_PLACEMENTS_FEATURE: string = 'ui_placements_v1';
const ENTRY_PRESENTATION_FEATURE: string = 'ui_placements_entry_presentation_v1';
export const UI_PLACEMENTS_PLAN_FEATURE: string = 'ui_placements_plan_v1';

const VALID_PLAN_SOURCE_KINDS: ReadonlySet<string> = new Set<string>(['recommendation', 'preset']);
const VALID_PLAN_STATES: ReadonlySet<string> = new Set<string>(['new', 'update', 'overrides', 'dormant']);

export interface UIPlacementRead {
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
  // Present only while the server marker is bound to the current layout revision. A stale or
  // malformed marker is dropped, which is the fail-closed availability rule for protected undo.
  protectedUndo?: UIPlacementProtectedUndo;
  entryPresentation?: boolean;
  /** True only when the live Hub hello advertised `ui_placements_plan_v1` on the public owner. */
  planSupported?: boolean;
}

export interface UIPlacementAccess {
  owner: UIPlacementOwnerRef;
  available: boolean;
  view?: string;
  planSupported?: boolean;
}

export function placementOwner(raw: Object | undefined): UIPlacementOwnerRef | undefined {
  const owner = raw as UIPlacementOwnerRef | undefined;
  return (owner?.kind === 'hub_public' || owner?.kind === 'assistant_private') &&
    typeof owner.hub_scope === 'string' && !!owner.hub_scope &&
    typeof owner.manager_id === 'string' && !!owner.manager_id ? owner : undefined;
}

export function samePlacementOwner(left: UIPlacementOwnerRef, right: UIPlacementOwnerRef): boolean {
  return left.kind === right.kind && left.hub_scope === right.hub_scope && left.manager_id === right.manager_id;
}

// An older Hub has no owner identity. A current Hub names its owner even when reads are offline.
export function publicPlacementAccess(hello: Record<string, Object>, hubScope: string): UIPlacementAccess | undefined {
  const owner = placementOwner(hello['ui_placements_owner']);
  if (owner?.kind !== 'hub_public' || owner.hub_scope !== hubScope || hello['hub_id'] !== hubScope) return undefined;
  const features = hello['features'];
  if (!Array.isArray(features) || !features.includes(UI_PLACEMENTS_FEATURE)) return { owner, available: false };
  const access: UIPlacementAccess = {
    owner,
    available: true,
    view: features.includes(ENTRY_PRESENTATION_FEATURE) ? ENTRY_PRESENTATION_FEATURE : '',
  };
  if (features.includes(UI_PLACEMENTS_PLAN_FEATURE)) access.planSupported = true;
  return access;
}

export function decodePlacementLayout(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementLayout | undefined {
  const layout = raw?.['layout'] as UIPlacementLayout | undefined;
  const owner = placementOwner(layout?.owner);
  if (!layout || !owner || !samePlacementOwner(owner, expected) ||
    typeof layout.revision !== 'string' || !layout.revision || !Array.isArray(layout.baseline) ||
    !Array.isArray(layout.overrides)) return undefined;
  return layout;
}

// Decode the single protected-undo marker. It is usable only when its committed revision equals the
// current layout revision; an older Hub omits the member entirely and a concurrent edit leaves a stale
// marker that must not be exposed. The large previous image stays server-side and is never projected.
export function decodePlacementProtectedUndo(raw: Object | undefined, layoutRevision: string): UIPlacementProtectedUndo | undefined {
  const marker = raw as UIPlacementProtectedUndo | undefined;
  if (!marker || typeof marker.revision !== 'string' || marker.revision.length === 0 ||
    marker.revision !== layoutRevision) return undefined;
  const decoded: UIPlacementProtectedUndo = { revision: marker.revision };
  if (Array.isArray(marker.scopes)) {
    const scopes: string[] = [];
    for (const scope of marker.scopes as Object[]) {
      if (typeof scope === 'string' && scope.length > 0) scopes.push(scope);
    }
    if (scopes.length > 0) decoded.scopes = scopes;
  }
  if (typeof marker.preset_id === 'string' && marker.preset_id.length > 0) decoded.preset_id = marker.preset_id;
  return decoded;
}

export function decodePlacementRead(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementRead | undefined {
  const layout = decodePlacementLayout(raw, expected);
  const recommendation = raw?.['recommendation'] as UIPlacementRecommendation | undefined;
  if (!layout || !recommendation || !Array.isArray(recommendation.baseline)) return undefined;
  const read: UIPlacementRead = { layout, recommendation };
  const protectedUndo = decodePlacementProtectedUndo(raw?.['protected_undo'] as Object | undefined, layout.revision);
  if (protectedUndo) read.protectedUndo = protectedUndo;
  return read;
}

/** Decode a server-computed diff plan (`GET /api/v1/navigation/placements/plan`). Keys remain opaque strings. */
export function decodePlacementPlan(
  raw: Record<string, Object> | undefined,
  expectedOwner: UIPlacementOwnerRef,
  expectedScope: string,
  expectedSource: UIPlacementPlanSource,
): UIPlacementPlan | undefined {
  if (!raw || typeof raw !== 'object') return undefined;
  const owner = placementOwner(raw['owner']);
  if (!owner || !samePlacementOwner(owner, expectedOwner)) return undefined;
  const revision = raw['revision'];
  const scope = raw['scope'];
  const digest = raw['plan_digest'];
  const rawSource = raw['source'] as UIPlacementPlanSource | undefined;
  const rawChanges = raw['changes'];
  if (typeof revision !== 'string' || !revision ||
    typeof scope !== 'string' || scope !== expectedScope ||
    typeof digest !== 'string' || !digest ||
    !rawSource || typeof rawSource !== 'object' ||
    typeof rawSource.kind !== 'string' || !VALID_PLAN_SOURCE_KINDS.has(rawSource.kind) ||
    rawSource.kind !== expectedSource.kind ||
    !Array.isArray(rawChanges)) {
    return undefined;
  }
  if (expectedSource.kind === 'preset' && rawSource.preset_id !== expectedSource.preset_id) return undefined;
  const source: UIPlacementPlanSource = { kind: rawSource.kind as UIPlacementPlanSourceKind };
  if (typeof rawSource.preset_id === 'string' && rawSource.preset_id.length > 0) source.preset_id = rawSource.preset_id;

  const changes: UIPlacementPlanChange[] = [];
  const seenKeys = new Set<string>();
  for (const item of rawChanges as Object[]) {
    const candidate = item as UIPlacementPlanChange | undefined;
    if (!candidate || typeof candidate !== 'object' ||
      typeof candidate.key !== 'string' || !candidate.key || seenKeys.has(candidate.key) ||
      typeof candidate.region_id !== 'string' || !candidate.region_id ||
      typeof candidate.leaf !== 'string' || !candidate.leaf ||
      typeof candidate.write_scope !== 'string' || !candidate.write_scope ||
      typeof candidate.state !== 'string' || !VALID_PLAN_STATES.has(candidate.state) ||
      !candidate.target || typeof candidate.target !== 'object') {
      return undefined;
    }
    seenKeys.add(candidate.key);
    const change: UIPlacementPlanChange = {
      key: candidate.key,
      region_id: candidate.region_id,
      leaf: candidate.leaf,
      write_scope: candidate.write_scope,
      target: candidate.target,
      state: candidate.state as UIPlacementPlanChangeState,
    };
    if (typeof candidate.id === 'string' && candidate.id.length > 0) change.id = candidate.id;
    if (candidate.current && typeof candidate.current === 'object') change.current = candidate.current;
    changes.push(change);
  }
  return { owner, revision, scope, source, plan_digest: digest, changes };
}
