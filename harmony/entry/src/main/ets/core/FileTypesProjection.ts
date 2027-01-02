import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectFileTypesExtOrFallback, projectFileTypesOrFallback } from './CoreProjections.ts';
import type { RichFileKind } from './RichFileTypes.ts';

const extensions = new BackgroundProjection(8);
const heads = new BackgroundProjection<Uint8Array>();
const probeLength = 3 * 192;

export function bindFileTypesCore(ext: ProjectionWorker | undefined, bytes: ProjectionWorker<Uint8Array> | undefined): void {
  extensions.bind(ext);
  heads.bind(bytes);
}

export function clearFileTypesCore(): void {
  extensions.clear();
  heads.clear();
}

/** A script/stream suffix alone cannot select text. Only skip the rich extension checks if the
 * original reader chose the plain text/binary path for this exact name, MIME and text flag. */
export function projectedScriptPreview(name: string, mime: string | undefined, isText: boolean,
  extension: (name: string) => string, plain: (mime: string | undefined, isText: boolean) => RichFileKind,
  pureTS: (name: string, mime: string | undefined, isText: boolean) => RichFileKind): RichFileKind {
  if (!extensions.enabled || typeof name !== 'string' || !name || name.length > 512 ||
    typeof isText !== 'boolean' || (mime !== undefined && (typeof mime !== 'string' || mime.length > 256))) {
    return pureTS(name, mime, isText);
  }
  const key = JSON.stringify([name, mime, isText]);
  if (projectFileTypesExtOrFallback(key, (): boolean => false, extensions)) return plain(mime, isText);
  const local = pureTS(name, mime, isText);
  if (extensions.canSubmit && (local === 'text' || local === 'binary')) {
    const ext = '.' + extension(name);
    if ((ext === '.ts' || ext === '.mts' || ext === '.cts') && plain(mime, isText) === local) {
      const request: Record<string, string> = { 'ext': ext };
      extensions.read(JSON.stringify(request), 'true', key);
    }
  }
  return local;
}

/** The archive reader rejects any NUL, even beyond the probe. Unknown MIME is not evidence for
 * either answer. Only a complete, matching prefix decision can replace the first part of the scan. */
export function projectedBinaryHead(bytes: Uint8Array,
  containsZero: (bytes: Uint8Array, start: number, end: number) => boolean): boolean {
  if (!heads.enabled || bytes.byteLength === 0) return containsZero(bytes, 0, bytes.byteLength);
  const end = Math.min(bytes.byteLength, probeLength);
  // Own just the view's prefix. Task transfer must never detach the document or share its backing store.
  const head = new Uint8Array(bytes.subarray(0, end));
  const key = head.join(',');
  const mime = projectFileTypesOrFallback(head, (): string => '', heads, key);
  if (mime === 'video/mp2t') return true;
  if (mime !== 'text/typescript') {
    const binary = containsZero(head, 0, end);
    if (heads.canSubmit) heads.read(head, binary ? '"video/mp2t"' : '"text/typescript"', key);
    if (binary) return true;
  }
  return containsZero(bytes, end, bytes.byteLength);
}
