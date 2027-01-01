/** A synchronous reader never waits for NAPI. Only a repeat of the exact snapshot can consume a
 * completed result. A miss immediately uses its existing TS path; no callback publishes UI state. */
export type ProjectionWorker = (input: string) => Promise<string>;

export class BackgroundProjection {
  private worker: ProjectionWorker | undefined;
  private generation: number = 0;
  private busy: boolean = false;
  private input: string = '';
  private output: string = '';

  bind(worker: ProjectionWorker | undefined): void {
    this.clear();
    this.worker = worker;
  }

  clear(): void {
    this.generation++;
    this.input = '';
    this.output = '';
    this.busy = false;
  }

  get enabled(): boolean { return this.worker !== undefined; }

  cached(input: string): string {
    return this.input === input ? this.output : '';
  }

  // When the client and native counting rules differ, admit only an exact rendering of the cold result.
  read(input: string, expected?: string): string {
    const worker = this.worker;
    if (!worker || !input || input.length > 65536) return '';
    if (this.input === input) return this.output;
    // Do not queue lists behind a slow worker. A newer read can retry when this call finishes.
    if (!this.busy) {
      this.busy = true;
      void this.run(worker, input, this.generation, expected);
    }
    return '';
  }

  private async run(worker: ProjectionWorker, input: string, generation: number, expected?: string): Promise<void> {
    try {
      const output = await worker(input);
      if (generation !== this.generation || typeof output !== 'string' || !output || output.length > 65536 ||
        (expected !== undefined && output !== expected)) return;
      this.input = input;
      this.output = output;
    } catch (_) {
      // A refused task or absent symbol is not an empty projection. Leave the previous entry intact.
      return;
    } finally {
      if (generation === this.generation) this.busy = false;
    }
  }
}
