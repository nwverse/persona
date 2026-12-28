import type { UIContext } from '@kit.ArkUI';
import type { TranscriptItem } from '../core/Domain';
import {
  buildRewindPointMark,
  containingRewindTurn,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
} from '../core/RewindPoints';
import type {
  RewindAnyPointOptions,
  RewindPointChatSnapshot,
  RewindPointEligibility,
  RewindPointFailureKey,
  RewindPointPreview,
  RewindTurn,
  RewindTurnSource,
} from '../core/RewindPoints';
import { parseTimeMs } from '../core/TimeRule';
import { tr } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { ClientModel } from './ClientModel';
import { SessionRevision } from './SessionRevision';
import { ResourceRow } from './Wire';

export interface RewindPointPageResult {
  readonly items: readonly TranscriptItem[];
  readonly hasMore: boolean;
  readonly history: string;
}

export interface RewindPointPreviewResult {
  readonly preview?: RewindPointPreview;
  readonly errorKey?: string;
  readonly failureKey?: RewindPointFailureKey | '';
}

export interface RewindPointExecuteResult {
  readonly done: boolean;
  readonly prompt?: string;
  readonly errorKey?: string;
  readonly failureKey?: RewindPointFailureKey | '';
}

export interface RewindPointHub {
  readonly chat: () => RewindPointChatSnapshot;
  readonly evaluate: (itemId: string, item?: TranscriptItem) => RewindPointEligibility;
  readonly page: (beforeSeq: number | undefined) => Promise<RewindPointPageResult | undefined>;
  readonly pageError: () => string;
  readonly item: (itemId: string) => Promise<TranscriptItem | undefined>;
  readonly preview: (targetItemId: string) => Promise<RewindPointPreviewResult>;
  readonly rewind: (targetItemId: string, opts: RewindAnyPointOptions) => Promise<RewindPointExecuteResult>;
  readonly compose: (words: string) => void;
}

export interface RewindPointCut {
  readonly source: RewindTurnSource | undefined;
  readonly reply: boolean;
  readonly words: string;
  readonly atMs: number;
  readonly turn: RewindTurn | undefined;
}

export interface RewindPointRow {
  readonly id: string;
  readonly turn: RewindTurn;
  readonly point: RewindPointEligibility;
  readonly branch: string | undefined;
  readonly blockedKey: string;
}

export function parseItemTimestampMs(item: TranscriptItem): number {
  const raw = (item as Object as Record<string, Object>)['ts'];
  if (typeof raw === 'number' || typeof raw === 'string') {
    const ms = parseTimeMs(raw);
    return Number.isFinite(ms) ? ms : 0;
  }
  return 0;
}

function readPromptDisplayWords(raw: string): string {
  return raw.trim();
}

@ObservedV2
export class RewindPointModel {
  @Trace point: string | null = null;
  @Trace preview: RewindPointPreview | undefined = undefined;
  @Trace cut: RewindPointCut | undefined = undefined;
  @Trace checkError: string = '';
  @Trace failure: string = '';
  @Trace failureKey: RewindPointFailureKey | '' = '';
  @Trace running: boolean = false;
  @Trace done: boolean = false;
  @Trace attempt: number = 0;
  @Trace rows: RewindPointRow[] = [];
  @Trace more: boolean = true;
  @Trace loading: boolean = true;
  @Trace pages: number = 0;
  @Trace listError: string = '';
  @Trace markVersion: number = 0;

  private readonly hub: RewindPointHub;
  private chosenMark: string = '';
  private checkedKey: string = '';
  private history: string = '';
  private heldMark: string = '';
  private items: TranscriptItem[] = [];
  private beforeSeq: number | undefined = undefined;
  private listHistory: string = '';
  private reads: number = 0;
  private checkSeq: number = 0;

  constructor(start: string, hub: RewindPointHub) {
    this.hub = hub;
    this.point = start;
    this.chosenMark = this.currentMark();
  }

  currentMark(): string {
    if (this.running || this.done) return this.heldMark;
    const chat = this.hub.chat();
    return buildRewindPointMark(chat.history, chat.running, chat.queuedCount, chat.items);
  }

  /** Called when the host chat snapshot changes so stale previews automatically re-check. */
  noteChatChanged(): void {
    this.markVersion++;
  }

  get checkKey(): string {
    if (this.point === null) return '';
    return this.point + '|' + this.currentMark() + '|' + String(this.attempt);
  }

  get ready(): boolean {
    const key = this.checkKey;
    return this.preview !== undefined && key.length > 0 && this.checkedKey === key;
  }

  get changed(): boolean {
    return this.currentMark() !== this.chosenMark;
  }

  get stops(): boolean {
    return this.preview?.working === true;
  }

  get error(): string {
    if (this.failure.length > 0) return this.failure;
    const key = this.checkKey;
    return key.length > 0 && this.checkedKey === key ? this.checkError : '';
  }

  get canRetryStop(): boolean {
    return (
      this.failureKey === 'not_stopped' &&
      this.preview !== undefined &&
      !this.changed &&
      !this.running &&
      !this.done
    );
  }

  get isMismatchError(): boolean {
    return this.failureKey === 'changed' && this.error.length > 0;
  }

  choose(id: string | null): void {
    this.failure = '';
    this.failureKey = '';
    this.checkError = '';
    this.attempt++;
    this.point = id;
    this.chosenMark = this.currentMark();
  }

  checkAgain(): void {
    this.failure = '';
    this.failureKey = '';
    this.checkError = '';
    this.attempt++;
  }

  async runCheck(): Promise<void> {
    const target = this.point;
    const key = this.checkKey;
    if (target === null || key.length === 0 || this.running || this.done || this.checkedKey === key) return;
    const seq = ++this.checkSeq;
    const chat = this.hub.chat();
    const res = await this.hub.preview(target);
    if (seq !== this.checkSeq || this.running || this.done || key !== this.checkKey) return;
    if (!res.preview) {
      this.preview = undefined;
      this.cut = undefined;
      this.failureKey = res.failureKey ?? 'failed';
      this.checkError = res.errorKey ?? 'session_revision_failed';
      this.checkedKey = key;
      return;
    }
    const nextCut = await this.resolveCut(res.preview, chat);
    if (seq !== this.checkSeq || this.running || this.done || key !== this.checkKey) return;
    this.preview = res.preview;
    this.cut = nextCut;
    this.checkError = '';
    this.failureKey = '';
    this.history = chat.history;
    this.checkedKey = key;
  }

  private async resolveCut(answer: RewindPointPreview, chat: RewindPointChatSnapshot): Promise<RewindPointCut | undefined> {
    const id = answer.targetItemId;
    let found: TranscriptItem | undefined = undefined;
    for (let i = 0; i < this.items.length; i++) {
      if (this.items[i].id === id) {
        found = this.items[i];
        break;
      }
    }
    if (!found) {
      for (let i = 0; i < chat.items.length; i++) {
        if (chat.items[i].id === id) {
          found = chat.items[i];
          break;
        }
      }
    }
    if (!found) {
      found = await this.hub.item(id);
    }
    if (!found) return undefined;
    const turnSource = this.items.length > 0 ? this.items : chat.items;
    const turn =
      containingRewindTurn(id, found.seq, listRewindTurns(turnSource)) ??
      containingRewindTurn(id, undefined, listRewindTurns([found]));
    if (found.role !== 'user' && found.wake !== true) {
      const toolName = typeof found.tool_name === 'string' ? found.tool_name : '';
      const raw = typeof found.text === 'string' && found.text.length > 0 ? found.text : toolName;
      return {
        source: undefined,
        reply: true,
        words: rewindTurnOneLine(raw),
        atMs: parseItemTimestampMs(found),
        turn,
      };
    }
    return {
      source: turn ? turn.source : 'other',
      reply: false,
      words: turn ? turn.preview : '',
      atMs: parseItemTimestampMs(found),
      turn: undefined,
    };
  }

  async confirm(): Promise<boolean> {
    if ((!this.ready && !this.canRetryStop) || this.running || this.done) return false;
    const preview = this.preview;
    const requestedPoint = this.point;
    if (!preview || requestedPoint === null) return false;

    const chat = this.hub.chat();
    const requestedLine = rewindTurnLine(requestedPoint);
    const combined: TranscriptItem[] = this.items.concat(chat.items.slice());
    let restores = false;
    if (preview.moved !== true) {
      for (let i = 0; i < combined.length; i++) {
        const candidate = combined[i];
        if (rewindTurnLine(candidate.id) !== requestedLine) continue;
        if (this.hub.evaluate(candidate.id, candidate).restoresText) {
          restores = true;
          break;
        }
      }
    }

    const shouldStop = this.stops || this.failureKey === 'not_stopped';
    this.heldMark = this.currentMark();
    this.running = true;
    this.failure = '';
    this.failureKey = '';
    try {
      const opts: RewindAnyPointOptions = {
        stop: shouldStop ? true : undefined,
        expectedHistory: this.history.length > 0 ? this.history : undefined,
        expectedBoundary: preview.boundary,
      };
      const result = await this.hub.rewind(preview.targetItemId, opts);
      if (!result.done) {
        this.failureKey = result.failureKey ?? 'failed';
        this.failure = result.errorKey ?? 'session_revision_failed';
        Haptics.error();
        return false;
      }
      const words = readPromptDisplayWords(result.prompt ?? '');
      if (restores && words.length > 0) {
        this.hub.compose(words);
      }
      this.done = true;
      return true;
    } finally {
      this.running = false;
    }
  }

  async refresh(): Promise<void> {
    await this.read(false);
  }

  async loadOlder(): Promise<void> {
    if (!this.more || this.loading) return;
    await this.read(this.beforeSeq !== undefined);
  }

  private async read(older: boolean): Promise<void> {
    this.reads++;
    const mine = this.reads;
    this.loading = true;
    this.listError = '';
    const page = await this.hub.page(older ? this.beforeSeq : undefined);
    if (mine !== this.reads) return;
    if (!page) {
      this.loading = false;
      this.listError = this.hub.pageError() || 'session_revision_failed';
      return;
    }
    const firstSeq = page.items.length > 0 ? page.items[0].seq : undefined;
    if (older) {
      const known = new Set<string>(this.items.map((entry: TranscriptItem): string => entry.id));
      const limit = this.beforeSeq !== undefined ? this.beforeSeq : Number.MAX_SAFE_INTEGER;
      const moved = firstSeq !== undefined && firstSeq < limit;
      const fresh: TranscriptItem[] = [];
      for (let i = 0; i < page.items.length; i++) {
        if (!known.has(page.items[i].id)) fresh.push(page.items[i]);
      }
      this.items = fresh.concat(this.items);
      if (moved) this.beforeSeq = firstSeq;
      this.more = page.hasMore && moved;
    } else {
      const lastSeq = this.items.length > 0 ? this.items[this.items.length - 1].seq : -1;
      const meets = firstSeq !== undefined && page.history === this.listHistory && lastSeq >= firstSeq;
      if (meets && firstSeq !== undefined) {
        const prefix = this.items.filter((entry: TranscriptItem): boolean => entry.seq < firstSeq);
        this.items = prefix.concat(page.items.slice());
      } else {
        this.items = page.items.slice();
        this.beforeSeq = firstSeq;
        this.more = page.hasMore && firstSeq !== undefined;
      }
      this.listHistory = page.history;
    }
    this.loading = false;
    this.pages++;
    const turns = listRewindTurns(this.items).reverse();
    this.rows = turns.map((turn: RewindTurn): RewindPointRow => {
      const point = this.hub.evaluate(turn.item.id, turn.item);
      const branch = point.alternative === 'branch' ? turn.replyBefore : undefined;
      const blockedKey = point.blockReason !== null
        ? rewindPointBlockStringKey(point.blockReason, branch !== undefined)
        : '';
      return { id: turn.id, turn, point, branch, blockedKey };
    });
  }
}

@ObservedV2
export class RewindPointSheetHost {
  @Trace open: boolean = false;
  @Trace model: RewindPointModel | undefined = undefined;
  private ownerKey: string = '';

  present(ownerKey: string, startItemId: string, hub: RewindPointHub): void {
    this.ownerKey = ownerKey;
    this.model = new RewindPointModel(startItemId, hub);
    this.open = true;
  }

  sync(currentOwnerKey: string, eligible: boolean): void {
    const active = this.model;
    if (!active) return;
    if (!eligible || currentOwnerKey !== this.ownerKey) {
      this.close(true);
      return;
    }
    active.noteChatChanged();
  }

  closeIfSame(openedModel: RewindPointModel | undefined): void {
    if (openedModel && this.model === openedModel && !openedModel.running) {
      this.close(true);
    }
  }

  close(force: boolean = false): void {
    if (!force && this.model?.running) return;
    this.open = false;
    this.model = undefined;
    this.ownerKey = '';
  }
}

export interface ConversationRewindPointHost {
  readonly uiContext: UIContext;
  readonly model: ClientModel;
  readonly revisions: SessionRevision;
  readonly snapshot: () => RewindPointChatSnapshot;
  readonly onCacheError: () => void;
  readonly onReloadOriginal: (isOriginalOwner: () => boolean) => void;
}

/** Builds a RewindPointHub pinned to the conversation active when the sheet opened. */
export function createConversationRewindPointHub(host: ConversationRewindPointHost): RewindPointHub {
  const owner = host.model;
  const row = owner.selected;
  const machine = row.machine;
  const session = row.session || row.id;
  const generation = owner.connectionGeneration();
  const scope = owner.scope();
  const target = owner.target();
  const stillOriginal = (): boolean =>
    owner.owns(generation, scope) && owner.target() === target && owner.connected;
  const emptyChat = (): RewindPointChatSnapshot => ({ history: '', running: false, queuedCount: 0, items: [] });

  return {
    chat: (): RewindPointChatSnapshot => (stillOriginal() ? host.snapshot() : emptyChat()),
    evaluate: (itemId: string, item?: TranscriptItem): RewindPointEligibility =>
      host.revisions.rewindPointEligibility(itemId, item),
    page: async (beforeSeq: number | undefined): Promise<RewindPointPageResult | undefined> => {
      if (!stillOriginal()) return undefined;
      return await host.revisions.loadTurnPickerPage(beforeSeq);
    },
    pageError: (): string => host.revisions.rewindPointError || 'session_revision_failed',
    item: async (itemId: string): Promise<TranscriptItem | undefined> => {
      if (!stillOriginal() || !machine || !session || !itemId) return undefined;
      try {
        const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(session) +
          '/items/' + encodeURIComponent(itemId) + '/full';
        const raw = await owner.repo().requestDirect(path, 'GET', {}, 15000);
        if (!stillOriginal()) return undefined;
        return typeof raw['id'] === 'string' && typeof raw['kind'] === 'string' ? (raw as Object as TranscriptItem) : undefined;
      } catch (_) {
        return undefined;
      }
    },
    preview: async (targetItemId: string): Promise<RewindPointPreviewResult> => {
      if (!stillOriginal()) return { errorKey: 'request_updated', failureKey: 'failed' };
      const preview = await host.revisions.previewRewindPoint(targetItemId);
      if (!preview) {
        return {
          errorKey: host.revisions.rewindPointError || 'session_revision_failed',
          failureKey: host.revisions.rewindPointFailureKey || 'failed',
        };
      }
      return { preview };
    },
    rewind: async (targetItemId: string, opts: RewindAnyPointOptions): Promise<RewindPointExecuteResult> => {
      if (!stillOriginal()) return { done: false, errorKey: 'request_updated', failureKey: 'failed' };
      const outcome = await host.revisions.rewindToPoint(targetItemId, opts);
      if (outcome.state !== 'done') {
        return {
          done: false,
          errorKey: outcome.error || 'session_revision_failed',
          failureKey: outcome.failureKey || 'failed',
        };
      }
      host.onReloadOriginal(stillOriginal);
      return { done: true, prompt: outcome.prompt };
    },
    compose: (words: string): void => {
      if (!stillOriginal() || !words.trim()) return;
      if (owner.draft.trim().length === 0 || owner.draft === words) {
        owner.updateDraft(words);
        owner.persistDraft().catch((): void => {
          if (stillOriginal()) host.onCacheError();
        });
        return;
      }
      host.uiContext.showAlertDialog({
        title: tr('restore_draft'),
        message: tr('replace_draft'),
        primaryButton: { value: tr('cancel'), action: (): void => {} },
        secondaryButton: {
          value: tr('confirm'),
          action: (): void => {
            if (!stillOriginal()) return;
            owner.updateDraft(words);
            owner.persistDraft().catch((): void => {
              if (stillOriginal()) host.onCacheError();
            });
          }
        }
      });
    },
  };
}

/** Branches from a reply before a blocked turn after giving the sheet time to dismiss. */
export function runConversationRewindPointBranch(
  owner: ClientModel,
  revisions: SessionRevision,
  replyItemId: string,
  stillCurrent: () => boolean,
  onOpenResource: (row: ResourceRow) => void,
): void {
  const generation = owner.connectionGeneration();
  const scope = owner.scope();
  const target = owner.target();
  const fingerprint = revisions.fingerprint(replyItemId);
  if (!fingerprint || !revisions.canFork(replyItemId)) return;
  setTimeout((): void => {
    if (!stillCurrent() || !owner.owns(generation, scope) || owner.target() !== target || !revisions.canFork(replyItemId)) {
      return;
    }
    revisions.fork(replyItemId, fingerprint).then((row: ResourceRow | undefined): void => {
      if (row && stillCurrent() && owner.owns(generation, scope) && owner.target() === target) {
        onOpenResource(row);
      }
    });
  }, 400);
}
