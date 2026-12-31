// Pure view-model helpers for the lightweight direction OKR and the independent metrics board.
// The server owns every business rule; this module only orders imported/read points for the chart, merges
// paginated lists and formats values for display. It never derives status, scores or progress.
import { formatDate, formatNumber } from "../../../i18n";
import type { OkrMetricPoint, OkrPage, OkrProgressNote } from "../api";

/** Formats a numeric metric value with its unit. */
export function formatOkrValue(value: number | null | undefined, unit?: string): string {
  if (value == null || !Number.isFinite(value)) return "—";
  const abs = Math.abs(value);
  const maxFrac = abs >= 100 || Number.isInteger(value) ? 0 : abs >= 10 ? 1 : 2;
  const formatted = formatNumber(value, { maximumFractionDigits: maxFrac });
  if (!unit) return formatted;
  if (unit === "%") return `${formatted}%`;
  return `${formatted} ${unit}`;
}

/** Formats a signed delta with an explicit plus/minus sign. */
export function formatOkrDelta(delta: number | null | undefined, unit?: string): string {
  if (delta == null || !Number.isFinite(delta)) return "—";
  if (Object.is(delta, -0) || Math.abs(delta) < 1e-9) {
    return unit === "%" ? "0%" : unit ? `0 ${unit}` : "0";
  }
  const sign = delta > 0 ? "+" : "−";
  const abs = Math.abs(delta);
  const maxFrac = abs >= 100 || Number.isInteger(abs) ? 0 : abs >= 10 ? 1 : 2;
  const formatted = formatNumber(abs, { maximumFractionDigits: maxFrac });
  if (!unit) return `${sign}${formatted}`;
  if (unit === "%") return `${sign}${formatted}%`;
  return `${sign}${formatted} ${unit}`;
}

export interface OkrChartPoint {
  id: string;
  label: string;
  value: number;
  at?: string;
  order?: number;
  note?: string;
}

function parseTime(at?: string): number | null {
  if (!at) return null;
  const ms = Date.parse(at);
  return Number.isFinite(ms) ? ms : null;
}

function compareId(a: { id: string }, b: { id: string }): number {
  return a.id.localeCompare(b.id);
}

/**
 * Canonical reading order, matching the server scan (SortKey descending): timed points come first, newest
 * time first; order-only legacy readings follow by descending order; readings with neither time nor order
 * come last. The chart order and the "latest value" pick use this same rule.
 */
export function compareMetricPoints(a: OkrMetricPoint, b: OkrMetricPoint): number {
  const ta = parseTime(a.at);
  const tb = parseTime(b.at);
  if (ta !== null && tb !== null) return tb - ta || compareId(a, b);
  if (ta !== null) return -1;
  if (tb !== null) return 1;
  const oa = a.order;
  const ob = b.order;
  if (oa != null && ob != null) return ob - oa || compareId(a, b);
  if (oa != null) return -1;
  if (ob != null) return 1;
  return compareId(a, b);
}

export function orderMetricPoints(points: readonly OkrMetricPoint[]): OkrMetricPoint[] {
  return [...points].sort(compareMetricPoints);
}

/** Latest reading under the canonical order; null when there are no points. Zero is a real value. */
export function latestMetricPoint(points: readonly OkrMetricPoint[]): OkrMetricPoint | null {
  if (points.length === 0) return null;
  return orderMetricPoints(points)[0] ?? null;
}

/**
 * Builds chart points in chronological order with compact axis labels. Readings without a recorded time (legacy
 * order-only imports) are labelled by their order and never given a fabricated timestamp.
 */
export function buildChartPoints(points: readonly OkrMetricPoint[]): OkrChartPoint[] {
  return orderMetricPoints(points).map((point, index) => {
    const time = parseTime(point.at);
    const label =
      time !== null
        ? formatDate(new Date(time), { month: "short", day: "numeric" })
        : `#${point.order ?? index + 1}`;
    return {
      id: point.id,
      label,
      value: point.value,
      ...(point.at ? { at: point.at } : {}),
      ...(point.order !== undefined ? { order: point.order } : {}),
      ...(point.note ? { note: point.note } : {}),
    };
  });
}

/**
 * Progress notes newest-first. Notes missing `at` (legacy data) keep their incoming stable position after timed
 * notes; the server normally sends notes newest-first already.
 */
export function sortProgressNotes(notes: readonly OkrProgressNote[]): OkrProgressNote[] {
  return [...notes].sort((a, b) => {
    const ta = parseTime(a.at);
    const tb = parseTime(b.at);
    if (ta === null && tb === null) return 0;
    if (ta === null) return 1;
    if (tb === null) return -1;
    return tb - ta || compareId(a, b);
  });
}

/** Appends incoming items that are not already present, keyed by stable id. */
export function mergeItemsById<T extends { id: string }>(
  existing: readonly T[],
  incoming: readonly T[],
): T[] {
  const seen = new Set(existing.map((item) => item.id));
  const merged = [...existing];
  for (const item of incoming) {
    if (seen.has(item.id)) continue;
    seen.add(item.id);
    merged.push(item);
  }
  return merged;
}

/** Short placeholder code for tasks that cannot be titled (deleted or no access). */
export function shortTaskId(id: string): string {
  const trimmed = id.trim();
  const bare = trimmed.split(/[_-]/).filter(Boolean).pop() ?? trimmed;
  const tail = bare.slice(-8);
  return tail || trimmed.slice(-8);
}

export interface OkrNotePageState {
  items: OkrProgressNote[];
  cursor?: string;
  loading: boolean;
  /** True once the server returned no further cursor. */
  exhausted: boolean;
}

export interface OkrPointPageState {
  items: OkrMetricPoint[];
  cursor?: string;
  loading: boolean;
  exhausted: boolean;
}

export function notePageState(page?: OkrPage<OkrProgressNote>): OkrNotePageState {
  const items = sortProgressNotes(page?.items ?? []);
  const cursor = page?.next_cursor;
  return {
    items,
    ...(cursor ? { cursor } : {}),
    loading: false,
    exhausted: !cursor,
  };
}

export function pointPageState(page?: OkrPage<OkrMetricPoint>): OkrPointPageState {
  const items = Array.isArray(page?.items) ? [...page.items] : [];
  const cursor = page?.next_cursor;
  return {
    items,
    ...(cursor ? { cursor } : {}),
    loading: false,
    exhausted: !cursor,
  };
}
