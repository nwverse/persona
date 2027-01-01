import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectFileKindsOrFallback } from './CoreProjections.ts';
import type { RichFileKind } from './RichFileTypes.ts';

const files = new BackgroundProjection(8);

export function bindFileKindsCore(worker: ProjectionWorker | undefined): void {
  files.bind(worker);
}

export function clearFileKindsCore(): void {
  files.clear();
}

// An icon is not a preview policy. Admit an exact pair only after the local reader chose that
// preview for this particular name, MIME and text flag. E.g. a spreadsheet is not necessarily CSV.
function encoding(local: RichFileKind): string {
  switch (local) {
    case 'notebook': return '{"kind":"code","color":null}';
    case 'table': return '{"kind":"sheet","color":"green"}';
    case 'html': return '{"kind":"webPage","color":null}';
    case 'audio': return '{"kind":"audio","color":"pink"}';
    case 'image': return '{"kind":"image","color":"teal"}';
    default: return '';
  }
}

function decode(raw: string): RichFileKind | undefined {
  const kinds: RichFileKind[] = ['notebook', 'table', 'html', 'audio', 'image'];
  for (const kind of kinds) {
    if (raw === encoding(kind)) return kind;
  }
  return undefined;
}

interface PreviewKey {
  name: string;
  mime?: string;
  isText: boolean;
}

export function projectedFileKind(name: string, mime: string | undefined, isText: boolean,
  pureTS: (name: string, mime: string | undefined, isText: boolean) => RichFileKind): RichFileKind {
  if (!files.enabled || typeof name !== 'string' || !name || name.length > 512 || /[\ud800-\udfff]/u.test(name) ||
    typeof isText !== 'boolean' || (mime !== undefined && (typeof mime !== 'string' || mime.length > 256))) return pureTS(name, mime, isText);
  const snapshot: PreviewKey = { name, mime, isText };
  const key = JSON.stringify(snapshot);
  return projectFileKindsOrFallback(key, decode, (): RichFileKind => {
    const local = pureTS(name, mime, isText);
    const expected = encoding(local);
    if (expected && files.canSubmit) {
      const request: Record<string, string> = { 'name': name };
      files.read(JSON.stringify(request), expected, key);
    }
    return local;
  }, files);
}

export function canWarmFileKind(): boolean { return files.canSubmit; }
