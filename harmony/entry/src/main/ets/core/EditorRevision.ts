/**
 * One clock per independently editable value. Capture a revision before an async
 * operation and consume only that revision on success, even after an A→B→A edit.
 * Owner and resource checks belong to the caller.
 */
export class EditorRevision {
  private version: number = 0;
  private modified: boolean = false;
  private stamp: string = '';

  identity(): string { return this.stamp; }
  capture(): number { return this.version; }
  current(ticket: number): boolean { return ticket === this.version; }
  edited(): boolean { return this.modified; }

  edit(stamp: string = ''): void {
    this.stamp = stamp;
    this.modified = true;
    this.version++;
  }

  reset(stamp: string = ''): void {
    this.stamp = stamp;
    this.modified = false;
    this.version++;
  }

  consume(ticket: number): boolean {
    if (!this.current(ticket)) return false;
    this.reset();
    return true;
  }
}
