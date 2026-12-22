// A local generation is independent of the Hub's optional writer watermark.
// Reusing a scope (A -> B -> A) must never resurrect an old request.
export interface ReconnectEpoch {
  readonly scope: string;
  readonly epoch: number;
}

export class ReconnectEpochFence {
  private owner: ReconnectEpoch = { scope: '', epoch: 0 };
  private writerEpoch: number = 0;
  private buffered: boolean = false;
  onInvalidateBuffer?: () => void;

  // A completed earlier read can outlive its HTTP request in a transcript's
  // prefetch slot. Invalidate that owner synchronously, before another merge.
  noteEarlierPage(): void { this.buffered = true; }

  private invalidateBuffer(): void {
    if (!this.buffered) return;
    this.buffered = false;
    this.onInvalidateBuffer?.();
  }

  capture(): ReconnectEpoch { return this.owner; }

  advance(scope: string = this.owner.scope): ReconnectEpoch {
    if (scope !== this.owner.scope) this.writerEpoch = 0;
    this.owner = { scope: scope, epoch: this.owner.epoch + 1 };
    this.invalidateBuffer();
    return this.owner;
  }

  current(ticket: ReconnectEpoch): boolean {
    return ticket.scope === this.owner.scope && ticket.epoch === this.owner.epoch;
  }

  // Check local ownership first: even a very large writer value from an old
  // callback must not poison the current scope. Missing never lowers the floor.
  accepts(ticket: ReconnectEpoch, writer?: Object): boolean {
    return this.current(ticket) && (writer === undefined ||
      (typeof writer === 'number' && Number.isSafeInteger(writer as number) && (writer as number) >= this.writerEpoch));
  }

  admit(ticket: ReconnectEpoch, writer?: Object): boolean {
    if (!this.accepts(ticket, writer)) return false;
    if (typeof writer === 'number' && (writer as number) > this.writerEpoch) {
      this.writerEpoch = writer as number;
      this.invalidateBuffer();
    }
    return true;
  }
}
