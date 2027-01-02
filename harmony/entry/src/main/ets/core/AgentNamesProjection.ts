import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectAgentNamesOrFallback } from './CoreProjections.ts';
import { foldKnownDriverId } from './DriverDescriptor.ts';

const agents = new BackgroundProjection(16);

export function bindAgentNamesCore(worker: ProjectionWorker | undefined): void {
  agents.bind(worker);
}

export function clearAgentNamesCore(): void {
  agents.clear();
}

// Native session names are products, not IDs. Only these complete JSON strings have a shared
// meaning. Resolve them through the existing driver catalog, never by lowercasing a display name.
const products = new Map<string, string>();
for (const name of ['Claude Code', 'Codex', 'TRAE CLI', 'TRAE', 'opencode', 'pi', 'Oh My Pi', 'Gemini CLI', 'Cursor']) {
  const id = foldKnownDriverId(name);
  if (id) products.set(JSON.stringify(name), id);
}

function expectedName(raw: string, id: string): string {
  // Both the IDE and the CLI fold to one family on this client.
  if (raw.trim().toLowerCase() === 'trae' && products.get('"TRAE"') === id) return '"TRAE"';
  for (const [name, known] of products) {
    if (known === id) return name;
  }
  return '';
}

/** Only the static alias lookup is shared. The caller handles descriptors, blanks and unknown IDs. */
export function projectedKnownDriverId(raw: string): string {
  if (!agents.enabled || typeof raw !== 'string' || !raw || raw.length > 512 || /[\ud800-\udfff]/u.test(raw)) {
    return foldKnownDriverId(raw);
  }
  return projectAgentNamesOrFallback(raw, (result: string) => products.get(result), (): string => {
    const local = foldKnownDriverId(raw);
    if (local && agents.canSubmit) {
      const expected = expectedName(raw, local);
      const request: Record<string, string> = { 'kind': raw };
      if (expected) agents.read(JSON.stringify(request), expected, raw);
    }
    return local;
  }, agents);
}
