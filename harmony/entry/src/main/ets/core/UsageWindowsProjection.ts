import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectUsageWindowsOrFallback } from './CoreProjections.ts';
import type { ResourcesQuotaAccountInput } from './ResourcesCore.ts';

const usage = new BackgroundProjection();

export function bindUsageWindowsCore(worker: ProjectionWorker | undefined): void {
  usage.bind(worker);
}

export function clearUsageWindowsCore(): void {
  usage.clear();
}

export interface UsageRow {
  id: string;
  stale: boolean;
  windows: number[];
}

interface Visibility {
  visible: string[];
  rows: UsageRow[];
}

function encoding(rows: UsageRow[]): string {
  const visible = rows.filter((row: UsageRow) => row.windows.length > 0).map((row: UsageRow) => row.id);
  const expected: Visibility = { visible, rows };
  return JSON.stringify(expected);
}

function decode(raw: string, accounts: readonly ResourcesQuotaAccountInput[]): UsageRow[] | undefined {
  const rows = (JSON.parse(raw) as Visibility).rows;
  if (!Array.isArray(rows) || rows.length !== accounts.length) return undefined;
  for (let i = 0; i < rows.length; i++) {
    const row = rows[i];
    if (row.id !== String(i) || Object.keys(row).length !== 3 || typeof row.stale !== 'boolean' || !Array.isArray(row.windows)) return undefined;
    let previous = -1;
    for (const index of row.windows) {
      if (!Number.isInteger(index) || index <= previous || index >= accounts[i].windows.length) return undefined;
      previous = index;
    }
  }
  return raw === encoding(rows) ? rows : undefined;
}

function timestamp(ms: number): boolean {
  return Number.isSafeInteger(ms) && ms >= 0 && ms <= 253402300799999;
}

function representable(ms: number | null): boolean {
  return ms === null || timestamp(ms);
}

// The cache contains only times, flags and ordinal IDs. Even identical snapshots in two accounts
// must use the current window objects for percentages, models, names and tie breaking.
function snapshot(accounts: readonly ResourcesQuotaAccountInput[], now: number): string {
  if (accounts.length === 0 || accounts.length > 128 || !timestamp(now)) return '';
  const rows: Record<string, Object>[] = [];
  let remaining = 128;
  for (const account of accounts) {
    remaining -= account.windows.length;
    if (remaining < 0 || !representable(account.sampledAtMs) || !representable(account.staleAtMs) ||
      typeof account.stale !== 'boolean' || (account.hideStaleWindows !== undefined && typeof account.hideStaleWindows !== 'boolean')) return '';
    const windows: Record<string, string>[] = [];
    for (const window of account.windows) {
      if (!representable(window.resetsAtMs)) return '';
      const item: Record<string, string> = {};
      if (window.resetsAtMs !== null) item['resets_at'] = new Date(window.resetsAtMs).toISOString();
      windows.push(item);
    }
    const row: Record<string, Object> = { 'id': String(rows.length), 'stale': account.stale,
      'hide_stale_windows': account.hideStaleWindows === true, 'windows': windows };
    if (account.sampledAtMs !== null) row['sampled_at'] = new Date(account.sampledAtMs).toISOString();
    if (account.staleAtMs !== null) row['stale_at'] = new Date(account.staleAtMs).toISOString();
    rows.push(row);
  }
  const request: Record<string, Object> = { 'now': new Date(now).toISOString(), 'accounts': rows };
  return JSON.stringify(request);
}

export function projectedUsageWindows(accounts: readonly ResourcesQuotaAccountInput[], now: number,
  pureTS: () => UsageRow[]): UsageRow[] {
  if (!usage.enabled) return pureTS();
  const input = snapshot(accounts, now);
  if (!input) return pureTS();
  return projectUsageWindowsOrFallback(input, (raw: string) => decode(raw, accounts), (): UsageRow[] => {
    const rows = pureTS();
    if (usage.canSubmit) usage.read(input, encoding(rows));
    return rows;
  }, usage);
}
