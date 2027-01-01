// Tolerant reader and decoder for GET /api/v1/assistant/capabilities and detail (#28451).
// Lives inside the lazy Settings › Integrations boundary so startup bundle cost stays 0 B.
import { currentLanguage } from "../i18n";
import { enc } from "./api";
import {
  CAPABILITY_SECTION_EDITS, CAPABILITY_SECTION_KINDS,
  capabilityContributionPointID, capabilityManagerID, capabilityModuleID, capabilityResourceID, integrationCategoryID,
  parseCapabilityKind, parseCapabilityOrigin, parseCapabilityState, parseCapabilityTier,
  type CapabilityAvailabilityReason, type CapabilityContribution, type CapabilityKind, type CapabilityManagerID,
  type CapabilityModuleLifecycle, type CapabilityOrigin, type CapabilityRelationshipIssue, type CapabilityResourceID,
  type CapabilitySectionEdit, type CapabilitySectionKind, type CapabilityState, type CapabilityTier,
  type IntegrationCategoryID, type IntegrationCategoryMeta,
} from "./capabilities-catalog-wire";
import type { ManagerList } from "./managers";
import { AssistantScopeUnverified, type ScopedAssistantClient } from "./scoped-assistant-api";

const PATH = "/assistant/capabilities";

export type DecodedCapabilityKind = CapabilityKind | (string & {});
export type DecodedCapabilityOrigin = CapabilityOrigin | (string & {});
export type DecodedCapabilityTier = CapabilityTier | (string & {});
export type DecodedCapabilityState = CapabilityState | (string & {});
export type DecodedCapabilityReason = CapabilityAvailabilityReason | (string & {});
export type DecodedCapabilityRelationshipIssue = CapabilityRelationshipIssue | (string & {});

export interface DecodedCapabilityRef {
  manager: CapabilityManagerID;
  kind: DecodedCapabilityKind;
  id: CapabilityResourceID;
}

export interface DecodedCapabilityAvailability {
  state: DecodedCapabilityState;
  reason?: DecodedCapabilityReason;
}

export interface DecodedCapabilityCatalogItem {
  ref: DecodedCapabilityRef;
  name: string;
  description?: string;
  origin: DecodedCapabilityOrigin;
  categories: IntegrationCategoryID[];
  tier: DecodedCapabilityTier;
  availability: DecodedCapabilityAvailability;
  relationship_issue?: DecodedCapabilityRelationshipIssue;
  module_lifecycle?: CapabilityModuleLifecycle;
  effective?: { reason_code?: string; next_action?: string; reason?: string; provider_missing?: boolean };
  contributions?: CapabilityContribution[];
}

export interface DecodedCapabilityCatalog {
  categories: IntegrationCategoryMeta[];
  items: DecodedCapabilityCatalogItem[];
  total: number;
}

export interface DecodedCapabilitySection {
  kind: CapabilitySectionKind;
  ref: DecodedCapabilityRef;
  availability: DecodedCapabilityAvailability;
  edit: CapabilitySectionEdit;
  credentials_edit?: CapabilitySectionEdit;
}

export interface DecodedCapabilityDetail {
  item: DecodedCapabilityCatalogItem;
  sections: DecodedCapabilitySection[];
}

/** Whether the exact target manager advertises the unified capabilities catalog API. */
export function supportsCapabilitiesCatalog(roster: ManagerList | null, manager: string): boolean {
  return roster?.managers.find((entry) => entry.id === manager)?.capabilities_catalog_v1 === true;
}

/** True when a decoded kind is one of the known wire kinds. */
export function isKnownCapabilityKind(kind: string): kind is CapabilityKind {
  return typeof parseCapabilityKind(kind) === "string";
}

/** True when a decoded origin is one of the known wire origins. */
export function isKnownCapabilityOrigin(origin: string): origin is CapabilityOrigin {
  return typeof parseCapabilityOrigin(origin) === "string";
}

/** True when a decoded tier is one of the known wire tiers. */
export function isKnownCapabilityTier(tier: string): tier is CapabilityTier {
  return typeof parseCapabilityTier(tier) === "string";
}

/** True when a decoded availability state is one of the known wire states. */
export function isKnownCapabilityState(state: string): state is CapabilityState {
  return typeof parseCapabilityState(state) === "string";
}

function asRecord(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
}

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

function decodeRef(raw: unknown, manager: string): DecodedCapabilityRef {
  const rec = asRecord(raw);
  const owner = nonEmptyString(rec?.manager);
  const kind = nonEmptyString(rec?.kind);
  const id = nonEmptyString(rec?.id);
  if (!owner || owner !== manager || !kind || !id) {
    throw new AssistantScopeUnverified();
  }
  return {
    manager: capabilityManagerID(owner),
    kind,
    id: capabilityResourceID(id),
  };
}

function decodeAvailability(raw: unknown): DecodedCapabilityAvailability {
  const rec = asRecord(raw);
  const state = nonEmptyString(rec?.state);
  if (!state) throw new AssistantScopeUnverified();
  const reason = nonEmptyString(rec?.reason);
  return reason ? { state, reason } : { state };
}

function decodeModuleLifecycle(raw: unknown): CapabilityModuleLifecycle | undefined {
  const rec = asRecord(raw);
  if (!rec) return undefined;
  const moduleId = nonEmptyString(rec.module_id);
  if (
    !moduleId ||
    typeof rec.enabled !== "boolean" ||
    typeof rec.loaded !== "boolean" ||
    typeof rec.compiled !== "boolean" ||
    typeof rec.restart_required !== "boolean" ||
    typeof rec.hot_reload !== "boolean"
  ) {
    return undefined;
  }
  const reason = nonEmptyString(rec.reason);
  return {
    module_id: capabilityModuleID(moduleId),
    enabled: rec.enabled,
    loaded: rec.loaded,
    compiled: rec.compiled,
    restart_required: rec.restart_required,
    hot_reload: rec.hot_reload,
    ...(reason ? { reason } : {}),
  };
}

function decodeContributions(raw: unknown): CapabilityContribution[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const out: CapabilityContribution[] = [];
  for (const entry of raw) {
    const rec = asRecord(entry);
    if (!rec) continue;
    const point = nonEmptyString(rec.point);
    const count = rec.count;
    if (!point || typeof count !== "number" || !Number.isFinite(count) || count < 0) continue;
    const names = Array.isArray(rec.names)
      ? rec.names.filter((name): name is string => typeof name === "string" && name.trim() !== "")
      : undefined;
    out.push({
      point: capabilityContributionPointID(point),
      count: Math.trunc(count),
      ...(names && names.length > 0 ? { names } : {}),
    });
  }
  return out.length > 0 ? out : undefined;
}

function decodeCategoriesList(raw: unknown): IntegrationCategoryID[] {
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  const out: IntegrationCategoryID[] = [];
  for (const entry of raw) {
    const slug = nonEmptyString(entry);
    if (!slug || seen.has(slug)) continue;
    seen.add(slug);
    out.push(integrationCategoryID(slug));
  }
  return out;
}

function decodeCategoryMetas(raw: unknown): IntegrationCategoryMeta[] {
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  const out: IntegrationCategoryMeta[] = [];
  for (const entry of raw) {
    const rec = asRecord(entry);
    const id = nonEmptyString(rec?.id);
    const label = nonEmptyString(rec?.label);
    const order = rec?.order;
    const count = rec?.count;
    if (!id || !label || seen.has(id)) continue;
    if (typeof order !== "number" || !Number.isFinite(order)) continue;
    if (typeof count !== "number" || !Number.isFinite(count) || count < 0) continue;
    seen.add(id);
    const icon = nonEmptyString(rec?.icon);
    out.push({
      id: integrationCategoryID(id),
      label,
      order,
      count: Math.trunc(count),
      ...(icon ? { icon } : {}),
    });
  }
  out.sort((a, b) => a.order - b.order);
  return out;
}

/**
 * Decodes a single catalog item tolerantly: foreign-manager refs and structurally invalid payloads
 * throw `AssistantScopeUnverified`, while future `kind`, `origin`, `tier`, `state`, `reason`,
 * `relationship_issue`, and custom category slugs are preserved instead of dropping the item or catalog.
 */
export function decodeCapabilityCatalogItem(raw: unknown, manager: string): DecodedCapabilityCatalogItem {
  const rec = asRecord(raw);
  if (!rec) throw new AssistantScopeUnverified();
  const ref = decodeRef(rec.ref, manager);
  if (typeof rec.name !== "string") throw new AssistantScopeUnverified();
  const availability = decodeAvailability(rec.availability);
  const origin = nonEmptyString(rec.origin) ?? "unknown";
  const tier = nonEmptyString(rec.tier) ?? "featured";
  const description = nonEmptyString(rec.description);
  const relationshipIssue = nonEmptyString(rec.relationship_issue);
  const moduleLifecycle = decodeModuleLifecycle(rec.module_lifecycle);
  const effective = asRecord(rec.effective);
  const contributions = decodeContributions(rec.contributions);
  return {
    ref,
    name: rec.name,
    ...(description ? { description } : {}),
    origin,
    categories: decodeCategoriesList(rec.categories),
    tier,
    availability,
    ...(relationshipIssue ? { relationship_issue: relationshipIssue } : {}),
    ...(moduleLifecycle ? { module_lifecycle: moduleLifecycle } : {}),
    ...(effective ? { effective: effective as DecodedCapabilityCatalogItem["effective"] } : {}),
    ...(contributions ? { contributions } : {}),
  };
}

/**
 * True when a built-in extension host's standalone provider is not installed. Current Hubs omit these placeholders
 * from the catalog list and set the explicit `provider_missing` flag on direct detail responses; older Hubs omit the
 * flag and stamp `unavailable/runtime_error` alongside `missing_dependency`/`install` on catalog-only placeholders.
 */
export function isExtensionProviderMissing(item: {
  origin?: string;
  availability?: { state?: string; reason?: string };
  module_lifecycle?: unknown;
  effective?: {
    provider_missing?: boolean;
    reason_code?: string;
    next_action?: string;
  };
}): boolean {
  // Older Hubs stamped `provider_missing: true` even when a built-in extension module failed to load
  // (`reason_code: "module_load_failed"`). Never hide or misclassify a real load failure as "not installed".
  if (item.effective?.reason_code === "module_load_failed") return false;
  const explicit = item.effective?.provider_missing;
  if (typeof explicit === "boolean") return explicit;
  return item.origin === "builtin_extension" &&
    item.availability?.state === "unavailable" &&
    item.availability?.reason === "runtime_error" &&
    Boolean(item.module_lifecycle) &&
    item.effective?.reason_code === "missing_dependency" &&
    item.effective?.next_action === "install";
}

/** Decodes `GET /api/v1/assistant/capabilities` while enforcing exact manager ownership. */
export function decodeCapabilitiesCatalog(raw: unknown, manager: string): DecodedCapabilityCatalog {
  const rec = asRecord(raw);
  if (!rec || !Array.isArray(rec.items)) throw new AssistantScopeUnverified();
  if (rec.categories !== undefined && !Array.isArray(rec.categories)) throw new AssistantScopeUnverified();
  const rawItems = rec.items.map((item) => decodeCapabilityCatalogItem(item, manager));
  const rawCategories = decodeCategoryMetas(rec.categories);
  const rawTotal = typeof rec.total === "number" && Number.isSafeInteger(rec.total) && rec.total >= 0
    ? rec.total
    : rawItems.length;
  // Rolling-upgrade compatibility: current Hubs already omit uninstalled retired placeholders server-side and keep
  // server-owned category counts authoritative. Only when an older Hub still includes provider-missing placeholders in
  // the list do we drop them and subtract their contribution from the Hub's category counts and total.
  const removed = rawItems.filter(isExtensionProviderMissing);
  if (removed.length === 0) {
    return { categories: rawCategories, items: rawItems, total: rawTotal };
  }
  const items = rawItems.filter((item) => !isExtensionProviderMissing(item));
  const removedByCategory = new Map<string, number>();
  for (const item of removed) {
    for (const catId of item.categories) {
      removedByCategory.set(catId, (removedByCategory.get(catId) ?? 0) + 1);
    }
  }
  const categories = rawCategories.map((cat) => {
    const drop = removedByCategory.get(cat.id) ?? 0;
    return drop > 0 ? { ...cat, count: Math.max(0, cat.count - drop) } : cat;
  });
  return { categories, items, total: Math.max(0, rawTotal - removed.length) };
}

/** Decodes `GET /api/v1/assistant/capabilities/{kind}/{id}` while verifying manager ownership and target identity. */
export function decodeCapabilityDetail(raw: unknown, manager: string, kind: string, id: string): DecodedCapabilityDetail {
  const rec = asRecord(raw);
  if (!rec || !Array.isArray(rec.sections)) throw new AssistantScopeUnverified();
  const item = decodeCapabilityCatalogItem(rec.item, manager);
  const sections: DecodedCapabilitySection[] = [];
  for (const entry of rec.sections) {
    const sec = asRecord(entry);
    if (!sec) continue;
    const ref = decodeRef(sec.ref, manager);
    const secKind = nonEmptyString(sec.kind);
    const edit = nonEmptyString(sec.edit);
    if (!secKind || !CAPABILITY_SECTION_KINDS.includes(secKind as CapabilitySectionKind)) continue;
    if (!edit || !CAPABILITY_SECTION_EDITS.includes(edit as CapabilitySectionEdit)) continue;
    const availability = decodeAvailability(sec.availability);
    const credEdit = nonEmptyString(sec.credentials_edit);
    sections.push({
      kind: secKind as CapabilitySectionKind,
      ref,
      availability,
      edit: edit as CapabilitySectionEdit,
      ...(credEdit && CAPABILITY_SECTION_EDITS.includes(credEdit as CapabilitySectionEdit)
        ? { credentials_edit: credEdit as CapabilitySectionEdit }
        : {}),
    });
  }
  const matches = (ref: DecodedCapabilityRef) => ref.kind === kind && ref.id === id;
  // Rolling-upgrade / deep-link aliases (builtin_module:<id> or legacy connector/channel:<id>) can resolve
  // server-side to a canonical extension item with no sections when catalog-only or stopped; validate the
  // explicit module or contribution ownership on the returned item instead of relaxing scope verification.
  const matchesModuleAlias = kind === "builtin_module" && item.module_lifecycle?.module_id === id;
  const matchesContributionAlias = (kind === "connector" || kind === "channel") &&
    Boolean(item.contributions?.some((c) => (c.point === kind || c.point === `${kind}s`) && c.names?.includes(id)));
  if (!matches(item.ref) && !sections.some(({ ref }) => matches(ref)) && !matchesModuleAlias && !matchesContributionAlias) {
    throw new AssistantScopeUnverified();
  }
  return { item, sections };
}

function langQuery(): string {
  const lang = currentLanguage();
  return lang ? `?lang=${encodeURIComponent(lang)}` : "";
}

/** Reads the per-manager capability catalog using the scoped assistant client (X-Persona-Manager + lang). */
export async function readCapabilitiesCatalog(client: ScopedAssistantClient, fresh = false): Promise<DecodedCapabilityCatalog> {
  const result = await client.read<unknown>(`${PATH}${langQuery()}`, { fresh });
  return decodeCapabilitiesCatalog(result, client.managerId);
}

/** Reads one canonical capability detail using the scoped assistant client. */
export async function readCapabilityDetail(
  client: ScopedAssistantClient,
  kind: string,
  id: string,
  fresh = false,
): Promise<DecodedCapabilityDetail> {
  const result = await client.read<unknown>(`${PATH}/${enc(kind)}/${enc(id)}${langQuery()}`, { fresh });
  return decodeCapabilityDetail(result, client.managerId, kind, id);
}
