// Load just the production readers. Neither the graph (network and UI) nor an
// imitation of Wire is needed for the host comparisons.
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function definitions(file, start, end) {
  const source = readFileSync(new URL(`../../entry/src/main/ets/models/${file}.ets`, import.meta.url), 'utf8');
  const first = source.indexOf(start);
  const last = source.indexOf(end, first);
  if (first < 0 || last <= first) throw new Error(`Missing ${file} reader`);
  return stripTypeScriptTypes(source.slice(first, last), { mode: 'transform' });
}

const projection = new URL('../../entry/src/main/ets/core/InboxSourcesProjection.ts', import.meta.url);
const source = `import { projectedInboxChoices, projectedInboxVisibility } from '${projection.href}';\n` +
  definitions('Wire', 'export class Wire {', 'export class ImageLimits') + '\n' +
  definitions('InboxSources', 'export class InboxSourceChoiceEntry', 'export class InboxSourcesFrame') +
  '\nexport { parseInboxSourceChoiceEntries, parseInboxStoredSourcesState };';
const readers = await import(`data:text/javascript;base64,${Buffer.from(source).toString('base64')}`);

export const { InboxSourceChoiceEntry, inboxStoredSourceVisibility, parseInboxSourceChoiceEntries } = readers;

export function harmonyInboxSources({ operation, input }) {
  switch (operation) {
    case 'presence':
      return readers.inboxStoredSourceVisibility(input.offers, readers.parseInboxStoredSourcesState(input));
    case 'options':
      return readers.parseInboxSourceChoiceEntries(input).map(entry => ({
        source: entry.source, source_label: entry.sourceLabel, name: entry.name, display_label: entry.displayLabel(),
      }));
    default: throw new Error('unknown source operation');
  }
}
