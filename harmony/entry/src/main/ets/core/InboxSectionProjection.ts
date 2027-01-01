import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';

const sectionBar = new BackgroundProjection();

export function bindInboxCore(worker: ProjectionWorker | undefined): void {
  sectionBar.bind(worker);
}

export function clearInboxCore(): void {
  sectionBar.clear();
}

export interface InboxSectionPlan {
  choices: string[];
  shown: string[];
}

/** Only section membership matters here. Keep the caller's source, folder, search, noise window,
 * deduplication, pending requests and ordering. No row text or identity goes into the shared cache. */
export function coreInboxSections(tiers: readonly string[], counts: readonly number[], chosen: string,
  days: boolean): InboxSectionPlan | undefined {
  if (!sectionBar.enabled || tiers.length !== 5 || counts.length !== tiers.length ||
    (chosen !== 'all' && !tiers.includes(chosen)) || counts.some(count => !Number.isSafeInteger(count) || count < 0) ||
    counts.reduce((total, count) => total + count, 0) > 128) return undefined;
  const items: Record<string, Object>[] = [];
  for (let i = 0; i < tiers.length; i++) {
    for (let n = 0; n < counts[i]; n++) {
      const item: Record<string, Object> = { 'id': String(items.length), 'status': tiers[i], 'kind': '',
        'title': '', 'preview': '', 'account': '' };
      if (tiers[i] === 'done') item['done_at'] = '2000-01-01T00:00:00Z';
      items.push(item);
    }
  }
  const mutes: Record<string, Object> = { 'sessions': new Array<string>(), 'spaces': new Array<string>(), 'allowed': new Array<string>() };
  const settings: Record<string, Object> = { 'chosen': chosen, 'query': '', 'source': '', 'kind': '' };
  const input: Record<string, Object> = { 'items': items, 'settings': settings, 'done_days_total': days ? 1 : 0,
    'interactions': new Array<Object>(), 'sessions': new Array<Object>(), 'mutes': mutes };
  const request: Record<string, Object> = { 'operation': 'inbox_bar', 'input': input };
  const raw = sectionBar.read(JSON.stringify(request));
  if (!raw) return undefined;
  try {
    const result = JSON.parse(raw) as Record<string, Object>;
    const bar = result['bar'] as Record<string, Object>[];
    const shown = result['shown_sections'] as string[];
    if (!Array.isArray(bar) || !Array.isArray(shown) || bar.length < 2 || bar.length > tiers.length + 1 ||
      shown.length > tiers.length || bar[bar.length - 1]['id'] !== 'all') return undefined;
    const choices: string[] = [];
    let visible = 0;
    for (let i = 0; i < tiers.length; i++) {
      const key = tiers[i];
      const loaded = counts[i] > 0;
      const present = loaded || (key === 'done' && days);
      if (key === 'action' || chosen === key || present) {
        const entry = bar[choices.length];
        if (entry['id'] !== key || entry['count'] !== (key === 'done' ? null : counts[i])) return undefined;
        choices.push(entry['id'] as string);
      }
      if ((chosen === 'all' && loaded) || (chosen === key && present)) {
        if (shown[visible++] !== key) return undefined;
      }
    }
    if (bar.length !== choices.length + 1 || shown.length !== visible) return undefined;
    choices.push('all');
    return { choices: choices, shown: shown };
  } catch (_) {
    return undefined;
  }
}
