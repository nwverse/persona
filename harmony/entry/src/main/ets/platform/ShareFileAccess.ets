import { fileIo } from '@kit.CoreFileKit';
import { canonicalSharedMediaKey, isSafeSharedMediaUri, isSharedProviderUri, MAX_SHARE_EXT_MEDIA_URIS } from '../core/ShareExtensionFlow';

// Only app-created files use a local path. Never resolve a foreign bundle's URI
// against this process's sandbox, even if the path looks like our own cache.
export function sandboxShareSize(uri: string, bundle: string, roots: string[]): number {
  try {
    if (!canIUse('SystemCapability.FileManagement.File.FileIO') || !isSafeSharedMediaUri(uri)) return -1;
    const match = /^file:\/\/([^/]*)(\/data\/storage\/.+)$/.exec(uri);
    if (!match || (match[1] && match[1] !== bundle)) return -1;
    const path = decodeURIComponent(match[2]);
    const root = roots.find((dir: string): boolean => !!dir && path.startsWith(dir + '/'));
    if (!root) return -1;
    const parts = path.slice(root.length + 1).split('/');
    if (parts.length > 16 || parts.some((part: string): boolean => !part || part === '.' || part === '..')) return -1;
    let current = root;
    for (const part of parts) {
      const parent = fileIo.lstatSync(current);
      if (parent.isSymbolicLink() || !parent.isDirectory()) return -1;
      current += '/' + part;
    }
    const stat = fileIo.lstatSync(current);
    return stat.isFile() && !stat.isSymbolicLink() ? stat.size : -1;
  } catch (_) {
    return -1;
  }
}

export const MAX_SHARE_FILE_BYTES: number = 32 * 1024 * 1024;
export const MAX_SHARE_BATCH_BYTES: number = 64 * 1024 * 1024;

export function validHandoffFiles(uris: string[], bundle: string, roots: string[]): boolean {
  if (uris.length > MAX_SHARE_EXT_MEDIA_URIS) return false;
  const seen = new Set<string>();
  let total = 0;
  for (const uri of uris) {
    const provider = isSharedProviderUri(uri);
    const key = canonicalSharedMediaKey(uri).replace('file://' + bundle + '/', 'file:///');
    if (!key || seen.has(key)) return false;
    seen.add(key);
    // Provider grants are opaque. Never reopen them as paths in the receiving process.
    if (provider) continue;
    const size = sandboxShareSize(uri, bundle, roots);
    if (!Number.isSafeInteger(size) || size < 0 || size > MAX_SHARE_FILE_BYTES) return false;
    total += size;
    if (total > MAX_SHARE_BATCH_BYTES) return false;
  }
  return true;
}

// Check provider grants in the receiving extension while they are still live. Never
// trust the sender's declared size, and close the descriptor even on rejection.
export async function validProviderBatch(uris: string[]): Promise<boolean> {
  if (!uris.length) return true;
  try {
    if (!canIUse('SystemCapability.FileManagement.File.FileIO') || uris.length > MAX_SHARE_EXT_MEDIA_URIS) return false;
    let bytes = 0;
    for (const uri of uris) {
      if (!isSharedProviderUri(uri)) return false;
      const file = await fileIo.open(uri, fileIo.OpenMode.READ_ONLY | fileIo.OpenMode.NOFOLLOW);
      try {
        const stat = await fileIo.stat(file.fd);
        if (!stat.isFile() || !Number.isSafeInteger(stat.size) || stat.size < 0 || stat.size > MAX_SHARE_FILE_BYTES) return false;
        bytes += stat.size;
        if (bytes > MAX_SHARE_BATCH_BYTES) return false;
      } finally {
        await fileIo.close(file);
      }
    }
    return true;
  } catch (_) {
    return false;
  }
}
