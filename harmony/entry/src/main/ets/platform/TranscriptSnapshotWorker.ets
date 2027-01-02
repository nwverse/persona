import { taskpool } from '@kit.ArkTS';
import type { TranscriptSnapshot } from '../core/Domain';
import { boundedTranscriptCache, packTranscriptCaches } from '../core/TranscriptCache';
import type { PackedTranscriptCache } from '../core/TranscriptCache';

@Concurrent
function packTranscript(snapshot: TranscriptSnapshot, includeTail: boolean): string | PackedTranscriptCache {
  return includeTail ? packTranscriptCaches(snapshot) : boundedTranscriptCache(snapshot);
}

/**
 * Offloads bounded transcript cache pruning and JSON serialization onto ArkTS `taskpool`,
 * with a safe synchronous fallback when `taskpool` is unavailable (e.g. Node host tests).
 */
export async function packTranscriptSnapshot(snapshot: TranscriptSnapshot, includeTail: boolean = false): Promise<string | PackedTranscriptCache> {
  try {
    const task = new taskpool.Task(packTranscript, snapshot, includeTail);
    return await taskpool.execute(task) as string | PackedTranscriptCache;
  } catch (_) {
    console.warn('transcript: packer unavailable; using bounded local cache');
    return boundedTranscriptCache(snapshot);
  }
}
