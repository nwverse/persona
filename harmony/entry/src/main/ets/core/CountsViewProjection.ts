import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectCountsViewsOrFallback } from './CoreProjections.ts';
import type { CountsManagerRosterEntry, CountsMetricId, HubCountsView, KeptHubCountsViews } from './CountsView.ts';

const parsed = new BackgroundProjection(2);
const badges = new BackgroundProjection(6);

export function bindCountsViewsCore(worker: ProjectionWorker | undefined): void {
  parsed.bind(worker);
  badges.bind(worker);
}

export function clearCountsViewsCore(): void {
  parsed.clear();
  badges.clear();
}

interface Retained {
  hub: string;
  manager: string;
  view: HubCountsView;
}

interface CountsReply {
  kept: Retained[];
  totals: Record<string, number>;
}

// JSON.stringify alone can alias different inputs (notably -0, non-finite numbers and custom toJSON).
// Only cache plain wire data. The 16 KiB UTF-8 guard has already run, even on hits.
function lossless(value: Object | null | undefined, depth: number): boolean {
  if (typeof value === 'number') return Number.isFinite(value) && !Object.is(value, -0);
  if (value === null || typeof value === 'boolean' || typeof value === 'string') return true;
  if (!value || typeof value !== 'object' || depth > 8 || 'toJSON' in value) return false;
  if (Array.isArray(value)) {
    for (const child of value as Object[]) if (!lossless(child, depth + 1)) return false;
    return true;
  }
  const record = value as Record<string, Object>;
  if (Object.getPrototypeOf(record) !== Object.prototype) return false;
  const keys = Object.keys(record);
  if (Object.getOwnPropertyNames(record).length !== keys.length) return false;
  for (const key of keys) {
    const field = Object.getOwnPropertyDescriptor(record, key);
    if (!field || field.get || !lossless(record[key], depth + 1)) return false;
  }
  return true;
}

// The native reader validates the envelope but retains the raw JSON. Never use that echo as a substitute for
// TS validation of keys, held reasons or totals. Reuse only a view that already has the exact decoded shape.
export function projectedCountsView(raw: Record<string, Object>, encoded: string,
  pureTS: () => HubCountsView | undefined): HubCountsView | undefined {
  if (!parsed.enabled) return pureTS();
  let supported: boolean;
  try {
    supported = lossless(raw, 0);
  } catch (_) {
    return pureTS();
  }
  if (!supported) return pureTS();
  return projectCountsViewsOrFallback(encoded, (json: string): HubCountsView | undefined => {
    const reply = JSON.parse(json) as CountsReply;
    return reply.kept.length === 1 ? reply.kept[0].view : undefined;
  }, (): HubCountsView | undefined => {
    const local = pureTS();
    if (!local || !parsed.canSubmit || !Number.isSafeInteger(local.as_of) || JSON.stringify(local) !== encoded) return local;
    // A single isolated arrival has no roster or previous revision. Its totals come from n, not view.totals.
    const row: Retained = { hub: 'view', manager: 'source', view: local };
    const totals: Record<string, number> = {};
    for (const id of Object.keys(local.counts).sort()) {
      const metric = local.counts[id as CountsMetricId];
      if (metric) totals[id] = metric.n;
    }
    const expected: CountsReply = { kept: [row], totals };
    const request = '{"given":{"kept":[]},"when":{"event":"arrived","hub":"view","manager":"source","view":' + encoded + '}}';
    parsed.read(request, JSON.stringify(expected), encoded);
    return local;
  }, parsed);
}

// A restart is the identity event for retained views. The key includes all roster gates, the selected
// manager, revision, epoch, metric and its n. Never walk or retain lists of card IDs for a badge.
function scope(kept: KeptHubCountsViews, hub: string, roster: readonly CountsManagerRosterEntry[],
  metric: CountsMetricId, manager: string | undefined): Retained[] | undefined {
  const rows: Retained[] = [];
  const seen = new Set<string>();
  let remaining = 16384;
  for (const entry of roster) {
    if (typeof entry.id !== 'string' || entry.id.length > 512 || typeof entry.online !== 'boolean' ||
      (entry.installing !== undefined && (typeof entry.installing !== 'string' || entry.installing.length > 512)) ||
      (entry.counts_view !== undefined && typeof entry.counts_view !== 'boolean')) return undefined;
    if (entry.installing || (manager !== undefined && manager !== entry.id)) continue;
    if ((entry.online && entry.counts_view !== true) || !entry.id.trim() || seen.has(entry.id)) return undefined;
    const view = kept[hub]?.[entry.id];
    const value = view?.counts?.[metric];
    if (!view || !value || !Number.isSafeInteger(value.n) || value.n < 0 || !Number.isSafeInteger(view.rev) ||
      !Number.isSafeInteger(view.as_of) || typeof view.epoch !== 'string' || !view.epoch || typeof view.build !== 'string') return undefined;
    remaining -= hub.length + entry.id.length + view.epoch.length + view.build.length;
    if (remaining < 0) return undefined;
    seen.add(entry.id);
    rows.push({ hub, manager: entry.id, view: { epoch: view.epoch, rev: view.rev, as_of: view.as_of, build: view.build,
      counts: { [metric]: { n: value.n } } } });
  }
  return rows.length > 0 ? rows : undefined;
}

export function projectedMetricCount(kept: KeptHubCountsViews, hub: string, features: readonly string[],
  roster: readonly CountsManagerRosterEntry[], metric: CountsMetricId, manager: string | undefined,
  pureTS: () => number | undefined): number | undefined {
  if (!badges.enabled || roster.length > 64 || features.length > 256 || typeof hub !== 'string' || hub.length > 512 ||
    !hub.trim() || (manager !== undefined && typeof manager !== 'string') ||
    features.some((flag: string) => typeof flag !== 'string' || flag.length > 256)) return pureTS();
  const rows = scope(kept, hub, roster, metric, manager);
  if (!rows) return pureTS();
  const gates = roster.map((m: CountsManagerRosterEntry): CountsManagerRosterEntry =>
    ({ id: m.id, online: m.online, installing: m.installing, counts_view: m.counts_view }));
  const key = JSON.stringify([hub, features.slice(), gates, metric, manager, rows]);
  if (key.length > 65536) return pureTS();
  return projectCountsViewsOrFallback(key, (raw: string): number | undefined => {
    const result = (JSON.parse(raw) as CountsReply).totals[metric];
    return Number.isSafeInteger(result) && result >= 0 ? result : undefined;
  }, (): number | undefined => {
    const local = pureTS();
    if (local === undefined || !badges.canSubmit || !Number.isSafeInteger(local)) return local;
    // Keep row IDs, cards, unrelated counts and other hubs off the worker. Check every returned row, not just the sum.
    const selected = rows.sort((a: Retained, b: Retained): number => a.manager < b.manager ? -1 : a.manager > b.manager ? 1 : 0);
    const expected: CountsReply = { kept: selected, totals: { [metric]: local } };
    const given: Record<string, Object> = { 'kept': selected };
    const event: Record<string, string> = { 'event': 'restarted', 'hub': hub };
    const request: Record<string, Object> = { 'given': given, 'when': event };
    badges.read(JSON.stringify(request), JSON.stringify(expected), key);
    return local;
  }, badges);
}
