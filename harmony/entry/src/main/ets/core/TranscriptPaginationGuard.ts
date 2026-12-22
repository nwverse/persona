import { AutoEarlierFillBudget, MAX_AUTO_EARLIER_FILLS } from './ConversationReading.ts';

export { MAX_AUTO_EARLIER_FILLS };

// A page belongs to a single history and gesture. A late completion must not
// spend a new gesture's budget or mark the replacement history as stalled.
export interface EarlierPage {
  readonly before: number;
  readonly manual: boolean;
}

export class TranscriptPaginationGuard {
  private readonly budget = new AutoEarlierFillBudget();
  private key: string = '';
  private pending?: EarlierPage;
  private stalledAt?: number;

  reset(): void {
    this.pending = undefined;
    this.stalledAt = undefined;
    this.budget.reset();
  }

  // Viewport callbacks may check the cap repeatedly. Charge only on dispatch.
  allowAutoFill(): boolean { return this.budget.usedFills < MAX_AUTO_EARLIER_FILLS; }

  observeUserScroll(offset: number): void {
    if (Number.isFinite(offset) && offset < 0) this.reset();
  }

  begin(key: string, before: number, manual: boolean = false): EarlierPage | undefined {
    if (key !== this.key) {
      this.reset();
      this.key = key;
    }
    if (this.pending || !Number.isSafeInteger(before) || before <= 0) return undefined;
    if (manual) this.reset();
    else if (this.stalledAt === before || !this.budget.allowAutoFill()) return undefined;
    const page: EarlierPage = { before: before, manual: manual };
    this.pending = page;
    return page;
  }

  cancel(page: EarlierPage): void {
    if (this.pending === page) this.pending = undefined;
  }

  finish(page: EarlierPage, next: number, addedOlder: boolean, hasMore: boolean): boolean {
    if (this.pending !== page) return false;
    this.pending = undefined;
    // Explicit navigation may cross folded pages, but never a repeating cursor.
    const moved = Number.isSafeInteger(next) && next > 0 && next < page.before;
    const stalled = hasMore && (!moved || (!page.manual && !addedOlder));
    this.stalledAt = stalled ? next : undefined;
    return !stalled;
  }
}
