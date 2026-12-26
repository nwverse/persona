import { decodePlacementLayout, decodePlacementProtectedUndo, decodePlacementRead, placementOwner, publicPlacementAccess,
  samePlacementOwner } from './UIPlacementsLegacyCompat';
import type { UIPlacementAccess, UIPlacementRead } from './UIPlacementsLegacyCompat';
import { buildOverallAdoptionPatch, COMPACT_FOCUS_PRESET_ID, planOverallLayoutAdoption, planPresetApply,
  presetApplyPatch, protectedUndoPatch } from './UIPlacementProjection';
import type { OverallAdoptionIdentity, UIPlacementFormFactor, UIPlacementRegion } from './UIPlacementProjection';
import type { UIPlacementConfirmation, UIPlacementLayout, UIPlacementOp, UIPlacementPatch, UIPlacementPresetID } from '../models/UIPlacementsWire';

type FetchPlacement = (view: string, resolvedHost?: string, timeline?: boolean) => Promise<Record<string, Object> | undefined>;
type PatchPlacement = (patch: UIPlacementPatch, view: string, timeline?: boolean) => Promise<Record<string, Object> | undefined>;
type PlacementWriteOutcome = 'ready' | 'conflict' | 'failed';
// 'blocked' is a precondition failure (no live writable read or stale revision); 'unavailable' covers
// legacy/offline Hubs and 503/404/405/501 replies. Both stay fail-closed without replaying the batch.
type PlacementSubmitOutcome = PlacementWriteOutcome | 'blocked' | 'unavailable';
export type UIPlacementEditorStatus = PlacementWriteOutcome | 'legacy' | 'offline' | 'loading' | 'unavailable' | 'saving';

/** Localized notice key for a placement editor status (empty when ready). */
export function placementEditorNoticeKey(status: UIPlacementEditorStatus): string {
  switch (status) {
    case 'loading': return 'conversation_layout_checking';
    case 'saving': return 'saving';
    case 'legacy': return 'conversation_layout_legacy';
    case 'offline':
    case 'unavailable': return 'conversation_layout_offline';
    case 'conflict': return 'conversation_layout_conflict';
    case 'failed': return 'conversation_layout_unconfirmed';
    case 'ready': return '';
  }
}
export type UIPlacementPresetOutcome = 'applied' | 'noop' | 'conflict' | 'unavailable' | 'failed';
export type UIPlacementOverallOutcome = 'applied' | 'noop' | 'invalid' | 'conflict' | 'unavailable' | 'failed';
export type UIPlacementUndoOutcome = 'undone' | 'noop' | 'conflict' | 'unavailable' | 'failed';

interface PlacementFailure {
  status?: number;
  code?: string;
}

const conflictCodes: readonly string[] = ['revision_conflict', 'recommendation_conflict', 'anchor_unavailable', 'owner_mismatch'];

interface PlacementConnection extends UIPlacementAccess {
  read: FetchPlacement;
  write?: PatchPlacement;
  current?: UIPlacementRead;
  reading: boolean;
  writing: boolean;
  invalidated: boolean;
}

function cacheKey(access: UIPlacementAccess): string {
  return JSON.stringify([
    access.owner.hub_scope,
    access.owner.manager_id,
    access.view ?? '',
    access.resolvedHost ?? '',
    access.timeline ? '1' : '',
    access.timelineV2 ? '2' : '',
  ]);
}

function requiresPresentation(operation: UIPlacementOp): boolean {
  switch (operation.op) {
    case 'set_slot':
    case 'set_entry_variant': return true;
    case 'clear_override': return operation.leaf === 'slot' || operation.leaf === 'entry_variant';
    case 'adopt_recommendation': return operation.confirmed.some((item: UIPlacementConfirmation) =>
      item.leaf === 'slot' || item.leaf === 'entry_variant');
    default: return false;
  }
}

function requiresTimelineV2(operation: UIPlacementOp): boolean {
  switch (operation.op) {
    case 'take_over_timeline':
    case 'set_timeline_position':
    case 'set_timeline_scene':
    case 'clear_timeline_override': return true;
    default: return false;
  }
}

export class UIPlacementReads {
  private active?: PlacementConnection;
  private readonly publicCache = new Map<string, UIPlacementRead>();
  private readonly publish: (value: UIPlacementRead | undefined) => void;
  private readonly publishStatus: (value: UIPlacementEditorStatus) => void;

  constructor(publish: (value: UIPlacementRead | undefined) => void,
    publishStatus: (value: UIPlacementEditorStatus) => void = () => {}) {
    this.publish = publish;
    this.publishStatus = publishStatus;
  }

  async connect(hello: Record<string, Object>, hubScope: string, read: FetchPlacement, write?: PatchPlacement): Promise<void> {
    await this.connectOwner(publicPlacementAccess(hello, hubScope), read, write);
  }

  async connectOwner(access: UIPlacementAccess | undefined, read: FetchPlacement, write?: PatchPlacement): Promise<void> {
    this.active = undefined;
    this.publish(access?.owner.kind === 'hub_public' ? this.publicCache.get(cacheKey(access)) : undefined);
    if (!access) {
      this.publishStatus('legacy');
      return;
    }
    const connection: PlacementConnection = { owner: access.owner, available: access.available, read, write,
      view: access.owner.kind === 'hub_public' ? access.view : '',
      resolvedHost: access.owner.kind === 'hub_public' && access.view ? access.resolvedHost : undefined,
      timeline: access.owner.kind === 'hub_public' && access.timeline === true,
      timelineV2: access.owner.kind === 'hub_public' && access.timelineV2 === true,
      reading: false, writing: false, invalidated: false };
    this.active = connection;
    if (connection.available) await this.refresh(connection);
    else this.publishStatus('offline');
  }

  disconnect(): void {
    if (this.active?.owner.kind === 'assistant_private') this.publish(undefined);
    this.active = undefined;
    this.publishStatus('offline');
  }

  forgetHub(hubScope: string): void {
    if (this.active?.owner.hub_scope === hubScope) this.disconnect();
    for (const [key, read] of this.publicCache) {
      if (read.layout.owner.hub_scope === hubScope) this.publicCache.delete(key);
    }
  }

  get carrier(): string { return this.active?.owner.manager_id ?? ''; }

  // The live roster repeats the capability for this exact carrier as it disconnects or comes back.
  async setCarrierAvailable(manager: string, available: boolean): Promise<void> {
    const connection = this.active;
    if (!connection || connection.owner.manager_id !== manager || connection.available === available) return;
    const replacement: PlacementConnection = { owner: connection.owner, available, read: connection.read, write: connection.write,
      view: connection.view,
      resolvedHost: connection.resolvedHost,
      timeline: connection.timeline,
      timelineV2: connection.timelineV2,
      reading: false, writing: false, invalidated: false };
    this.active = replacement;
    if (available) await this.refresh(replacement);
    else this.publishStatus('offline');
  }

  async invalidate(frame: Record<string, Object>): Promise<void> {
    const connection = this.active;
    const owner = placementOwner(frame['owner']);
    if (connection?.available && owner && samePlacementOwner(owner, connection.owner)) await this.refresh(connection);
  }

  async retry(): Promise<void> {
    const connection = this.active;
    if (connection?.available && !connection.writing && !connection.reading) await this.refresh(connection);
  }

  async patch(request: UIPlacementPatch): Promise<boolean> {
    return (await this.submit(request)) === 'ready';
  }

  // Apply a server-advertised preset (default compact_focus) as one atomic, preset-tagged batch. The
  // plan is derived from the current canonical read; an already-matching layout is a no-op and never
  // sends an empty PATCH. Conflicts fail closed, reread once and never replay the batch.
  async applyPreset(formFactor: UIPlacementFormFactor,
    presetId: UIPlacementPresetID = COMPACT_FOCUS_PRESET_ID): Promise<UIPlacementPresetOutcome> {
    const connection = this.active;
    const read = connection?.current;
    if (!connection?.available || !connection.write || !read || connection.reading || connection.writing) {
      return 'unavailable';
    }
    const plan = planPresetApply(read, formFactor, presetId);
    if (!plan.available) return 'unavailable';
    const request = presetApplyPatch(read, plan);
    if (!request) return 'noop';
    return this.mapSubmitOutcome(await this.submit(request), 'applied');
  }

  // Apply selected overall recommendation leaves across regions in one atomic, non-preset batch. The plan is
  // re-derived from the current canonical read under the same submit lock; conflicts reread once and never replay.
  async applyRecommendationAdoption(formFactor: UIPlacementFormFactor, selectedKeys: string[],
    managedRegions?: readonly UIPlacementRegion[], expected?: OverallAdoptionIdentity): Promise<UIPlacementOverallOutcome> {
    const connection = this.active;
    const read = connection?.current;
    if (!connection?.available || !connection.write || !read || connection.reading || connection.writing) {
      return 'unavailable';
    }
    if (selectedKeys.length === 0) return 'noop';
    const plan = planOverallLayoutAdoption(read, formFactor, managedRegions);
    if (!plan.available) return 'unavailable';
    if (expected && (expected.revision !== plan.revision ||
      expected.recommendationDigest !== plan.recommendationDigest)) {
      // The preview is stale even if the latest GET already arrived. Reread once and require a new explicit choice.
      await this.refresh(connection, 'conflict');
      return 'conflict';
    }
    if (plan.noop) return 'noop';
    const request = buildOverallAdoptionPatch(plan, new Set<string>(selectedKeys));
    if (!request) return 'invalid';
    return this.mapSubmitOutcome(await this.submit(request), 'applied');
  }

  // Single-step protected undo. The request carries only undo_grouped_adoption with the marker revision
  // and never a preset_id; a missing or stale marker is a no-op rather than a fabricated write.
  async undoProtected(): Promise<UIPlacementUndoOutcome> {
    const connection = this.active;
    const read = connection?.current;
    if (!connection?.available || !connection.write || !read || connection.reading || connection.writing) {
      return 'unavailable';
    }
    const request = protectedUndoPatch(read);
    if (!request) return 'noop';
    return this.mapSubmitOutcome(await this.submit(request), 'undone');
  }

  private mapSubmitOutcome<TReady extends string>(outcome: PlacementSubmitOutcome,
    ready: TReady): TReady | 'conflict' | 'unavailable' | 'failed' {
    if (outcome === 'ready') return ready;
    if (outcome === 'conflict') return 'conflict';
    if (outcome === 'unavailable' || outcome === 'blocked') return 'unavailable';
    return 'failed';
  }

  private async submit(request: UIPlacementPatch): Promise<PlacementSubmitOutcome> {
    const connection = this.active;
    const read = connection?.current;
    if (!connection?.available || !connection.write || !read || connection.reading || connection.writing ||
      !samePlacementOwner(read.layout.owner, request.owner) ||
      read.layout.revision !== request.revision ||
      (!connection.view && request.operations.some(requiresPresentation)) ||
      (!connection.timelineV2 && request.operations.some(requiresTimelineV2))) {
      return 'blocked';
    }

    connection.writing = true;
    this.publishStatus('saving');
    let outcome: PlacementWriteOutcome = 'ready';
    try {
      const receipt = await connection.write(request, connection.view ?? '', connection.timeline);
      if (this.active !== connection || !connection.available) return 'blocked';
      const layout = decodePlacementLayout(receipt, connection.owner);
      if (layout && layout.revision !== request.revision) {
        this.publishReceiptPreview(connection, receipt, layout, read);
      } else {
        outcome = 'failed';
      }
    } catch (error) {
      if (this.active !== connection || !connection.available) return 'blocked';
      const failure = error as PlacementFailure | undefined;
      if (failure?.status === 503 || failure?.status === 404 || failure?.status === 405 || failure?.status === 501) {
        connection.current = undefined;
        this.publishStatus(failure.status === 503 ? 'unavailable' : 'legacy');
        return 'unavailable';
      }
      outcome = failure?.status === 409 || conflictCodes.includes(failure?.code ?? '') ? 'conflict' : 'failed';
    } finally {
      connection.writing = false;
    }
    // Always reconcile writes by rereading the authoritative snapshot for the same owner and view.
    // Once a valid receipt has arrived, the write is saved; reread failures or disconnects are surfaced
    // via editor status and keep further writes blocked until recovery without reporting the save failed.
    await this.refresh(connection, outcome);
    if (outcome === 'ready') return 'ready';
    if (this.active !== connection || !connection.available) return 'blocked';
    return outcome;
  }

  private publishReceiptPreview(connection: PlacementConnection, receipt: Record<string, Object> | undefined,
    layout: UIPlacementLayout, previous: UIPlacementRead): void {
    const preview: UIPlacementRead = { layout, recommendation: previous.recommendation };
    // A receipt previews the new layout and undo marker until the authoritative GET completes;
    // it never overwrites connection.current or the authoritative cache.
    const protectedUndo = decodePlacementProtectedUndo(
      receipt?.['protected_undo'] as Object | undefined, layout.revision);
    if (protectedUndo) preview.protectedUndo = protectedUndo;
    if (connection.view) preview.entryPresentation = true;
    if (connection.timeline && previous.effectiveTimeline) preview.effectiveTimeline = previous.effectiveTimeline;
    if (connection.timelineV2) preview.timelineV2 = true;
    this.publish(preview);
  }

  private accept(connection: PlacementConnection, value: UIPlacementRead): void {
    if (connection.view) value.entryPresentation = true;
    else delete value.effective;
    if (!connection.resolvedHost) delete value.resolved;
    if (connection.timelineV2) value.timelineV2 = true;
    else delete value.timelineV2;
    if (!connection.timeline) delete value.effectiveTimeline;
    connection.current = value;
    if (connection.owner.kind === 'hub_public') this.publicCache.set(cacheKey(connection), value);
    this.publish(value);
  }

  private async refresh(connection: PlacementConnection, outcome: PlacementWriteOutcome = 'ready'): Promise<void> {
    if (connection.reading || connection.writing) {
      connection.invalidated = true;
      return;
    }
    connection.reading = true;
    this.publishStatus('loading');
    try {
      do {
        connection.invalidated = false;
        let value: UIPlacementRead | undefined;
        let fallback: UIPlacementEditorStatus = 'unavailable';
        try {
          value = decodePlacementRead(await connection.read(connection.view ?? '', connection.resolvedHost, connection.timeline), connection.owner);
        } catch (error) {
          const status = (error as PlacementFailure | undefined)?.status;
          if (status === 404 || status === 405 || status === 501) fallback = 'legacy';
        }
        if (this.active !== connection || !connection.available) return;
        if (!connection.invalidated) {
          if (value) this.accept(connection, value);
          else connection.current = undefined;
          this.publishStatus(value ? outcome : fallback);
        }
      } while (connection.invalidated);
    } finally {
      connection.reading = false;
    }
  }
}
