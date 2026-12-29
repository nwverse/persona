/**
 * Pure TypeScript permanent host-owned Health read-only history & export contract (#41710, #38391).
 *
 * Mirrors `server/internal/healthhost/history/history.go` and `web/src/lib/health-history.ts`
 * with zero `@kit.*` / ArkUI imports so Node host unit tests import and exercise it directly.
 */

export const HEALTH_HISTORY_DATASETS = ['intake', 'strength', 'samples'] as const;
export type HealthHistoryDataset = (typeof HEALTH_HISTORY_DATASETS)[number];

/** Maximum page size accepted by server/internal/healthhost/history/history.go. */
export const MAX_HEALTH_HISTORY_LIMIT: number = 1000;
/** Default UI page size for incremental browsing. */
export const DEFAULT_HEALTH_HISTORY_LIMIT: number = 50;
/** Maximum sample type filters accepted by server/internal/healthhost/history/history.go. */
export const MAX_HEALTH_HISTORY_SAMPLE_TYPES: number = 200;
/** Header used by HubTransport to select or suppress a Manager route. */
export const HEALTH_HISTORY_MANAGER_HEADER: string = 'X-Persona-Manager';

export interface HealthIntakeHistoryRow {
  id: string;
  kind: string;
  amount: number;
  at: string;
  note: string;
  seq: number;
  created_at: string;
  deleted_at?: string;
}

export interface HealthStrengthHistoryRow {
  id: string;
  exercise: string;
  exercise_name: string;
  weight: number;
  reps: number;
  warmup: boolean;
  at: string;
  workout_id?: string;
  draft_id?: string;
  workout_start?: string;
  workout_end?: string;
  seq: number;
  created_at: string;
  deleted_at?: string;
}

export interface HealthArchiveAssociationRow {
  uuid: string;
  type: string;
}

export interface HealthArchiveSampleHistoryRow {
  seq: number;
  op: string;
  uuid: string;
  revision: number;
  type: string;
  kind?: string;
  start?: string;
  end?: string;
  tz?: string;
  tz_source?: string;
  value: number | null;
  value_label?: string;
  unit: string;
  source_bundle_id: string;
  source_name: string;
  source_version: string;
  associations?: HealthArchiveAssociationRow[];
  stream?: string;
  generation: number;
  received_at?: string;
  deleted_at?: string;
  reason?: string;
}

export type HealthHistoryRow =
  | HealthIntakeHistoryRow
  | HealthStrengthHistoryRow
  | HealthArchiveSampleHistoryRow;

export interface HealthHistoryPage<T = HealthHistoryRow> {
  changes: T[];
  next: string;
  has_more: boolean;
  high_water?: string;
}

export interface HealthHistoryQuery {
  /** Exclusive sequence cursor (`after >= 0`). */
  after?: string | number;
  /** Maximum rows per page (`1..1000`). */
  limit?: number;
  /** Sample type filter for the `samples` dataset only (empty values omitted). */
  types?: readonly string[];
  /** Optional explicit manager override; omitted or matching defaultManager targets the default manager. */
  manager?: string;
  /** Optional default manager ID used to collapse explicit-default overrides to header suppression. */
  defaultManager?: string;
}

export interface HealthHistoryExportResult {
  dataset: HealthHistoryDataset;
  filename: string;
  ndjson: string;
  recordCount: number;
  bytes: number;
}

export function isHealthHistoryDataset(value: string): value is HealthHistoryDataset {
  return value === 'intake' || value === 'strength' || value === 'samples';
}

function normalizeCursor(after: string | number | undefined): string | undefined {
  if (after === undefined || after === null || after === '') return undefined;
  const raw = typeof after === 'number'
    ? (Number.isSafeInteger(after) && after >= 0 ? String(after) : undefined)
    : after.trim();
  if (!raw || !/^\d+$/.test(raw)) return undefined;
  return raw;
}

function normalizeLimit(limit: number | undefined): string | undefined {
  if (limit === undefined || !Number.isFinite(limit)) return undefined;
  const n = Math.trunc(limit);
  if (n < 1) return '1';
  return String(Math.min(MAX_HEALTH_HISTORY_LIMIT, n));
}

function normalizeSampleTypes(types: readonly string[] | undefined): string | undefined {
  if (!types || types.length === 0) return undefined;
  const cleaned: string[] = [];
  for (let i = 0; i < types.length && cleaned.length < MAX_HEALTH_HISTORY_SAMPLE_TYPES; i++) {
    const trimmed = typeof types[i] === 'string' ? types[i].trim() : '';
    if (trimmed) cleaned.push(trimmed);
  }
  return cleaned.length > 0 ? cleaned.join(',') : undefined;
}

function buildHistoryPath(
  dataset: HealthHistoryDataset,
  exportRoute: boolean,
  query?: Pick<HealthHistoryQuery, 'after' | 'limit' | 'types'>
): string {
  const parts: string[] = ['space=health'];
  const after = normalizeCursor(query?.after);
  if (after !== undefined && after !== '0') parts.push('after=' + encodeURIComponent(after));
  const limit = normalizeLimit(query?.limit);
  if (limit !== undefined) parts.push('limit=' + encodeURIComponent(limit));
  if (dataset === 'samples') {
    const types = normalizeSampleTypes(query?.types);
    if (types) parts.push('types=' + encodeURIComponent(types));
  }
  const suffix = exportRoute ? '/export' : '';
  return '/api/v1/assistant/health/history/' + dataset + suffix + '?' + parts.join('&');
}

/** Builds the Hub API path for a paginated permanent Health history read. */
export function healthHistoryPath(
  dataset: HealthHistoryDataset,
  query?: Pick<HealthHistoryQuery, 'after' | 'limit' | 'types'>
): string {
  return buildHistoryPath(dataset, false, query);
}

/** Builds the Hub API path for a permanent Health history NDJSON export stream. */
export function healthHistoryExportPath(
  dataset: HealthHistoryDataset,
  query?: Pick<HealthHistoryQuery, 'after' | 'limit' | 'types'>
): string {
  return buildHistoryPath(dataset, true, query);
}

/**
 * Builds strict Manager-isolation headers for permanent Health history routes.
 *
 * - Default manager (omitted, blank, or matching `defaultManager`): returns `{ 'X-Persona-Manager': '' }`
 *   so `HubTransport` explicitly suppresses any active secondary-manager header on the transport.
 * - Explicit non-default manager: returns `{ 'X-Persona-Manager': cleanManager }`.
 */
export function healthHistoryHeaders(manager?: string, defaultManager?: string): Record<string, string> {
  const cleanManager = typeof manager === 'string' ? manager.trim() : '';
  const cleanDefault = typeof defaultManager === 'string' ? defaultManager.trim() : '';
  const headers: Record<string, string> = {};
  if (cleanManager && (!cleanDefault || cleanManager !== cleanDefault)) {
    headers[HEALTH_HISTORY_MANAGER_HEADER] = cleanManager;
  } else {
    headers[HEALTH_HISTORY_MANAGER_HEADER] = '';
  }
  return headers;
}

function readString(raw: Record<string, Object>, key: string): string {
  const v = raw[key];
  return typeof v === 'string' ? v : '';
}

function readNumber(raw: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = raw[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

function readOptionalNumber(raw: Record<string, Object>, key: string): number | null {
  const v = raw[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : null;
}

function readBool(raw: Record<string, Object>, key: string): boolean {
  return raw[key] === true;
}

function normalizeIntakeRow(raw: Record<string, Object>): HealthIntakeHistoryRow {
  const row: HealthIntakeHistoryRow = {
    id: readString(raw, 'id'),
    kind: readString(raw, 'kind'),
    amount: readNumber(raw, 'amount', 0),
    at: readString(raw, 'at'),
    note: readString(raw, 'note'),
    seq: Math.trunc(readNumber(raw, 'seq', 0)),
    created_at: readString(raw, 'created_at')
  };
  const deletedAt = readString(raw, 'deleted_at');
  if (deletedAt) row.deleted_at = deletedAt;
  return row;
}

function normalizeStrengthRow(raw: Record<string, Object>): HealthStrengthHistoryRow {
  const row: HealthStrengthHistoryRow = {
    id: readString(raw, 'id'),
    exercise: readString(raw, 'exercise'),
    exercise_name: readString(raw, 'exercise_name'),
    weight: readNumber(raw, 'weight', 0),
    reps: Math.trunc(readNumber(raw, 'reps', 0)),
    warmup: readBool(raw, 'warmup'),
    at: readString(raw, 'at'),
    seq: Math.trunc(readNumber(raw, 'seq', 0)),
    created_at: readString(raw, 'created_at')
  };
  const workoutId = readString(raw, 'workout_id');
  if (workoutId) row.workout_id = workoutId;
  const draftId = readString(raw, 'draft_id');
  if (draftId) row.draft_id = draftId;
  const workoutStart = readString(raw, 'workout_start');
  if (workoutStart) row.workout_start = workoutStart;
  const workoutEnd = readString(raw, 'workout_end');
  if (workoutEnd) row.workout_end = workoutEnd;
  const deletedAt = readString(raw, 'deleted_at');
  if (deletedAt) row.deleted_at = deletedAt;
  return row;
}

function normalizeSampleRow(raw: Record<string, Object>): HealthArchiveSampleHistoryRow {
  const row: HealthArchiveSampleHistoryRow = {
    seq: Math.trunc(readNumber(raw, 'seq', 0)),
    op: readString(raw, 'op') || 'upsert',
    uuid: readString(raw, 'uuid'),
    revision: Math.trunc(readNumber(raw, 'revision', 0)),
    type: readString(raw, 'type'),
    value: readOptionalNumber(raw, 'value'),
    unit: readString(raw, 'unit'),
    source_bundle_id: readString(raw, 'source_bundle_id'),
    source_name: readString(raw, 'source_name'),
    source_version: readString(raw, 'source_version'),
    generation: Math.trunc(readNumber(raw, 'generation', 0))
  };
  const kind = readString(raw, 'kind');
  if (kind) row.kind = kind;
  const start = readString(raw, 'start');
  if (start) row.start = start;
  const end = readString(raw, 'end');
  if (end) row.end = end;
  const tz = readString(raw, 'tz');
  if (tz) row.tz = tz;
  const tzSource = readString(raw, 'tz_source');
  if (tzSource) row.tz_source = tzSource;
  const valueLabel = readString(raw, 'value_label');
  if (valueLabel) row.value_label = valueLabel;
  const stream = readString(raw, 'stream');
  if (stream) row.stream = stream;
  const receivedAt = readString(raw, 'received_at');
  if (receivedAt) row.received_at = receivedAt;
  const deletedAt = readString(raw, 'deleted_at');
  if (deletedAt) row.deleted_at = deletedAt;
  const reason = readString(raw, 'reason');
  if (reason) row.reason = reason;
  const rawAssoc = raw['associations'];
  if (Array.isArray(rawAssoc)) {
    const associations: HealthArchiveAssociationRow[] = [];
    for (let i = 0; i < rawAssoc.length; i++) {
      const item = rawAssoc[i] as Object;
      if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
      const rec = item as Record<string, Object>;
      const uuid = readString(rec, 'uuid');
      const type = readString(rec, 'type');
      if (uuid || type) associations.push({ uuid, type });
    }
    if (associations.length > 0) row.associations = associations;
  }
  return row;
}

/** Normalizes a raw JSON response from `/api/v1/assistant/health/history/<dataset>`. */
export function normalizeHealthHistoryPage(
  dataset: HealthHistoryDataset,
  raw: Record<string, Object> | null | undefined,
  fallbackAfter?: string | number
): HealthHistoryPage<HealthHistoryRow> {
  const rawChanges = raw && Array.isArray(raw['changes']) ? (raw['changes'] as Object[]) : [];
  const changes: HealthHistoryRow[] = [];
  for (let i = 0; i < rawChanges.length; i++) {
    const item = rawChanges[i];
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = item as Record<string, Object>;
    if (dataset === 'intake') changes.push(normalizeIntakeRow(rec));
    else if (dataset === 'strength') changes.push(normalizeStrengthRow(rec));
    else changes.push(normalizeSampleRow(rec));
  }
  const rawNext = raw ? readString(raw, 'next').trim() : '';
  const next = rawNext || normalizeCursor(fallbackAfter) || '0';
  const page: HealthHistoryPage<HealthHistoryRow> = {
    changes,
    next,
    has_more: raw ? raw['has_more'] === true : false
  };
  const highWater = raw ? readString(raw, 'high_water').trim() : '';
  if (highWater) page.high_water = highWater;
  return page;
}

/** Extracts a safe export filename from `Content-Disposition`, falling back to the canonical dataset name. */
export function parseHealthHistoryExportFilename(
  contentDisposition: string | undefined | null,
  dataset: HealthHistoryDataset
): string {
  const fallback = 'health-' + dataset + '-history.ndjson';
  if (!contentDisposition) return fallback;
  const quoted = /filename="([^"]+)"/i.exec(contentDisposition);
  const bare = quoted ? null : /filename=([^\s;]+)/i.exec(contentDisposition);
  const candidate = (quoted?.[1] || bare?.[1] || '').trim();
  if (!candidate || candidate.length > 180 || candidate === '.' || candidate === '..' ||
    candidate.includes('/') || candidate.includes('\\') || candidate.includes('..') ||
    /[\u0000-\u001f\u007f]/.test(candidate)) {
    return fallback;
  }
  return candidate;
}

/** Case-insensitive lookup for an HTTP response header map. */
export function readResponseHeaderCaseInsensitive(
  headers: Record<string, string> | undefined | null,
  name: string
): string {
  if (!headers) return '';
  const target = name.toLowerCase();
  const keys = Object.keys(headers);
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    if (k.toLowerCase() === target) {
      return typeof headers[k] === 'string' ? headers[k] : '';
    }
  }
  return '';
}

/** Stable deduplication and ForEach key for a history row. */
export function healthHistoryRowKey(dataset: HealthHistoryDataset, row: HealthHistoryRow): string {
  if (dataset === 'samples') {
    const sample = row as HealthArchiveSampleHistoryRow;
    return String(sample.seq) + ':' + sample.uuid;
  }
  const entry = row as HealthIntakeHistoryRow | HealthStrengthHistoryRow;
  return String(entry.seq) + ':' + entry.id;
}

/** Appends rows from a subsequent page without duplicating previously loaded sequence keys. */
export function appendUniqueHealthHistoryRows(
  dataset: HealthHistoryDataset,
  prev: readonly HealthHistoryRow[],
  next: readonly HealthHistoryRow[]
): HealthHistoryRow[] {
  const seen = new Set<string>();
  const out: HealthHistoryRow[] = [];
  for (let i = 0; i < prev.length; i++) {
    const item = prev[i];
    seen.add(healthHistoryRowKey(dataset, item));
    out.push(item);
  }
  for (let i = 0; i < next.length; i++) {
    const item = next[i];
    const key = healthHistoryRowKey(dataset, item);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  return out;
}

/** Human-readable display label for a raw archive sample type slug. */
export function formatHealthHistorySampleType(raw: string | undefined | null): string {
  const cleaned = (raw || '').replace(/_/g, ' ').trim();
  if (!cleaned) return '';
  return cleaned.charAt(0).toUpperCase() + cleaned.slice(1);
}

/** Counts non-empty NDJSON records returned by an export stream. */
export function countHealthHistoryNdjsonLines(ndjson: string): number {
  if (!ndjson) return 0;
  const lines = ndjson.split(/\r?\n/);
  let count = 0;
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].trim().length > 0) count++;
  }
  return count;
}
