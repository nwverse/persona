/** A synchronous reader never waits for NAPI. Only a repeat of the exact snapshot can consume a
 * completed result. A miss immediately uses its existing TS path; no callback publishes UI state. */
export type ProjectionWorker<I = string> = (input: I) => Promise<string>;

// JSON.stringify escapes a lone surrogate, but it is not a valid Rust string.
export function projectionText(value: unknown, limit: number): value is string {
  return typeof value === 'string' && value.length <= limit && !/[\uD800-\uDFFF]/u.test(value);
}

// Keep the original instant, including fractional precision. Date.parse alone normalizes Feb 30.
export function projectionTimestamp(value: unknown): value is string {
  if (typeof value !== 'string' || value.length > 35 ||
    !/^\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(value)) return false;
  const day = value.slice(0, 10);
  const ms = Date.parse(day + 'T00:00:00Z');
  return Number.isFinite(ms) && new Date(ms).toISOString().slice(0, 10) === day;
}

export class BackgroundProjection<I extends string | Uint8Array = string> {
  private worker: ProjectionWorker<I> | undefined;
  private generation: number = 0;
  private busy: boolean = false;
  private readonly answers: Map<string, string> = new Map<string, string>();
  private readonly capacity: number;

  // Large snapshots keep one answer. Short scalar readers may retain a small working set,
  // without growing the number of tasks in flight or queuing a list behind a slow worker.
  constructor(capacity: number = 1) {
    this.capacity = Number.isSafeInteger(capacity) && capacity > 0 && capacity <= 32 ? capacity : 1;
  }

  bind(worker: ProjectionWorker<I> | undefined): void {
    this.clear();
    this.worker = worker;
  }

  clear(): void {
    this.generation++;
    this.answers.clear();
    this.busy = false;
  }

  get enabled(): boolean { return this.worker !== undefined; }
  get canSubmit(): boolean { return this.enabled && !this.busy; }

  cached(input: string): string {
    return this.answers.get(input) ?? '';
  }

  // When the client and native counting rules differ, admit only an exact rendering of the cold result.
  // A reader can depend on more than the native request (e.g. local MIME overrides). Keep that
  // complete key here. A byte probe always needs an explicit, lossless key for the owned prefix.
  read(input: I, expected?: string, key: string = typeof input === 'string' ? input : ''): string {
    const worker = this.worker;
    if (!worker || !input || input.length > 65536 || !key || key.length > 65536) return '';
    const hit = this.cached(key);
    if (hit) return hit;
    // Do not queue lists behind a slow worker. A newer read can retry when this call finishes.
    if (!this.busy) {
      this.busy = true;
      void this.run(worker, input, key, this.generation, expected);
    }
    return '';
  }

  private async run(worker: ProjectionWorker<I>, input: I, key: string, generation: number, expected?: string): Promise<void> {
    try {
      const output = await worker(input);
      if (generation !== this.generation || typeof output !== 'string' || !output || output.length > 65536 ||
        (expected !== undefined && output !== expected)) return;
      if (this.answers.size >= this.capacity) {
        const oldest = this.answers.keys().next();
        if (!oldest.done) this.answers.delete(oldest.value);
      }
      this.answers.set(key, output);
    } catch (_) {
      // A refused task or absent symbol is not an empty projection. Leave the previous entry intact.
      return;
    } finally {
      if (generation === this.generation) this.busy = false;
    }
  }
}
