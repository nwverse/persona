import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectNavigationOrFallback } from './CoreProjections.ts';

const navigation = new BackgroundProjection();

export function bindNavigationCore(worker: ProjectionWorker | undefined): void {
  navigation.bind(worker);
}

export function clearNavigationCore(): void {
  navigation.clear();
}

interface VisiblePages {
  shown: string[];
  more: string[];
  visible_keys: string[];
  sections: Section[];
}

interface Section {
  id: string;
  pages: string[];
}

// No placement preferences cross this boundary. The full reply must therefore have just an
// empty default section, with the visible catalog in page order under More.
function encoding(keys: string[]): string {
  const result: VisiblePages = { shown: [], more: keys, visible_keys: keys, sections: [{ id: '', pages: [] }] };
  return JSON.stringify(result);
}

function decode(raw: string): string[] | undefined {
  const keys = (JSON.parse(raw) as VisiblePages).visible_keys;
  if (!Array.isArray(keys) || !keys.every((key: string) => typeof key === 'string') || raw !== encoding(keys)) return undefined;
  return keys;
}

/** Only share ordering and the effective v1/v2 masks. Resolve actual spaces and explicit hides afresh. */
export function projectedVisiblePages(catalog: string[], order: string[], enabled: Set<string>, omitted: Set<string>,
  pureTS: () => string[]): string[] {
  if (!navigation.enabled || !catalog.length || catalog.length > 128 || order.length > 128 ||
    enabled.size > 128 || omitted.size > 128) return pureTS();
  const optIn = Array.from(enabled);
  const mask = Array.from(omitted);
  let remaining = 8192;
  for (const list of [catalog, order, optIn, mask]) {
    for (const key of list) {
      remaining -= key.length;
      if (key.length > 512 || remaining < 0 || /[\ud800-\udfff]/u.test(key)) return pureTS();
    }
  }
  const entries = catalog.map((k: string): Record<string, string> => ({ 'k': k }));
  const pages: Record<string, string[]> = { 'order': order };
  const record: Record<string, Object> = { 'pages': pages, 'sidebar_enabled': optIn, 'sidebar_omitted': mask };
  const request: Record<string, Object> = { 'catalog': entries, 'record': record };
  const input = JSON.stringify(request);
  return projectNavigationOrFallback(input, decode, (): string[] => {
    const keys = pureTS();
    if (navigation.canSubmit) navigation.read(input, encoding(keys));
    return keys;
  }, navigation);
}
