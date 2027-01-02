import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectInboxSourcesOrFallback } from './CoreProjections.ts';

const presence = new BackgroundProjection(8);
const choices = new BackgroundProjection();

export function bindInboxSourcesCore(worker: ProjectionWorker | undefined): void {
  presence.bind(worker);
  choices.bind(worker);
}

export function clearInboxSourcesCore(): void {
  presence.clear();
  choices.clear();
}

export interface InboxPresenceFlags { lark: boolean; mail: boolean; }

export function projectedInboxVisibility(offers: InboxPresenceFlags, known: boolean, retained: InboxPresenceFlags,
  pureTS: () => InboxPresenceFlags): InboxPresenceFlags {
  if (!presence.enabled || typeof known !== 'boolean' || typeof offers.lark !== 'boolean' || typeof offers.mail !== 'boolean' ||
    typeof retained.lark !== 'boolean' || typeof retained.mail !== 'boolean') return pureTS();
  const live: InboxPresenceFlags = { lark: offers.lark, mail: offers.mail };
  const stored: InboxPresenceFlags = { lark: retained.lark, mail: retained.mail };
  const input: Record<string, Object> = { 'offers': live };
  if (known) input['stored_sources'] = stored;
  const request: Record<string, Object> = { 'operation': 'presence', 'input': input };
  const key = JSON.stringify([live, known, stored]);
  return projectInboxSourcesOrFallback(key, (raw: string): InboxPresenceFlags | undefined => {
    const result = JSON.parse(raw) as InboxPresenceFlags;
    return typeof result.lark === 'boolean' && typeof result.mail === 'boolean' ? result : undefined;
  }, (): InboxPresenceFlags => {
    const local = pureTS();
    if (presence.canSubmit) presence.read(JSON.stringify(request), JSON.stringify(local), key);
    return local;
  }, presence);
}

export interface ProjectedSourceChoice {
  source: string;
  sourceLabel: string;
  name: string;
  displayLabel(): string;
}

interface ChoiceReply {
  source: string;
  source_label: string;
  name: string;
  display_label: string;
}

// Only the three strings that Wire.text reads enter the request. Keep their original whitespace and order.
function choiceInput(rows: Record<string, Object>[]): string {
  if (rows.length > 128) return '';
  let remaining = 32768;
  const entries: Record<string, string>[] = [];
  for (const row of rows) {
    const entry: Record<string, string> = {};
    for (const field of ['source', 'source_label', 'name']) {
      const value = row[field];
      if (value === undefined) continue;
      if (typeof value !== 'string' || value.length > 4096 || /[\ud800-\udfff]/u.test(value)) return '';
      remaining -= value.length;
      if (remaining < 0) return '';
      entry[field] = value;
    }
    entries.push(entry);
  }
  const input: Record<string, Object> = { 'source_options': entries };
  const request: Record<string, Object> = { 'operation': 'options', 'input': input };
  return JSON.stringify(request);
}

// Do not keep mutable model instances. Reconstruct fresh entries, including their key, matching and display methods.
export function projectedInboxChoices<T extends ProjectedSourceChoice>(rows: Record<string, Object>[],
  make: (source: string, label: string, name: string) => T, pureTS: () => T[]): T[] {
  if (!choices.enabled) return pureTS();
  const input = choiceInput(rows);
  if (!input || input.length > 65536) return pureTS();
  return projectInboxSourcesOrFallback(input, (raw: string): T[] | undefined => {
    const reply = JSON.parse(raw) as ChoiceReply[];
    if (!Array.isArray(reply) || reply.length > rows.length) return undefined;
    const entries: T[] = [];
    for (const row of reply) {
      if (typeof row.source !== 'string' || !row.source || typeof row.source_label !== 'string' || typeof row.name !== 'string') return undefined;
      const entry = make(row.source, row.source_label, row.name);
      if (entry.displayLabel() !== row.display_label) return undefined;
      entries.push(entry);
    }
    return entries;
  }, (): T[] => {
    const local = pureTS();
    if (choices.canSubmit) {
      const expected = local.map((e: T): ChoiceReply => ({ source: e.source, source_label: e.sourceLabel,
        name: e.name, display_label: e.displayLabel() }));
      choices.read(input, JSON.stringify(expected));
    }
    return local;
  }, choices);
}
