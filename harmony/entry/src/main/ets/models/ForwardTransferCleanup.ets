import type { LocalStore } from '../platform/LocalStore';
import { ChatDraft, ChatDraftStore, draftForwardRows } from './ChatDraftStore';
import { Wire } from './Wire';

/** A receipt is not a retryable send. Keep only the photo handles needed for orphan cleanup. */
export class ForwardTransferCleanup {
  // Any receipt landing or finishing while a draft read is suspended invalidates that read.
  static revision: number = 0;
  private static pending: Map<string, ForwardTransferCleanup> = new Map();
  private local: LocalStore;
  private target: string;
  private transfer: string;
  private key: string;
  private epoch: number;
  private media: string;
  private backoff: number = 1000;

  constructor(local: LocalStore, target: string, transfer: string, context: string) {
    this.local = local;
    this.target = target;
    this.transfer = transfer;
    this.key = ForwardTransferCleanup.prefix(target) + encodeURIComponent(transfer);
    this.epoch = local.revision(this.key);
    const photos: Record<string, Object>[] = [];
    for (const ref of draftForwardRows(context)) {
      if (Wire.text(ref, 'local_transfer') === transfer) photos.push(...Wire.rows(ref, 'local_images'));
    }
    const handle = Wire.payload(['kind', 'local_transfer', 'local_images'], ['forward', transfer, photos]);
    this.media = JSON.stringify(Wire.payload(['contexts'], [[handle]]));
  }

  private static prefix(target: string): string { return 'draftmedia:' + target + ':delivered:'; }
  valid(): boolean { return this.local.accepts(this.key, this.epoch); }

  async acknowledge(): Promise<void> {
    if (!this.valid()) return;
    ForwardTransferCleanup.revision++;
    ForwardTransferCleanup.pending.set(this.key, this);
    await this.repair();
  }

  private async repair(): Promise<void> {
    if (ForwardTransferCleanup.pending.get(this.key) !== this) return;
    try {
      if (this.valid()) {
        await this.local.put(this.key, this.media, this.epoch);
        const store = new ChatDraftStore(this.local);
        if (this.valid()) await store.removeForwardTransfer(this.target, this.transfer);
        // An edit may already have dropped the refs, but not their photo chunks.
        if (this.valid()) await store.discardForwardMedia(this.target, this.media, '');
        if (this.valid()) await this.local.remove(this.key, this.epoch, this.media);
      }
      if (ForwardTransferCleanup.pending.get(this.key) === this) {
        ForwardTransferCleanup.revision++;
        ForwardTransferCleanup.pending.delete(this.key);
      }
    } catch (_) {
      setTimeout((): void => { void this.repair(); }, this.backoff);
      this.backoff = Math.min(60000, this.backoff * 2);
    }
  }

  /** Repair orphan chunks on startup even if an edit already replaced the draft. */
  static async resume(local: LocalStore): Promise<void> {
    for (const key of await local.keys('draftmedia:')) {
      const separator = key.lastIndexOf(':delivered:');
      if (separator < 0 || key.slice(separator + ':delivered:'.length).includes(':') || ForwardTransferCleanup.pending.has(key)) continue;
      const epoch = local.revision(key), media = await local.get(key);
      if (!media || !local.accepts(key, epoch)) continue;
      const target = key.slice('draftmedia:'.length, separator), transfer = decodeURIComponent(key.slice(separator + ':delivered:'.length));
      void new ForwardTransferCleanup(local, target, transfer, media).acknowledge();
    }
  }

  /** Never publish a delivered selection, including while the retry is waiting on storage. */
  static async restore(local: LocalStore, target: string, draft: ChatDraft): Promise<void> {
    if (!draft.context.includes('"local_transfer"')) return;
    const prefix = ForwardTransferCleanup.prefix(target), epoch = local.revision(prefix);
    const refs = Wire.rows(Wire.parse(draft.context), 'contexts');
    const receipts = new Set<string>();
    for (const ref of refs) {
      const id = Wire.text(ref, 'local_transfer');
      if (!id || receipts.has(id)) continue;
      const key = prefix + encodeURIComponent(id);
      if (ForwardTransferCleanup.pending.get(key)?.valid()) receipts.add(id);
      else {
        const media = await local.get(key);
        if (!local.accepts(prefix, epoch)) throw new Error('scope_retired');
        if (!media) continue;
        receipts.add(id);
        if (!ForwardTransferCleanup.pending.has(key)) {
          void new ForwardTransferCleanup(local, target, id, media).acknowledge();
        }
      }
    }
    const suppressed = (id: string): boolean => receipts.has(id) || !!ForwardTransferCleanup.pending.get(prefix + encodeURIComponent(id))?.valid();
    const kept = refs.filter((ref: Record<string, Object>): boolean => !suppressed(Wire.text(ref, 'local_transfer')));
    if (kept.length === refs.length) return;
    draft.context = kept.length ? JSON.stringify(Wire.payload(['contexts'], [kept])) : '';
    if (suppressed(draft.revision)) draft.revision = draft.text || draft.context ? draft.revision + ':settled' : '';
  }
}
