import { util } from '@kit.ArkTS';
import { common } from '@kit.AbilityKit';
import { scopeKey } from '../core/Domain';
import { decodeSessionSnapshot } from '../core/SessionSnapshot';
import type {
  ConsumedHandoffToken,
  ShareHandoffClaim,
  ShareHandoffEnvelope,
  ShareTargetOption
} from '../core/ShareExtensionFlow';
import {
  SHARE_HANDOFF_CONSUMED_KEY,
  SHARE_HANDOFF_PREFS_NAME,
  SHARE_HANDOFF_WAL_KEY,
  buildDefaultShareTargets,
  consumeShareHandoffFromStoreState,
  parseConsumedHandoffTokens,
  parseShareHandoffEnvelope,
  serializeConsumedHandoffTokens,
  serializeShareHandoffEnvelope,
  shouldPurgeShareHandoffForHub
} from '../core/ShareExtensionFlow';
import { Wire } from '../models/Wire';
import { LocalStore } from './LocalStore';
import { validHandoffFiles } from './ShareFileAccess';
import { WIDGET_SHARED_DB_NAME, widgetSharedStore } from './WidgetSharedStore';
import type { WidgetStoreMutation } from './WidgetSharedStore';

const CLAIM_KEY = SHARE_HANDOFF_WAL_KEY + '.claim';
const CLAIM_MS = 60 * 1000;
const HANDOFF_KEYS = [SHARE_HANDOFF_WAL_KEY, SHARE_HANDOFF_CONSUMED_KEY, CLAIM_KEY];

function leaseDeadline(current: Record<string, string>): number {
  return Number((current[CLAIM_KEY] || '').split(':')[0]);
}

function filesAvailable(context: common.Context, envelope: ShareHandoffEnvelope): boolean {
  return !envelope.mediaUris.length || validHandoffFiles(envelope.mediaUris, context.applicationInfo.name,
    [context.filesDir, context.cacheDir]);
}

/**
 * Persist a confirmed ShareExtension handoff envelope into the multi-process SQLite WAL store
 * so EntryAbility picks it up cleanly on cold start or foreground transition.
 */
export async function stageShareHandoff(
  context: common.Context,
  envelope: ShareHandoffEnvelope
): Promise<boolean> {
  if (!context || !envelope || !envelope.token) return false;
  try {
    const serialized = serializeShareHandoffEnvelope(envelope);
    return await widgetSharedStore.update<boolean>(
      context,
      HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<boolean> => {
        const now = Date.now();
        const writes: Record<string, string> = {};
        const raw = current[SHARE_HANDOFF_WAL_KEY] || '';
        const pending = parseShareHandoffEnvelope(raw, now);
        const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
        const next = parseShareHandoffEnvelope(serialized, now);
        writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(consumed);
        if (raw && !pending) writes[SHARE_HANDOFF_WAL_KEY] = '';
        // Never replace another live review or revive a consumed token.
        if (!next || pending || consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === next.token) ||
          !filesAvailable(context, next)) return { writes: writes, result: false };
        writes[CLAIM_KEY] = '';
        writes[SHARE_HANDOFF_WAL_KEY] = serializeShareHandoffEnvelope(next);
        return { writes: writes, result: true };
      },
      SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true
    );
  } catch (_) {
    return false;
  }
}

type Withdrawal = 'withdrawn' | 'delivered' | 'retry';

/** A failed launch must confirm withdrawal before staging a replacement. */
export async function cancelShareHandoff(context: common.Context, token: string): Promise<Withdrawal> {
  if (!token) return 'retry';
  try {
    // The draft and its receipt commit in persona.db before the separate WAL acknowledgement.
    // Only withdraw the exact envelope inspected, with no lease live since the receipt read began.
    const raw = await widgetSharedStore.get(context, SHARE_HANDOFF_WAL_KEY, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME);
    const checkedAt = Date.now();
    const review = parseShareHandoffEnvelope(raw, checkedAt);
    let accepted = false;
    if (review && review.token === token && review.targetProfileId) {
      const scope = scopeKey({ groupId: review.targetProfileId, managerId: review.targetManagerId });
      const local = new LocalStore('persona.db');
      try {
        await local.open(context);
        accepted = await local.get('share-receipt:' + scope) === token;
      } finally {
        await local.close();
      }
    }
    return await widgetSharedStore.update<Withdrawal>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<Withdrawal> => {
        const writes: Record<string, string> = {};
        const now = Date.now();
        const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
        if (consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === token)) {
          return { writes: writes, result: 'delivered' };
        }
        if (!review || review.token !== token || current[SHARE_HANDOFF_WAL_KEY] !== raw ||
          (!accepted && leaseDeadline(current) > checkedAt)) return { writes: writes, result: 'retry' };
        if (accepted) {
          consumed.push({ token: token, consumedAtMs: now });
          writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(consumed);
        }
        writes[SHARE_HANDOFF_WAL_KEY] = '';
        writes[CLAIM_KEY] = '';
        return { writes: writes, result: accepted ? 'delivered' : 'withdrawn' };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
  } catch (_) {
    return 'retry';
  }
}

// Compare the full lease, not just the token: a delayed callback must not finish a retry's claim.
async function finishClaim(context: common.Context, token: string, lease: string, accepted: boolean): Promise<boolean> {
  try {
    return await widgetSharedStore.update<boolean>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<boolean> => {
        const writes: Record<string, string> = {};
        if (current[CLAIM_KEY] !== lease) return { writes: writes, result: false };
        writes[CLAIM_KEY] = '';
        if (!accepted) return { writes: writes, result: true };
        const decision = consumeShareHandoffFromStoreState(current[SHARE_HANDOFF_WAL_KEY],
          current[SHARE_HANDOFF_CONSUMED_KEY], token, Date.now());
        writes[SHARE_HANDOFF_WAL_KEY] = decision.nextEnvelopeRaw;
        writes[SHARE_HANDOFF_CONSUMED_KEY] = decision.nextConsumedRaw;
        return { writes: writes, result: !!decision.envelope };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
  } catch (_) {
    return false;
  }
}

export interface ShareHandoffReader {
  profileId: string;
  managerId: string;
  retryAt: (deadline: number) => void;
}

/** Reserve a review without consuming it. A crashed reader loses its lease, not its draft. */
export async function claimPendingShareHandoff(
  context: common.Context,
  expectedToken: string = '',
  reader?: ShareHandoffReader
): Promise<ShareHandoffClaim | undefined> {
  if (!context) return undefined;
  try {
    return await widgetSharedStore.update<ShareHandoffClaim | undefined>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<ShareHandoffClaim | undefined> => {
        const writes: Record<string, string> = {};
        const now = Date.now();
        const envelope = parseShareHandoffEnvelope(current[SHARE_HANDOFF_WAL_KEY], now);
        if (envelope && expectedToken && expectedToken !== envelope.token) return { writes: writes, result: undefined };
        const deadline = leaseDeadline(current);
        if (envelope && deadline > now) {
          reader?.retryAt(deadline);
          return { writes: writes, result: undefined };
        }
        const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
        if (!envelope || consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === envelope.token) ||
          !filesAvailable(context, envelope)) {
          if (current[SHARE_HANDOFF_WAL_KEY]) writes[SHARE_HANDOFF_WAL_KEY] = '';
          if (current[CLAIM_KEY]) writes[CLAIM_KEY] = '';
          if (current[SHARE_HANDOFF_CONSUMED_KEY]) writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(consumed);
          return { writes: writes, result: undefined };
        }
        // An unpaired or Demo launch must not leave a default review for a later account.
        if (!envelope.targetProfileId) {
          writes[SHARE_HANDOFF_WAL_KEY] = '';
          writes[CLAIM_KEY] = '';
          if (!reader || !reader.profileId || reader.profileId === 'demo') return { writes: writes, result: undefined };
          envelope.targetProfileId = reader.profileId;
          envelope.targetManagerId = reader.managerId;
          const bound = serializeShareHandoffEnvelope(envelope);
          if (!parseShareHandoffEnvelope(bound, now)) return { writes: writes, result: undefined };
          writes[SHARE_HANDOFF_WAL_KEY] = bound;
        }
        const until = Math.min(now + CLAIM_MS, envelope.expiresAtMs);
        const lease = String(until) + ':' + util.generateRandomUUID();
        writes[CLAIM_KEY] = lease;
        const token = envelope.token;
        const finish = async (accepted: boolean): Promise<boolean> => {
          const finished = await finishClaim(context, token, lease, accepted);
          // A slow chat load can outlive this reader's own lease. Use the same foreground
          // timer as a competing reader, also recovering a failed WAL acknowledgement.
          if (Date.now() < envelope.expiresAtMs && ((accepted && !finished) || (!accepted && Date.now() >= until))) {
            reader?.retryAt(until);
          }
          return finished;
        };
        const claim: ShareHandoffClaim = {
          envelope: envelope, until: until,
          acknowledge: (): Promise<boolean> => finish(true),
          release: (): Promise<boolean> => finish(false)
        };
        return { writes: writes, result: claim };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
  } catch (_) {
    return undefined;
  }
}

/**
 * Purge any WAL-staged share handoff envelope belonging to a deleted/forgotten Hub.
 */
export async function purgeShareHandoffsForHub(
  context: common.Context,
  hubId: string,
  clearUnscoped: boolean = false
): Promise<void> {
  if (!context) return;
  try {
    await widgetSharedStore.update<void>(
      context,
      HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<void> => {
        const raw = current[SHARE_HANDOFF_WAL_KEY] || '';
        const writes: Record<string, string> = {};
        if (shouldPurgeShareHandoffForHub(raw, hubId, clearUnscoped, Date.now())) {
          writes[SHARE_HANDOFF_WAL_KEY] = '';
          writes[CLAIM_KEY] = '';
        }
        writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(
          parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], Date.now()));
        return { writes: writes, result: undefined };
      },
      SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true
    );
  } catch (_) {}
}

/**
 * Load paired Hub profile and cached active session targets from LocalStore without touching the network.
 */
export async function loadShareTargetsFromLocalStore(context: common.Context): Promise<ShareTargetOption[]> {
  if (!context) return buildDefaultShareTargets();
  const local = new LocalStore('persona.db');
  try {
    if (!canIUse('SystemCapability.DistributedDataManager.RelationalStore.Core')) return buildDefaultShareTargets();
    await local.open(context);
    const saved = Wire.parse(await local.get('profiles'));
    const profileRows = Wire.rows(saved, 'profiles');
    const activeId = Wire.text(saved, 'active');
    let activeRow = profileRows.find((item: Record<string, Object>): boolean => Wire.text(item, 'id') === activeId);
    if (!activeRow && profileRows.length > 0) activeRow = profileRows[0];

    const profileId = activeRow ? Wire.text(activeRow, 'id') : '';
    const profileName = activeRow ? Wire.text(activeRow, 'name', profileId) : '';
    const managerId = activeRow ? Wire.text(activeRow, 'manager') : '';

    const sessions: ShareTargetOption[] = [];
    if (profileId) {
      const scope = scopeKey({ groupId: profileId, managerId: managerId });
      const snapRaw = await local.get('snapshot:' + scope);
      const snap = decodeSessionSnapshot(snapRaw);
      if (snap) {
        const rows = Wire.rows(snap, 'sessions');
        for (let i = 0; i < rows.length && sessions.length < 7; i++) {
          const row = rows[i];
          const data = Wire.parse(Wire.text(row, 'raw', '{}'));
          if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant')) continue;
          const machineId = Wire.text(row, 'machine');
          const sessionId = Wire.text(row, 'session', Wire.text(row, 'id'));
          if (!machineId || !sessionId) continue;
          const title = Wire.text(row, 'title', sessionId);
          const subtitle = Wire.text(data, 'machine_name', machineId);
          sessions.push({
            id: 'session:' + machineId + ':' + sessionId,
            kind: 'session',
            label: title,
            subtitle: subtitle,
            profileId: profileId,
            managerId: managerId,
            machineId: machineId,
            sessionId: sessionId
          });
        }
      }
    }
    return buildDefaultShareTargets(profileId, profileName, managerId, sessions);
  } catch (_) {
    return buildDefaultShareTargets();
  } finally {
    try { await local.close(); } catch (_) {}
  }
}
