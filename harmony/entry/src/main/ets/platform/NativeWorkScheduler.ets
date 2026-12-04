import { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { workScheduler } from '@kit.BackgroundTasksKit';
import {
  WIDGET_STORE_LAST_BG_REFRESH_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_RECONCILE_FLAG_KEY
} from '../core/WidgetCards';

export const WIDGET_REFRESH_WORK_ID: number = 2901;
export const WORK_SCHEDULER_ABILITY_NAME: string = 'PersonaWorkSchedulerAbility';
export const MIN_WORK_SCHEDULER_CYCLE_MS: number = 20 * 60 * 1000;
export const DEFAULT_WORK_SCHEDULER_CYCLE_MS: number = 30 * 60 * 1000;

export interface ReconcileResumeFlag {
  pendingCount: number;
  flaggedAt: number;
  reason: string;
}

function resolveBundleName(context: common.Context | undefined): string {
  try {
    const name = context?.applicationInfo?.name;
    if (typeof name === 'string' && name.trim().length > 0) {
      return name.trim();
    }
  } catch (_) {}
  return 'com.example.persona.harmony';
}

export function isWorkSchedulerSupported(): boolean {
  try {
    return canIUse('SystemCapability.ResourceSchedule.WorkScheduler');
  } catch (_) {
    return false;
  }
}

export function buildWidgetRefreshWorkInfo(
  context: common.Context | undefined,
  cycleMs: number = DEFAULT_WORK_SCHEDULER_CYCLE_MS
): workScheduler.WorkInfo {
  const safeCycle = Number.isFinite(cycleMs)
    ? Math.max(MIN_WORK_SCHEDULER_CYCLE_MS, Math.floor(cycleMs))
    : DEFAULT_WORK_SCHEDULER_CYCLE_MS;
  return {
    workId: WIDGET_REFRESH_WORK_ID,
    bundleName: resolveBundleName(context),
    abilityName: WORK_SCHEDULER_ABILITY_NAME,
    networkType: workScheduler.NetworkType.NETWORK_TYPE_ANY,
    isRepeat: true,
    isPersisted: true,
    repeatCycleTime: safeCycle
  };
}

/**
 * Guarded wrapper around `@kit.BackgroundTasksKit` `workScheduler` for periodic widget
 * snapshot refresh and stale `'unknown'` mutation flagging across background suspensions.
 */
export class NativeWorkSchedulerController {
  private scheduled: boolean = false;

  get isScheduled(): boolean {
    return this.scheduled;
  }

  schedulePeriodicRefresh(
    context: common.Context,
    cycleMs: number = DEFAULT_WORK_SCHEDULER_CYCLE_MS
  ): boolean {
    if (!isWorkSchedulerSupported()) return false;
    const workInfo = buildWidgetRefreshWorkInfo(context, cycleMs);
    try {
      workScheduler.startWork(workInfo);
      this.scheduled = true;
      return true;
    } catch (_) {
      return false;
    }
  }

  cancelPeriodicRefresh(context: common.Context): boolean {
    this.scheduled = false;
    if (!isWorkSchedulerSupported()) return false;
    const workInfo = buildWidgetRefreshWorkInfo(context);
    try {
      workScheduler.stopWork(workInfo, true);
      return true;
    } catch (_) {
      try {
        workScheduler.stopAndClearWorks();
        return true;
      } catch (_inner) {
        return false;
      }
    }
  }

  async flagReconcileNeededOnResume(
    context: common.Context,
    pendingCount: number,
    reason: string = 'work_scheduler'
  ): Promise<void> {
    const safeCount = Number.isFinite(pendingCount) ? Math.max(0, Math.floor(pendingCount)) : 0;
    try {
      const store = await preferences.getPreferences(context, WIDGET_STORE_NAME);
      const payload: ReconcileResumeFlag = {
        pendingCount: safeCount,
        flaggedAt: Date.now(),
        reason: reason
      };
      await store.put(WIDGET_STORE_RECONCILE_FLAG_KEY, JSON.stringify(payload));
      await store.put(WIDGET_STORE_LAST_BG_REFRESH_KEY, String(payload.flaggedAt));
      await store.flush();
    } catch (_) {}
  }

  async consumeReconcileNeededOnResume(context: common.Context): Promise<ReconcileResumeFlag | undefined> {
    try {
      const store = await preferences.getPreferences(context, WIDGET_STORE_NAME);
      const raw = store.getSync(WIDGET_STORE_RECONCILE_FLAG_KEY, '') as string;
      if (!raw) return undefined;
      await store.put(WIDGET_STORE_RECONCILE_FLAG_KEY, '');
      await store.flush();
      const parsed = JSON.parse(raw) as Object;
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
      const rec = parsed as Record<string, Object>;
      const pendingCount = typeof rec['pendingCount'] === 'number' && Number.isFinite(rec['pendingCount'])
        ? Math.max(0, Math.floor(rec['pendingCount']))
        : 0;
      const flaggedAt = typeof rec['flaggedAt'] === 'number' && Number.isFinite(rec['flaggedAt'])
        ? Math.max(0, Math.floor(rec['flaggedAt']))
        : 0;
      const reason = typeof rec['reason'] === 'string' ? rec['reason'] : 'work_scheduler';
      return {
        pendingCount: pendingCount,
        flaggedAt: flaggedAt,
        reason: reason
      };
    } catch (_) {
      return undefined;
    }
  }

  async clearOnForget(_hubId: string, context: common.Context): Promise<void> {
    this.cancelPeriodicRefresh(context);
    try {
      const store = await preferences.getPreferences(context, WIDGET_STORE_NAME);
      await store.put(WIDGET_STORE_RECONCILE_FLAG_KEY, '');
      await store.flush();
    } catch (_) {}
  }
}

export const nativeWorkScheduler: NativeWorkSchedulerController = new NativeWorkSchedulerController();

export function cancelWorkSchedulerOnForget(hubId: string, context: common.Context): Promise<void> {
  return nativeWorkScheduler.clearOnForget(hubId, context);
}
