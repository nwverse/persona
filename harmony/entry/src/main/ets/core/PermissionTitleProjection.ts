import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { PermissionTitleSpec } from './PermissionTitle.ts';

const title = new BackgroundProjection();

export function bindPermissionTitleCore(worker: ProjectionWorker | undefined): void {
  title.bind(worker);
}

export function clearPermissionTitleCore(): void {
  title.clear();
}

// Compare the entire spec, including the fallback interpolation. The local reader recognizes
// additional task paths, deletes and repeated slashes that the shared table leaves unnamed.
export function projectedPermissionTitle(tool: string, command: string,
  pureTS: (tool: string, command: string) => PermissionTitleSpec): PermissionTitleSpec {
  if (!title.enabled || typeof tool !== 'string' || typeof command !== 'string' ||
    tool.length > 512 || command.length > 4096) return pureTS(tool, command);
  const request: Record<string, string> = { 'tool_name': tool, 'command': command };
  const input = JSON.stringify(request);
  const cached = title.cached(input);
  if (!cached) {
    const local = pureTS(tool, command);
    if (title.canSubmit) title.read(input, JSON.stringify(local));
    return local;
  }
  // Parse a fresh object on each hit. A caller can change its own spec without changing the cache.
  try {
    const spec = JSON.parse(cached) as PermissionTitleSpec;
    if (typeof spec.key === 'string') return spec;
  } catch (_) {
    return pureTS(tool, command);
  }
  return pureTS(tool, command);
}
