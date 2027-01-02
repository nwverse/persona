import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';

// One bounded slot per operation: drawing a compact label must not evict the corresponding attribution.
const display = new BackgroundProjection();
const compact = new BackgroundProjection();
const same = new BackgroundProjection();
const maxReference = 512;

export function bindModelNamesCore(worker: ProjectionWorker | undefined): void {
  for (const cache of [display, compact, same]) cache.bind(worker);
}

export function clearModelNamesCore(): void {
  for (const cache of [display, compact, same]) cache.clear();
}

interface Display {
  name: string;
  context: string;
}

// Rust and TS differ on some route suffixes, Unicode and malformed labels. Admit only an exact encoding
// of the independent cold answer. The expected result stays local, never in the worker's input.
export function projectedDisplay(id: string, name: (id: string) => string, context: (id: string) => string): Display | undefined {
  if (!display.enabled || id.length > maxReference) return undefined;
  const request: Record<string, string> = { 'operation': 'display', 'id': id };
  const input = JSON.stringify(request);
  const cached = display.cached(input);
  if (!cached) {
    const local: Display = { name: name(id), context: context(id) };
    display.read(input, JSON.stringify(local));
    return local;
  }
  try {
    const result = JSON.parse(cached) as Display;
    if (typeof result.name === 'string' && typeof result.context === 'string') return result;
  } catch (_) {
    return undefined;
  }
  return undefined;
}

export function projectedCompact(id: string, pureTS: (id: string) => string): string {
  if (!compact.enabled || id.length > maxReference) return pureTS(id);
  const request: Record<string, string> = { 'operation': 'compact', 'input': id };
  const input = JSON.stringify(request);
  const cached = compact.cached(input);
  if (!cached) {
    const local = pureTS(id);
    compact.read(input, JSON.stringify(local));
    return local;
  }
  try {
    const result = JSON.parse(cached) as string;
    if (typeof result === 'string') return result;
  } catch (_) {
    return pureTS(id);
  }
  return pureTS(id);
}

export function projectedSame(picked: string, answered: string, pureTS: (a: string, b: string) => boolean): boolean {
  if (!same.enabled || picked.length > maxReference || answered.length > maxReference) return pureTS(picked, answered);
  const request: Record<string, string> = { 'operation': 'same', 'picked': picked, 'answered': answered };
  const input = JSON.stringify(request);
  const cached = same.cached(input);
  if (!cached) {
    const local = pureTS(picked, answered);
    same.read(input, JSON.stringify(local));
    return local;
  }
  if (cached === 'true') return true;
  if (cached === 'false') return false;
  return pureTS(picked, answered);
}
