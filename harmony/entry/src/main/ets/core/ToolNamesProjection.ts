import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';

// Keep the three reads independent. Only names cross the worker boundary, never tool arguments.
const humanize = new BackgroundProjection(8);
const server = new BackgroundProjection(8);
const label = new BackgroundProjection(8);

export function bindToolNamesCore(worker: ProjectionWorker | undefined): void {
  for (const cache of [humanize, server, label]) cache.bind(worker);
}

export function clearToolNamesCore(): void {
  for (const cache of [humanize, server, label]) cache.clear();
}

type NameCheck = 'humanize' | 'server_name' | 'mcp_label';

export function projectedToolName(check: NameCheck, name: string,
  pureTS: (name: string) => string | undefined): string | undefined {
  const cache = check === 'humanize' ? humanize : check === 'server_name' ? server : label;
  if (!cache.enabled || typeof name !== 'string' || name.length > 512) return pureTS(name);
  const request: Record<string, string> = { 'check': check, 'input': name };
  const input = JSON.stringify(request);
  const cached = cache.cached(input);
  if (!cached) {
    // Nested relays and Unicode word boundaries can disagree. JSON null means no MCP label,
    // whereas the empty native response is a failure and can never populate a slot.
    const local = pureTS(name);
    if (cache.canSubmit) cache.read(input, local === undefined ? 'null' : JSON.stringify(local));
    return local;
  }
  if (check === 'mcp_label' && cached === 'null') return undefined;
  try {
    const result = JSON.parse(cached) as string;
    if (typeof result === 'string') return result;
  } catch (_) {
    return pureTS(name);
  }
  return pureTS(name);
}
