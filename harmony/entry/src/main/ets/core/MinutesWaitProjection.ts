import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectMinutesWaitOrFallback } from './CoreProjections.ts';
import type { MinutesWaitResult } from './MinutesWait.ts';

const lines = new BackgroundProjection(8);

export function bindMinutesWaitCore(worker: ProjectionWorker | undefined): void { lines.bind(worker); }
export function clearMinutesWaitCore(): void { lines.clear(); }

interface WaitLine {
  line: string;
  done_minutes?: number;
  total_minutes?: number;
}

function encode(result: MinutesWaitResult): string {
  const expected: WaitLine = { line: result.line, done_minutes: result.doneMinutes, total_minutes: result.totalMinutes };
  return JSON.stringify(expected);
}

function decode(raw: string): MinutesWaitResult | undefined {
  const value = JSON.parse(raw) as WaitLine;
  const line = value.line;
  if (line !== 'checking' && line !== 'writing' && line !== 'none') return undefined;
  const done = value.done_minutes;
  const total = value.total_minutes;
  if (done === undefined && total === undefined) return { line };
  if (line !== 'checking' || done === undefined || total === undefined || !Number.isSafeInteger(done) ||
    !Number.isSafeInteger(total) || total < 1 || done < 0 || done > total) return undefined;
  return { line, doneMinutes: done, totalMinutes: total };
}

// This is a published transcription, not a hub pass. Never infer a start from an end time or send the transcript.
export function projectedMinutesWait(transcription: Record<string, Object> | null | undefined, state: string,
  shown: boolean, pureTS: () => MinutesWaitResult): MinutesWaitResult {
  if (!lines.enabled || typeof state !== 'string' || state.length > 128 || typeof shown !== 'boolean') return pureTS();
  const request: Record<string, Object> = { 'minutes_state': state, 'has_minutes': shown };
  if (transcription !== null && transcription !== undefined) {
    if (typeof transcription !== 'object' || Array.isArray(transcription)) return pureTS();
    const hints: Record<string, Object> = {};
    for (const key of ['mode', 'state', 'final_done', 'end']) {
      const value = transcription[key];
      if (value === undefined) continue;
      if (typeof value === 'string' ? value.length > 128 :
        typeof value !== 'number' || !Number.isFinite(value) || Object.is(value, -0)) return pureTS();
      hints[key] = value;
    }
    request['transcription'] = hints;
  }
  const input = JSON.stringify(request);
  return projectMinutesWaitOrFallback(input, decode, (): MinutesWaitResult => {
    const local = pureTS();
    if (lines.canSubmit) lines.read(input, encode(local));
    return local;
  }, lines);
}
