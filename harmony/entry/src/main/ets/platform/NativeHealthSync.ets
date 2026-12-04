import { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { healthStore } from '@kit.HealthServiceKit';
import { buildHealthKitDailySummary } from '../core/HealthKitBridge';
import type { HealthKitDailySummary, HealthKitSyncState } from '../core/HealthKitBridge';
import type { HealthSummarySnapshot } from '../core/PhoneToolsCatalog';
import { HEALTH_SNAPSHOT_REFRESH_MS, formatDayKey } from '../core/PhoneToolsCatalog';

const HEALTH_SYNC_PREFS: string = 'persona_health_kit_sync';
const OPT_IN_PREFIX: string = 'opt_in:';
const AUTO_WORKOUT_REPORTS_PREFIX: string = 'auto_workout_reports:';
const SNAPSHOT_SUMMARY_KEY: string = 'health:snapshot:summary';
const WATCHED_TYPES_KEY: string = 'health:watch:types';
const WATCHED_SAMPLE_PREFIX: string = 'health:watch:snapshot:';

export interface HealthSnapshotBacking {
  get(key: string): Promise<string>;
  put(key: string, value: string): Promise<void>;
  remove(key: string): Promise<void>;
}

export interface HealthWatchedSampleRecord {
  id: string;
  endMs: number;
  json: Record<string, Object>;
}

export interface HealthWatchedTypeSnapshot {
  asOfMs: number;
  type: string;
  samples: HealthWatchedSampleRecord[];
}

export interface HealthSyncResult {
  state: HealthKitSyncState;
  summary: HealthKitDailySummary | undefined;
}

class NativeHealthSyncController {
  private initializedContext: common.Context | undefined;
  private memoryStore: Map<string, string> = new Map();
  private lastSnapshotRefreshMs: number = 0;

  isCapable(): boolean {
    try {
      return canIUse('SystemCapability.Health.HealthStore') || canIUse('SystemCapability.Health.HealthService');
    } catch (_) {
      return false;
    }
  }

  private prefKey(scope: string): string {
    return OPT_IN_PREFIX + (scope || 'default');
  }

  private workoutReportsKey(scope: string): string {
    return AUTO_WORKOUT_REPORTS_PREFIX + (scope || 'default');
  }

  async isOptedIn(context: common.Context | undefined, scope: string): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      const val = await store.get(this.prefKey(scope), false);
      return val === true;
    } catch (_) {
      return false;
    }
  }

  async setOptIn(context: common.Context | undefined, scope: string, enabled: boolean): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      await store.put(this.prefKey(scope), enabled);
      await store.flush();
      return true;
    } catch (_) {
      return false;
    }
  }

  async isAutoWorkoutReportsEnabled(context: common.Context | undefined, scope: string): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      const val = await store.get(this.workoutReportsKey(scope), false);
      return val === true;
    } catch (_) {
      return false;
    }
  }

  async setAutoWorkoutReportsEnabled(context: common.Context | undefined, scope: string, enabled: boolean): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      await store.put(this.workoutReportsKey(scope), enabled);
      await store.flush();
      return true;
    } catch (_) {
      return false;
    }
  }

  // ---------- Locked-Phone Snapshot & Watch Cache (LocalStore-backed) ----------

  private async readBacking(backing: HealthSnapshotBacking | undefined, key: string): Promise<string> {
    if (backing) {
      try {
        const persisted = await backing.get(key);
        if (persisted) return persisted;
      } catch (_) { }
    }
    return this.memoryStore.get(key) || '';
  }

  private async writeBacking(backing: HealthSnapshotBacking | undefined, key: string, value: string): Promise<void> {
    this.memoryStore.set(key, value);
    if (backing) {
      try { await backing.put(key, value); } catch (_) { }
    }
  }

  private async removeBacking(backing: HealthSnapshotBacking | undefined, key: string): Promise<void> {
    this.memoryStore.delete(key);
    if (backing) {
      try { await backing.remove(key); } catch (_) { }
    }
  }

  resetMemoryCache(): void {
    this.memoryStore.clear();
    this.lastSnapshotRefreshMs = 0;
  }

  async saveSummarySnapshot(backing: HealthSnapshotBacking | undefined, snapshot: HealthSummarySnapshot): Promise<void> {
    await this.writeBacking(backing, SNAPSHOT_SUMMARY_KEY, JSON.stringify(snapshot));
    this.lastSnapshotRefreshMs = snapshot.asOfMs;
  }

  async loadSummarySnapshot(backing: HealthSnapshotBacking | undefined): Promise<HealthSummarySnapshot | undefined> {
    const raw = await this.readBacking(backing, SNAPSHOT_SUMMARY_KEY);
    if (!raw) return undefined;
    try {
      const parsed = JSON.parse(raw) as HealthSummarySnapshot;
      if (!parsed || typeof parsed.asOfMs !== 'number' || !parsed.rows || typeof parsed.rows !== 'object') {
        return undefined;
      }
      return parsed;
    } catch (_) {
      return undefined;
    }
  }

  async saveWatchedTypes(backing: HealthSnapshotBacking | undefined, types: string[]): Promise<void> {
    await this.writeBacking(backing, WATCHED_TYPES_KEY, JSON.stringify(types));
  }

  async loadWatchedTypes(backing: HealthSnapshotBacking | undefined): Promise<string[]> {
    const raw = await this.readBacking(backing, WATCHED_TYPES_KEY);
    if (!raw) return [];
    try {
      const parsed = JSON.parse(raw) as Object;
      if (!Array.isArray(parsed)) return [];
      return (parsed as Object[]).filter((item: Object) => typeof item === 'string') as string[];
    } catch (_) {
      return [];
    }
  }

  async saveWatchedSampleSnapshot(
    backing: HealthSnapshotBacking | undefined,
    typeName: string,
    snapshot: HealthWatchedTypeSnapshot
  ): Promise<void> {
    await this.writeBacking(backing, WATCHED_SAMPLE_PREFIX + typeName, JSON.stringify(snapshot));
  }

  async loadWatchedSampleSnapshot(
    backing: HealthSnapshotBacking | undefined,
    typeName: string
  ): Promise<HealthWatchedTypeSnapshot | undefined> {
    const raw = await this.readBacking(backing, WATCHED_SAMPLE_PREFIX + typeName);
    if (!raw) return undefined;
    try {
      const parsed = JSON.parse(raw) as HealthWatchedTypeSnapshot;
      if (!parsed || typeof parsed.asOfMs !== 'number' || !Array.isArray(parsed.samples)) return undefined;
      return parsed;
    } catch (_) {
      return undefined;
    }
  }

  async removeWatchedSampleSnapshot(backing: HealthSnapshotBacking | undefined, typeName: string): Promise<void> {
    await this.removeBacking(backing, WATCHED_SAMPLE_PREFIX + typeName);
  }

  async refreshLockedSnapshotIfStale(
    context: common.Context | undefined,
    backing: HealthSnapshotBacking | undefined,
    nowMs: number = Date.now()
  ): Promise<boolean> {
    if (!context || !this.isCapable()) return false;
    if (this.lastSnapshotRefreshMs > 0 && nowMs - this.lastSnapshotRefreshMs < HEALTH_SNAPSHOT_REFRESH_MS) {
      return false;
    }
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return false;
      const dailyType = healthStore.samplePointHelper?.dailyActivities?.DATA_TYPE;
      if (!dailyType) return false;
      const startDate = new Date(nowMs);
      startDate.setDate(startDate.getDate() - 89);
      startDate.setHours(0, 0, 0, 0);
      const samples = await healthStore.readData({
        startTime: startDate.getTime(),
        endTime: nowMs,
        samplePointDataType: dailyType
      });
      const rows: Record<string, Record<string, Object>> = {};
      for (const point of samples) {
        const day = formatDayKey(point.startTime || nowMs);
        let row = rows[day];
        if (!row) {
          row = {};
          rows[day] = row;
        }
        const fields = point.fields as Record<string, Object>;
        const stepVal = fields['step'];
        const distVal = fields['distance'];
        const calVal = fields['calorie'];
        if (typeof stepVal === 'number' && Number.isFinite(stepVal)) {
          row['steps'] = (typeof row['steps'] === 'number' ? (row['steps'] as number) : 0) + Math.round(stepVal);
        }
        if (typeof distVal === 'number' && Number.isFinite(distVal)) {
          row['distance'] = Math.round(((typeof row['distance'] === 'number' ? (row['distance'] as number) : 0) + distVal) * 10) / 10;
        }
        if (typeof calVal === 'number' && Number.isFinite(calVal)) {
          row['active_energy'] = Math.round(((typeof row['active_energy'] === 'number' ? (row['active_energy'] as number) : 0) + calVal) * 10) / 10;
        }
      }
      await this.saveSummarySnapshot(backing, {
        asOfMs: nowMs,
        windowDays: 90,
        metrics: ['steps', 'distance', 'active_energy'],
        rows: rows
      });
      return true;
    } catch (_) {
      return false;
    }
  }

  private authRequest(): healthStore.AuthorizationRequest | undefined {
    try {
      const dailyType = healthStore.samplePointHelper?.dailyActivities?.DATA_TYPE;
      const workoutType = healthStore.exerciseSequenceHelper?.DATA_TYPE;
      const readTypes: healthStore.DataType[] = [];
      if (dailyType && typeof dailyType.id === 'number') readTypes.push(dailyType);
      if (workoutType && typeof workoutType.id === 'number') readTypes.push(workoutType);
      if (readTypes.length === 0) return undefined;
      return { readDataTypes: readTypes, writeDataTypes: [] };
    } catch (_) {
      return undefined;
    }
  }

  async ensureInitialized(context: common.Context): Promise<boolean> {
    if (!this.isCapable()) return false;
    try {
      if (this.initializedContext !== context && typeof healthStore.init === 'function') {
        await healthStore.init(context);
        this.initializedContext = context;
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  async checkStatus(context: common.Context | undefined): Promise<HealthKitSyncState> {
    if (!context || !this.isCapable()) return 'unavailable';
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return 'unavailable';
      const request = this.authRequest();
      if (!request) return 'unavailable';
      const response = await healthStore.getAuthorizations(request);
      const granted = response?.readDataTypes;
      if (!Array.isArray(granted) || granted.length === 0) return 'unauthorized';
      return 'ready';
    } catch (_) {
      return 'unavailable';
    }
  }

  async requestAuthorization(context: common.UIAbilityContext | undefined): Promise<HealthKitSyncState> {
    if (!context || !this.isCapable()) return 'unavailable';
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return 'unavailable';
      const request = this.authRequest();
      if (!request) return 'unavailable';
      const response = await healthStore.requestAuthorizations(context, request);
      const granted = response?.readDataTypes;
      if (!Array.isArray(granted) || granted.length === 0) return 'unauthorized';
      return 'ready';
    } catch (_) {
      return 'unavailable';
    }
  }

  async syncDailySummary(context: common.UIAbilityContext | undefined, waterMl: number = 0, proteinGrams: number = 0): Promise<HealthSyncResult> {
    if (!context || !this.isCapable()) {
      return { state: 'unavailable', summary: undefined };
    }
    try {
      const status = await this.checkStatus(context);
      if (status !== 'ready') {
        const authStatus = status === 'unauthorized' ? await this.requestAuthorization(context) : status;
        if (authStatus !== 'ready') {
          return { state: authStatus, summary: undefined };
        }
      }
      const dailyType = healthStore.samplePointHelper?.dailyActivities?.DATA_TYPE;
      const workoutType = healthStore.exerciseSequenceHelper?.DATA_TYPE;
      if (!dailyType) return { state: 'unavailable', summary: undefined };

      const now = Date.now();
      const startOfDay = new Date(now);
      startOfDay.setHours(0, 0, 0, 0);
      const startTime = startOfDay.getTime();

      let steps = 0;
      let calories = 0;
      let workoutCount = 0;
      let activeMinutes = 0;

      const sampleReq: healthStore.SamplePointReadRequest = {
        startTime: startTime,
        endTime: now,
        samplePointDataType: dailyType
      };
      const samples = await healthStore.readData(sampleReq);
      for (const point of samples) {
        const fields = point.fields as Record<string, Object>;
        const stepVal = fields['step'];
        const calVal = fields['calorie'];
        if (typeof stepVal === 'number' && Number.isFinite(stepVal)) steps += stepVal;
        if (typeof calVal === 'number' && Number.isFinite(calVal)) calories += calVal;
      }

      if (workoutType) {
        try {
          const workoutReq: healthStore.ExerciseSequenceReadRequest = {
            startTime: startTime,
            endTime: now,
            exerciseType: workoutType
          };
          const workouts = await healthStore.readData(workoutReq);
          workoutCount = workouts.length;
          for (const item of workouts) {
            const dur = typeof item.duration === 'number' && item.duration > 0
              ? item.duration
              : Math.max(0, item.endTime - item.startTime);
            activeMinutes += Math.round(dur / 60000);
          }
        } catch (_) {}
      }

      return {
        state: 'ready',
        summary: buildHealthKitDailySummary({
          steps: steps,
          calories: calories,
          activeMinutes: activeMinutes,
          workoutCount: workoutCount,
          waterMl: waterMl,
          proteinGrams: proteinGrams,
          updatedAt: now
        })
      };
    } catch (_) {
      return { state: 'unavailable', summary: undefined };
    }
  }

  async saveDailySample(context: common.Context | undefined, sample: healthStore.SamplePoint): Promise<boolean> {
    if (!context || !this.isCapable()) return false;
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return false;
      await healthStore.saveData(sample);
      return true;
    } catch (_) {
      return false;
    }
  }
}

export const nativeHealthSync = new NativeHealthSyncController();
