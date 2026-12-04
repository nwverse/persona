import { preferences } from '@kit.ArkData';
import { WorkSchedulerExtensionAbility, workScheduler } from '@kit.BackgroundTasksKit';
import { formBindingData, formProvider } from '@kit.FormKit';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_LAST_BG_REFRESH_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_RECONCILE_FLAG_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  normalizeWidgetFormName,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject
} from '../core/WidgetCards';
import type { WidgetCardsSnapshot, WidgetFormName } from '../core/WidgetCards';
import { parseWidgetSnapshot, toFormBindingObject } from '../core/WidgetSnapshot';
import { LocalStore } from '../platform/LocalStore';

function parseStringArray(raw: string): string[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const out: string[] = [];
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      if (typeof item === 'string' && item.trim().length > 0 && !out.includes(item.trim())) {
        out.push(item.trim());
      }
    }
    return out;
  } catch (_) {
    return [];
  }
}

function parseStringRecord(raw: string): Record<string, string> {
  const out: Record<string, string> = {};
  if (!raw) return out;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return out;
    const rec = parsed as Record<string, Object>;
    const keys = Object.keys(rec);
    for (let i = 0; i < keys.length; i++) {
      const key = keys[i];
      const val = rec[key];
      if (typeof val === 'string' && val.trim().length > 0) {
        out[key] = val.trim();
      }
    }
  } catch (_) {}
  return out;
}

/**
 * Deferred background `WorkSchedulerExtensionAbility` that refreshes desktop FormKit widget
 * snapshots from cached state and inspects persisted `'unknown'` mutations + queued widget
 * todo toggles so `EntryAbility` / `ClientModel` reconciles them immediately on next resume.
 */
export default class PersonaWorkSchedulerAbility extends WorkSchedulerExtensionAbility {
  private stopped: boolean = false;

  onWorkStart(_work: workScheduler.WorkInfo): void {
    this.stopped = false;
    void this.runBackgroundMaintenance();
  }

  onWorkStop(_work: workScheduler.WorkInfo): void {
    this.stopped = true;
  }

  private async countStaleUnknownMutations(): Promise<number> {
    const local = new LocalStore();
    try {
      await local.open(this.context);
      if (this.stopped) return 0;
      const unknownKeys = await local.keys('mutations:', '"state":"unknown"');
      return unknownKeys.length;
    } catch (_) {
      return 0;
    } finally {
      try {
        await local.close();
      } catch (_) {}
    }
  }

  async runBackgroundMaintenance(): Promise<number> {
    if (this.stopped) return 0;
    let refreshedForms = 0;
    try {
      const store = await preferences.getPreferences(this.context, WIDGET_STORE_NAME);
      if (this.stopped) return 0;

      const rawLegacy = store.getSync(WIDGET_STORE_SNAPSHOT_KEY, '') as string;
      const legacySnapshot = parseWidgetSnapshot(rawLegacy);
      const rawCards = store.getSync(WIDGET_STORE_CARDS_KEY, '') as string;
      const cardsSnapshot = parseWidgetCardsSnapshot(rawCards);
      const pendingToggles = parsePendingTodoToggles(
        store.getSync(WIDGET_STORE_PENDING_TOGGLES_KEY, '') as string
      );
      const unknownMutationsCount = await this.countStaleUnknownMutations();
      if (this.stopped) return 0;

      const nowMs = Date.now();
      const reconcileTotal = unknownMutationsCount + pendingToggles.length;
      const updatedCards: WidgetCardsSnapshot = {
        version: cardsSnapshot.version,
        todos: cardsSnapshot.todos,
        openTodos: cardsSnapshot.openTodos,
        pendingToggleCount: pendingToggles.length,
        needsYouCount: cardsSnapshot.needsYouCount,
        workingCount: cardsSnapshot.workingCount,
        idleCount: cardsSnapshot.idleCount,
        unreadCount: cardsSnapshot.unreadCount,
        topAgentTitle: cardsSnapshot.topAgentTitle,
        topAgentState: cardsSnapshot.topAgentState,
        topAgentMachine: cardsSnapshot.topAgentMachine,
        topAgentSession: cardsSnapshot.topAgentSession,
        todayTokens: cardsSnapshot.todayTokens,
        todayTokensRaw: cardsSnapshot.todayTokensRaw,
        onlineComputers: cardsSnapshot.onlineComputers,
        totalComputers: cardsSnapshot.totalComputers,
        topComputerName: cardsSnapshot.topComputerName,
        reconcilePendingCount: reconcileTotal,
        updatedAt: cardsSnapshot.updatedAt,
        lastBackgroundRefreshAt: nowMs,
        demoMode: cardsSnapshot.demoMode
      };

      await store.put(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(updatedCards));
      await store.put(WIDGET_STORE_LAST_BG_REFRESH_KEY, String(nowMs));
      if (reconcileTotal > 0) {
        await store.put(
          WIDGET_STORE_RECONCILE_FLAG_KEY,
          JSON.stringify({
            pendingCount: reconcileTotal,
            flaggedAt: nowMs,
            reason: unknownMutationsCount > 0 ? 'unknown_mutations' : 'pending_widget_toggles'
          })
        );
      }

      const formIds = parseStringArray(store.getSync(WIDGET_STORE_FORM_IDS_KEY, '') as string);
      const dims = parseStringRecord(store.getSync(WIDGET_STORE_FORM_DIMS_KEY, '') as string);
      const names = parseStringRecord(store.getSync(WIDGET_STORE_FORM_NAMES_KEY, '') as string);
      const staleIds: string[] = [];

      for (let i = 0; i < formIds.length; i++) {
        if (this.stopped) break;
        const formId = formIds[i];
        const dim = dims[formId] || '2*4';
        const formName: WidgetFormName = normalizeWidgetFormName(names[formId]);
        try {
          const payload = formName === 'PersonaWidgetCard'
            ? toFormBindingObject(legacySnapshot, dim)
            : toCardFormBindingObject(formName, updatedCards, dim);
          const binding = formBindingData.createFormBindingData(payload);
          await formProvider.updateForm(formId, binding);
          refreshedForms++;
        } catch (_) {
          staleIds.push(formId);
        }
      }

      if (staleIds.length > 0 && !this.stopped) {
        const remaining = formIds.filter((id: string) => !staleIds.includes(id));
        await store.put(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(remaining));
        const nextDims: Record<string, string> = {};
        const nextNames: Record<string, string> = {};
        const dimKeys = Object.keys(dims);
        for (let i = 0; i < dimKeys.length; i++) {
          const key = dimKeys[i];
          if (!staleIds.includes(key)) nextDims[key] = dims[key];
        }
        const nameKeys = Object.keys(names);
        for (let i = 0; i < nameKeys.length; i++) {
          const key = nameKeys[i];
          if (!staleIds.includes(key)) nextNames[key] = names[key];
        }
        await store.put(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify(nextDims));
        await store.put(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify(nextNames));
      }

      await store.flush();
    } catch (_) {}
    return refreshedForms;
  }
}
