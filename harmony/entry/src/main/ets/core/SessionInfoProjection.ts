import { BackgroundProjection, projectionText } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectSessionInfoOrFallback } from './CoreProjections.ts';

const details = new BackgroundProjection(8);

export function bindSessionInfoCore(worker: ProjectionWorker | undefined): void { details.bind(worker); }
export function clearSessionInfoCore(): void { details.clear(); }

function keyPart(value: Object | undefined): value is string {
  return projectionText(value, 512) && !!value.trim() && !value.includes('\u0085');
}

// A list row is not an /info response. Only the identity and tombstone decision on an archived
// Agent is shared. Never supply synthetic permissions or interpret a list miss as an HTTP error.
function archiveFields(row: Record<string, Object>): Record<string, Object> | undefined {
  if (Object.getOwnPropertyDescriptor(row, 'archived')?.value !== true ||
    Object.getPrototypeOf(row) !== Object.prototype) return undefined;
  const body: Record<string, Object> = {};
  // Keep sorted wire order for the Rust object echo; omit unrelated metadata, titles and capabilities.
  for (const name of ['archived', 'assistant', 'deleted', 'machine_id', 'session_id', 'status']) {
    const field = Object.getOwnPropertyDescriptor(row, name);
    if (!field && !(name in row)) continue;
    if (!field || field.get || field.set || field.value === undefined) return undefined;
    body[name] = field.value;
  }
  if (body['archived'] !== true || (body['assistant'] !== undefined && body['assistant'] !== false) ||
    (body['deleted'] !== undefined && typeof body['deleted'] !== 'boolean') ||
    (body['status'] !== undefined && (!projectionText(body['status'], 64) || body['status'] === 'deleted')) ||
    !keyPart(body['machine_id']) || !keyPart(body['session_id'])) return undefined;
  return body;
}

export function projectedArchiveMatch(machine: string, session: string, row: Record<string, Object>,
  pureTS: () => boolean): boolean {
  if (!details.enabled || !keyPart(machine) || machine.includes('/') || !keyPart(session)) return pureTS();
  let body: Record<string, Object> | undefined;
  try { body = archiveFields(row); } catch (_) { return pureTS(); }
  if (!body) return pureTS();
  const target: Record<string, string> = { 'machine_id': machine, 'session_id': session };
  const encoded = JSON.stringify(body);
  const input = `{"operation":"detail","input":{"target":${JSON.stringify(target)},"lookup":false,"body":${encoded}}}`;
  return projectSessionInfoOrFallback(input, (raw: string): boolean => {
    const result = JSON.parse(raw) as Record<string, Object>;
    return result['outcome'] === 'found_archived';
  }, (): boolean => {
    const match = pureTS();
    if (details.canSubmit) {
      // Identity takes precedence even on a tombstone for another chat.
      const deleted = body['deleted'] === true && body['machine_id'] === machine && body['session_id'] === session;
      const absent = deleted ? '{"outcome":"deleted"}' : '{"outcome":"non_detail"}';
      details.read(input, match ? `{"outcome":"found_archived","row":${encoded}}` : absent);
    }
    return match;
  }, details);
}
