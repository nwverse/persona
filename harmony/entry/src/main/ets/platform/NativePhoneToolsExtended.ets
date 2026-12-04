import { bundleManager, common, Want, wantAgent } from '@kit.AbilityKit';
import { dataSharePredicates } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { avSession } from '@kit.AVSessionKit';
import { reminderAgentManager } from '@kit.BackgroundTasksKit';
import { screenLock } from '@kit.BasicServicesKit';
import { fileIo } from '@kit.CoreFileKit';
import { healthStore } from '@kit.HealthServiceKit';
import { image } from '@kit.ImageKit';
import { geoLocationManager } from '@kit.LocationKit';
import { mapCommon, navi, petalMaps, site } from '@kit.MapKit';
import { photoAccessHelper } from '@kit.MediaLibraryKit';
import { notificationManager } from '@kit.NotificationKit';
import { call } from '@kit.TelephonyKit';
import { Wire } from '../models/Wire';
import type { NativePhoneWritePlan } from './NativePhoneWrites';
import type { HealthSnapshotBacking, HealthWatchedSampleRecord } from './NativeHealthSync';
import { nativeHealthSync } from './NativeHealthSync';
import { NativeVisionTools } from './NativeVisionTools';
import type {
  HealthCatalogEntry,
  LatLngPoint,
  WorkoutDistanceSample,
  WorkoutHeartRateSample
} from '../core/PhoneToolsCatalog';
import {
  buildLockedHealthSummaryResponse,
  canonicalWorkoutActivity,
  computeWorkoutHeartRates,
  computeWorkoutSplits,
  formatDayKey,
  haversineMeters,
  HEALTH_SUMMARY_METRICS,
  HEALTH_TYPE_CATALOG,
  HEALTH_WATCH_MAX_SAMPLES,
  HEALTH_WATCH_MAX_TYPES,
  HEALTH_WATCH_WINDOW_DAYS,
  mediaSearchUrl,
  parseCallRequest,
  parseMapsDestination,
  parseMapsRouteStart,
  parseMessageDraft,
  parseStrictIsoDate,
  simplifyRoutePolyline,
  SYSCAP_AVSESSION_CORE,
  SYSCAP_CONTACTS_APP,
  SYSCAP_HEALTH_STORE,
  SYSCAP_MAP_CORE,
  SYSCAP_PHOTOS,
  SYSCAP_REMINDER_AGENT,
  SYSCAP_TELEPHONY_CALL,
  validateHealthWriteSample,
  WORKOUT_ACTIVITY_NAMES,
  workoutDisplayName
} from '../core/PhoneToolsCatalog';

export interface ExtendedToolResult {
  content: Array<Record<string, Object>>;
  is_error: boolean;
}

const DEVICE_LOCKED_MESSAGE: string =
  'Device is locked and no health snapshot exists yet (device_locked): unlock the phone and open Persona once, then retry.';

const NOTIFY_ID_BASE: number = 0x52000000;
let notifySequence: number = 1;

function textResult(text: string, isError: boolean = false): ExtendedToolResult {
  return { content: [Wire.payload(['type', 'text'], ['text', text])], is_error: isError };
}

function jsonResult(value: Object): ExtendedToolResult {
  return textResult(JSON.stringify(value), false);
}

function optionalText(args: Record<string, Object>, key: string): string {
  const value = args[key];
  return typeof value === 'string' ? (value as string).trim() : '';
}

function intArg(args: Record<string, Object>, key: string, fallback: number, min: number, max: number): number {
  const value = args[key];
  return typeof value === 'number' && Number.isFinite(value)
    ? Math.min(max, Math.max(min, Math.round(value)))
    : fallback;
}

function safeCanIUse(syscap: string): boolean {
  try {
    return canIUse(syscap);
  } catch (_) {
    return false;
  }
}

export async function isDeviceScreenLocked(): Promise<boolean> {
  try {
    if (safeCanIUse('SystemCapability.MiscServices.ScreenLock') && typeof screenLock.isScreenLocked === 'function') {
      return await screenLock.isScreenLocked();
    }
  } catch (_) { }
  return false;
}

// ============================================================================
// 1. Health & Workouts (9 tools via @kit.HealthServiceKit + LocalStore cache)
// ============================================================================

interface HealthSourceBucket {
  name: string;
  types: string[];
}

function formatHealthLocalDate(epochMs: number): string {
  const d = new Date(epochMs);
  const mm = String(d.getMonth() + 1).padStart(2, '0');
  const dd = String(d.getDate()).padStart(2, '0');
  return mm + '/' + dd + '/' + String(d.getFullYear());
}

function formatHealthTimeZone(epochMs: number): string {
  const offsetMin = -new Date(epochMs).getTimezoneOffset();
  const sign = offsetMin >= 0 ? '+' : '-';
  const abs = Math.abs(offsetMin);
  return sign + String(Math.floor(abs / 60)).padStart(2, '0') + String(abs % 60).padStart(2, '0');
}

function resolveHealthDataType(helperKey: string): healthStore.DataType | undefined {
  try {
    if (helperKey === 'exerciseSequence') return healthStore.exerciseSequenceHelper.DATA_TYPE;
    if (helperKey === 'sleepRecord') return healthStore.healthSequenceHelper.sleepRecord.DATA_TYPE;
    switch (helperKey) {
      case 'dailyActivities': return healthStore.samplePointHelper.dailyActivities.DATA_TYPE;
      case 'heartRate': return healthStore.samplePointHelper.heartRate.DATA_TYPE;
      case 'restingHeartRate': return healthStore.samplePointHelper.restingHeartRate.DATA_TYPE;
      case 'heartRateVariability': return healthStore.samplePointHelper.heartRateVariability.DATA_TYPE;
      case 'bloodOxygenSaturation': return healthStore.samplePointHelper.bloodOxygenSaturation.DATA_TYPE;
      case 'bodyTemperature': return healthStore.samplePointHelper.bodyTemperature.DATA_TYPE;
      case 'skinTemperature': return healthStore.samplePointHelper.skinTemperature.DATA_TYPE;
      case 'height': return healthStore.samplePointHelper.height.DATA_TYPE;
      case 'weight': return healthStore.samplePointHelper.weight.DATA_TYPE;
      case 'stress': return healthStore.samplePointHelper.stress.DATA_TYPE;
      case 'bloodPressure': return healthStore.samplePointHelper.bloodPressure.DATA_TYPE;
      default: return undefined;
    }
  } catch (_) {
    return undefined;
  }
}

function findHealthEntry(name: string): HealthCatalogEntry | undefined {
  const key = name.trim().toLowerCase();
  return HEALTH_TYPE_CATALOG.find((item: HealthCatalogEntry) => item.name === key || item.identifier.toLowerCase() === key);
}

async function queryHealthAccessMap(
  context: common.Context,
  entries: HealthCatalogEntry[]
): Promise<Map<string, string>> {
  const result: Map<string, string> = new Map();
  const dataTypes: healthStore.DataType[] = [];
  const typeByEntry: Map<string, number> = new Map();
  for (const entry of entries) {
    const dt = resolveHealthDataType(entry.helperKey);
    if (dt && typeof dt.id === 'number') {
      typeByEntry.set(entry.name, dt.id);
      if (!dataTypes.some((item: healthStore.DataType) => item.id === dt.id)) {
        dataTypes.push(dt);
      }
    } else {
      result.set(entry.name, 'unsupported');
    }
  }
  if (dataTypes.length === 0) return result;
  try {
    await nativeHealthSync.ensureInitialized(context);
    const auth = await healthStore.getAuthorizations({ readDataTypes: dataTypes, writeDataTypes: [] });
    const grantedIds = new Set<number>((auth?.readDataTypes || []).map((t: healthStore.DataType) => t.id));
    for (const entry of entries) {
      if (result.has(entry.name)) continue;
      const id = typeByEntry.get(entry.name);
      result.set(entry.name, id !== undefined && grantedIds.has(id) ? 'granted' : 'not_granted');
    }
  } catch (_) {
    for (const entry of entries) {
      if (!result.has(entry.name)) result.set(entry.name, 'unknown');
    }
  }
  return result;
}

export async function runHealthSummary(
  context: common.UIAbilityContext | undefined,
  backing: HealthSnapshotBacking | undefined,
  args: Record<string, Object>,
  deviceLocked: boolean
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const days = intArg(args, 'days', 7, 1, 90);
  const requested: string[] = [];
  if (Array.isArray(args['metrics'])) {
    for (const item of args['metrics'] as Object[]) {
      if (typeof item !== 'string') continue;
      const metric = item.trim();
      if (!HEALTH_SUMMARY_METRICS.includes(metric)) {
        return textResult('unknown metric "' + metric + '"; use one of ' + HEALTH_SUMMARY_METRICS.join(', '), true);
      }
      if (!requested.includes(metric)) requested.push(metric);
    }
  }
  if (requested.length === 0) requested.push('steps');

  const nowMs = Date.now();
  if (deviceLocked) {
    const snap = await nativeHealthSync.loadSummarySnapshot(backing);
    const answer = buildLockedHealthSummaryResponse(snap, requested, days, nowMs);
    if (answer) return jsonResult(answer);
    return textResult(DEVICE_LOCKED_MESSAGE, true);
  }

  try {
    await nativeHealthSync.ensureInitialized(context);
    const endDate = new Date(nowMs);
    const startDate = new Date(endDate.getFullYear(), endDate.getMonth(), endDate.getDate() - (days - 1));
    const startMs = startDate.getTime();
    const byDay: Record<string, Record<string, Object>> = {};
    const ensureDay = (day: string): Record<string, Object> => {
      if (!byDay[day]) byDay[day] = {};
      return byDay[day];
    };

    const needsDaily = requested.some((m: string) => m === 'steps' || m === 'distance' || m === 'active_energy');
    if (needsDaily) {
      const dailyType = resolveHealthDataType('dailyActivities');
      if (dailyType) {
        const points = await healthStore.readData({ startTime: startMs, endTime: nowMs, samplePointDataType: dailyType });
        for (const pt of points) {
          const day = formatDayKey(pt.startTime || nowMs);
          const row = ensureDay(day);
          const fields = pt.fields as Record<string, Object>;
          if (requested.includes('steps') && typeof fields['step'] === 'number') {
            row['steps'] = (typeof row['steps'] === 'number' ? (row['steps'] as number) : 0) + Math.round(fields['step'] as number);
          }
          if (requested.includes('distance') && typeof fields['distance'] === 'number') {
            row['distance'] = Math.round(((typeof row['distance'] === 'number' ? (row['distance'] as number) : 0) + (fields['distance'] as number)) * 10) / 10;
          }
          if (requested.includes('active_energy') && typeof fields['calorie'] === 'number') {
            row['active_energy'] = Math.round(((typeof row['active_energy'] === 'number' ? (row['active_energy'] as number) : 0) + (fields['calorie'] as number)) * 10) / 10;
          }
        }
      }
    }

    if (requested.includes('heart_rate')) {
      const hrType = resolveHealthDataType('heartRate');
      if (hrType) {
        const points = await healthStore.readData({ startTime: startMs, endTime: nowMs, samplePointDataType: hrType });
        const buckets: Map<string, number[]> = new Map();
        for (const pt of points) {
          const bpm = (pt.fields as Record<string, Object>)['heartRate'] ?? (pt.fields as Record<string, Object>)['bpm'];
          if (typeof bpm === 'number' && Number.isFinite(bpm) && bpm > 0) {
            const day = formatDayKey(pt.startTime || nowMs);
            const arr = buckets.get(day) || [];
            arr.push(bpm);
            buckets.set(day, arr);
          }
        }
        buckets.forEach((vals: number[], day: string) => {
          const avg = Math.round((vals.reduce((a: number, b: number) => a + b, 0) / vals.length) * 10) / 10;
          const minV = Math.round(Math.min(...vals) * 10) / 10;
          const maxV = Math.round(Math.max(...vals) * 10) / 10;
          ensureDay(day)['heart_rate'] = Wire.payload(['average', 'min', 'max'], [avg, minV, maxV]);
        });
      }
    }

    if (requested.includes('resting_heart_rate')) {
      const rhrType = resolveHealthDataType('restingHeartRate');
      if (rhrType) {
        const points = await healthStore.readData({ startTime: startMs, endTime: nowMs, samplePointDataType: rhrType });
        const buckets: Map<string, number[]> = new Map();
        for (const pt of points) {
          const bpm = (pt.fields as Record<string, Object>)['restingHeartRate'] ?? (pt.fields as Record<string, Object>)['heartRate'];
          if (typeof bpm === 'number' && Number.isFinite(bpm) && bpm > 0) {
            const day = formatDayKey(pt.startTime || nowMs);
            const arr = buckets.get(day) || [];
            arr.push(bpm);
            buckets.set(day, arr);
          }
        }
        buckets.forEach((vals: number[], day: string) => {
          ensureDay(day)['resting_heart_rate'] = Math.round((vals.reduce((a: number, b: number) => a + b, 0) / vals.length) * 10) / 10;
        });
      }
    }

    if (requested.includes('weight')) {
      const weightType = resolveHealthDataType('weight');
      if (weightType) {
        const points = await healthStore.readData({ startTime: startMs, endTime: nowMs, samplePointDataType: weightType });
        for (const pt of points) {
          const w = (pt.fields as Record<string, Object>)['bodyWeight'] ?? (pt.fields as Record<string, Object>)['weight'];
          if (typeof w === 'number' && Number.isFinite(w) && w > 0) {
            ensureDay(formatDayKey(pt.startTime || nowMs))['weight'] = Math.round(w * 10) / 10;
          }
        }
      }
    }

    if (requested.includes('sleep')) {
      const sleepType = resolveHealthDataType('sleepRecord');
      if (sleepType) {
        const sequences = await healthStore.readData({ startTime: startMs, endTime: nowMs, healthSequenceDataType: sleepType });
        for (const seq of sequences) {
          const day = formatDayKey(seq.endTime || seq.startTime || nowMs);
          const summaries = (seq.summaries || {}) as Record<string, Object>;
          const mins = typeof summaries['allSleepTime'] === 'number'
            ? (summaries['allSleepTime'] as number)
            : Math.max(0, (seq.endTime - seq.startTime) / 60000);
          const hours = Math.round((mins / 60) * 10) / 10;
          if (hours > 0) {
            const row = ensureDay(day);
            row['sleep'] = Math.round(((typeof row['sleep'] === 'number' ? (row['sleep'] as number) : 0) + hours) * 10) / 10;
          }
        }
      }
    }

    // Persist snapshot cache for locked-phone queries without blocking live accuracy.
    await nativeHealthSync.saveSummarySnapshot(backing, {
      asOfMs: nowMs,
      windowDays: days,
      metrics: requested.slice(),
      rows: byDay
    });

    const daysSorted = Object.keys(byDay).sort();
    const dataRows: Record<string, Object>[] = daysSorted.map((day: string): Record<string, Object> => {
      const row: Record<string, Object> = Wire.payload(['date'], [day]);
      const src = byDay[day];
      for (const k of Object.keys(src)) row[k] = src[k];
      return row;
    });

    return jsonResult(Wire.payload(
      ['start', 'end', 'days', 'metrics', 'data', 'source'],
      [startDate.toISOString(), endDate.toISOString(), days, requested, dataRows, 'live']
    ));
  } catch (error) {
    // Fallback to cached snapshot if health DB became locked mid-query
    const snap = await nativeHealthSync.loadSummarySnapshot(backing);
    const answer = buildLockedHealthSummaryResponse(snap, requested, days, nowMs);
    if (answer) return jsonResult(answer);
    return textResult('Health summary failed: ' + (error as Error).message, true);
  }
}

export async function prepareHealthWritePlan(
  context: common.UIAbilityContext,
  args: Record<string, Object>
): Promise<NativePhoneWritePlan> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE)) throw new Error('Health Service Kit is unavailable on this device.');
  const sample = validateHealthWriteSample(args, Date.now());
  const after = Wire.payload(['metric', 'start', 'end'], [sample.metric, sample.startIso, sample.endIso]);
  if (sample.value !== undefined) after['value'] = sample.value;
  if (sample.unit) after['unit'] = sample.unit;

  return {
    before: Wire.payload([], []),
    after: after,
    execute: async (admit: () => boolean): Promise<Record<string, Object>> => {
      if (!admit()) throw new Error('phone_action_cancelled');
      await nativeHealthSync.ensureInitialized(context);
      const id = util.generateRandomUUID();
      if (sample.metric === 'sleep') {
        const sleepType = resolveHealthDataType('sleepRecord');
        if (!sleepType) throw new Error('This device cannot save sleep records.');
        const sleepSummaries: Record<string, healthStore.HealthValueType> = {};
        sleepSummaries['allSleepTime'] = Math.max(1, Math.round((sample.endMs - sample.startMs) / 60000));
        const sleepSeq: healthStore.HealthSequence = {
          dataType: sleepType,
          dataSourceId: 'persona',
          localDate: formatHealthLocalDate(sample.startMs),
          startTime: sample.startMs,
          endTime: sample.endMs,
          timeZone: formatHealthTimeZone(sample.startMs),
          modifiedTime: Date.now(),
          summaries: sleepSummaries
        };
        if (!admit()) throw new Error('phone_action_cancelled');
        await healthStore.saveData(sleepSeq);
      } else {
        const helperKey = sample.metric === 'weight' ? 'weight' : 'dailyActivities';
        const dataType = resolveHealthDataType(helperKey);
        if (!dataType) throw new Error('This device cannot save ' + sample.metric + '.');
        const fields: Record<string, healthStore.HealthValueType> = {};
        if (sample.metric === 'steps') fields['step'] = sample.value || 0;
        else if (sample.metric === 'distance') fields['distance'] = sample.value || 0;
        else if (sample.metric === 'active_energy') fields['calorie'] = sample.value || 0;
        else if (sample.metric === 'weight') fields['bodyWeight'] = sample.value || 0;
        const point: healthStore.SamplePoint = {
          dataType: dataType,
          dataSourceId: 'persona',
          localDate: formatHealthLocalDate(sample.startMs),
          startTime: sample.startMs,
          endTime: sample.endMs,
          timeZone: formatHealthTimeZone(sample.startMs),
          modifiedTime: Date.now(),
          fields: fields
        };
        if (!admit()) throw new Error('phone_action_cancelled');
        await healthStore.saveData(point);
      }
      const receipt = Wire.payload(['saved', 'id', 'metric', 'start', 'end'], [true, id, sample.metric, sample.startIso, sample.endIso]);
      if (sample.value !== undefined) receipt['value'] = sample.value;
      if (sample.unit) receipt['unit'] = sample.unit;
      return receipt;
    }
  };
}

export async function runHealthTypes(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const kindFilter = optionalText(args, 'kind').toLowerCase();
  const validKinds = ['quantity', 'category', 'workout', 'correlation', 'activity_summary'];
  if (kindFilter && !validKinds.includes(kindFilter)) {
    return textResult('unknown kind "' + kindFilter + '"; use one of ' + validKinds.join(', '), true);
  }
  const filtered = kindFilter
    ? HEALTH_TYPE_CATALOG.filter((e: HealthCatalogEntry) => e.kind === kindFilter)
    : HEALTH_TYPE_CATALOG;
  const accessMap = await queryHealthAccessMap(context, filtered);
  const rows: Record<string, Object>[] = filtered.map((entry: HealthCatalogEntry): Record<string, Object> => {
    const row = Wire.payload(
      ['type', 'identifier', 'kind', 'access'],
      [entry.name, entry.identifier, entry.kind, accessMap.get(entry.name) || 'unknown']
    );
    if (entry.unit) row['unit'] = entry.unit;
    return row;
  });
  return jsonResult(Wire.payload(
    ['types', 'count', 'note'],
    [rows, rows.length, 'Health data goes only to the hub that asked and is not written to logs.']
  ));
}

function encodeSamplePointRow(entry: HealthCatalogEntry, pt: healthStore.SamplePoint, index: number): HealthWatchedSampleRecord {
  const fields = (pt.fields || {}) as Record<string, Object>;
  const id = entry.name + ':' + String(pt.startTime || 0) + ':' + String(pt.endTime || 0) + ':' + String(index);
  const row = Wire.payload(
    ['id', 'start', 'end', 'fields'],
    [id, new Date(pt.startTime || 0).toISOString(), new Date(pt.endTime || pt.startTime || 0).toISOString(), fields]
  );
  if (entry.unit) row['unit'] = entry.unit;
  // Extract primary scalar value for convenience parity with Apple Health sample shape
  let value: number | undefined = undefined;
  if (entry.name === 'step_count' && typeof fields['step'] === 'number') value = fields['step'] as number;
  else if (entry.name === 'distance_walking_running' && typeof fields['distance'] === 'number') value = fields['distance'] as number;
  else if (entry.name === 'active_energy_burned' && typeof fields['calorie'] === 'number') value = fields['calorie'] as number;
  else if (entry.name === 'heart_rate' && typeof fields['heartRate'] === 'number') value = fields['heartRate'] as number;
  else if (entry.name === 'resting_heart_rate' && typeof fields['restingHeartRate'] === 'number') value = fields['restingHeartRate'] as number;
  else if (entry.name === 'body_mass' && typeof fields['bodyWeight'] === 'number') value = fields['bodyWeight'] as number;
  if (value !== undefined) row['value'] = value;
  const sourceId = typeof pt.dataSourceId === 'string' ? pt.dataSourceId.trim() : '';
  if (sourceId) {
    row['source'] = Wire.payload(['name', 'bundle_id'], [sourceId, sourceId]);
  }
  return { id: id, endMs: pt.endTime || pt.startTime || 0, json: row };
}

async function readLiveHealthSamplesForEntry(
  context: common.Context,
  entry: HealthCatalogEntry,
  startMs: number,
  endMs: number
): Promise<HealthWatchedSampleRecord[]> {
  await nativeHealthSync.ensureInitialized(context);
  const dt = resolveHealthDataType(entry.helperKey);
  if (!dt) return [];
  if (entry.kind === 'workout') {
    const seqs = await healthStore.readData({ startTime: startMs, endTime: endMs, exerciseType: dt });
    return seqs.map((seq: healthStore.ExerciseSequence, i: number): HealthWatchedSampleRecord => {
      const id = 'workout:' + String(seq.startTime) + ':' + String(seq.endTime) + ':' + String(i);
      const row = Wire.payload(
        ['id', 'start', 'end', 'activity', 'duration'],
        [
          id,
          new Date(seq.startTime).toISOString(),
          new Date(seq.endTime).toISOString(),
          workoutDisplayName(canonicalWorkoutActivity(seq.exerciseType?.id ?? 0)),
          Math.round((seq.duration || Math.max(0, seq.endTime - seq.startTime)) / 1000)
        ]
      );
      return { id: id, endMs: seq.endTime || seq.startTime, json: row };
    });
  }
  if (entry.helperKey === 'sleepRecord') {
    const seqs = await healthStore.readData({ startTime: startMs, endTime: endMs, healthSequenceDataType: dt });
    return seqs.map((seq: healthStore.HealthSequence, i: number): HealthWatchedSampleRecord => {
      const id = 'sleep:' + String(seq.startTime) + ':' + String(seq.endTime) + ':' + String(i);
      const row = Wire.payload(
        ['id', 'start', 'end', 'summaries'],
        [id, new Date(seq.startTime).toISOString(), new Date(seq.endTime).toISOString(), (seq.summaries || {}) as Object]
      );
      return { id: id, endMs: seq.endTime || seq.startTime, json: row };
    });
  }
  const points = await healthStore.readData({ startTime: startMs, endTime: endMs, samplePointDataType: dt });
  return points.map((pt: healthStore.SamplePoint, i: number): HealthWatchedSampleRecord => encodeSamplePointRow(entry, pt, i));
}

function parseAnchorOffset(anchor: string): number {
  if (!anchor) return 0;
  if (anchor.startsWith('s1.')) {
    const parsed = Number(anchor.slice(3));
    if (Number.isInteger(parsed) && parsed >= 0) return parsed;
  }
  throw new Error('anchor is not one this phone returned; leave it out to start from the beginning.');
}

export async function runHealthSamples(
  context: common.UIAbilityContext | undefined,
  backing: HealthSnapshotBacking | undefined,
  args: Record<string, Object>,
  deviceLocked: boolean
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const typeRaw = optionalText(args, 'type');
  if (!typeRaw) return textResult('type is required: a type name from phone_health_types.', true);
  const entry = findHealthEntry(typeRaw);
  if (!entry) return textResult('unknown health type "' + typeRaw + '"; call phone_health_types for the names.', true);

  const nowMs = Date.now();
  const startRaw = optionalText(args, 'start');
  const endRaw = optionalText(args, 'end');
  const startMs = startRaw ? parseStrictIsoDate(startRaw) : nowMs - 7 * 86400000;
  const endMs = endRaw ? parseStrictIsoDate(endRaw) : nowMs;
  if (endMs <= startMs) return textResult('end must be after start.', true);
  const limit = intArg(args, 'limit', 100, 1, 500);
  const anchorArg = optionalText(args, 'anchor');
  const offset = parseAnchorOffset(anchorArg);

  const serveFromSnapshot = async (): Promise<ExtendedToolResult> => {
    const snap = await nativeHealthSync.loadWatchedSampleSnapshot(backing, entry.name);
    if (!snap) {
      return jsonResult(Wire.payload(
        ['type', 'identifier', 'kind', 'start', 'status', 'samples', 'note'],
        [entry.name, entry.identifier, entry.kind, new Date(startMs).toISOString(), 'device_locked', [], DEVICE_LOCKED_MESSAGE]
      ));
    }
    const filtered = snap.samples.filter((s: HealthWatchedSampleRecord) => s.endMs >= startMs && s.endMs <= endMs);
    const page = filtered.slice(offset, offset + limit);
    const more = offset + page.length < filtered.length;
    const out = Wire.payload(
      ['type', 'identifier', 'kind', 'start', 'samples', 'deleted', 'more', 'source', 'as_of'],
      [entry.name, entry.identifier, entry.kind, new Date(startMs).toISOString(), page.map((s: HealthWatchedSampleRecord) => s.json), [], more, 'snapshot', new Date(snap.asOfMs).toISOString()]
    );
    if (endRaw) out['end'] = new Date(endMs).toISOString();
    if (more) out['anchor'] = 's1.' + String(offset + page.length);
    return jsonResult(out);
  };

  if (deviceLocked) return await serveFromSnapshot();

  try {
    const all = await readLiveHealthSamplesForEntry(context, entry, startMs, endMs);
    const page = all.slice(offset, offset + limit);
    const more = offset + page.length < all.length;
    const accessMap = await queryHealthAccessMap(context, [entry]);
    const out = Wire.payload(
      ['type', 'identifier', 'kind', 'start', 'access', 'samples', 'deleted', 'more', 'source'],
      [
        entry.name,
        entry.identifier,
        entry.kind,
        new Date(startMs).toISOString(),
        accessMap.get(entry.name) || 'unknown',
        page.map((s: HealthWatchedSampleRecord) => s.json),
        [],
        more,
        'live'
      ]
    );
    if (endRaw) out['end'] = new Date(endMs).toISOString();
    if (entry.unit) out['unit'] = entry.unit;
    if (more) out['anchor'] = 's1.' + String(offset + page.length);
    return jsonResult(out);
  } catch (_) {
    return await serveFromSnapshot();
  }
}

export async function runHealthSources(
  context: common.UIAbilityContext | undefined,
  backing: HealthSnapshotBacking | undefined,
  args: Record<string, Object>,
  deviceLocked: boolean
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const days = intArg(args, 'days', 30, 1, 3650);
  const typeRaw = optionalText(args, 'type');
  let only: HealthCatalogEntry | undefined = undefined;
  if (typeRaw) {
    only = findHealthEntry(typeRaw);
    if (!only) return textResult('unknown health type "' + typeRaw + '"; call phone_health_types for the names.', true);
  }

  const byBundle: Map<string, HealthSourceBucket> = new Map();
  const addSource = (bundleId: string, name: string, typeName: string): void => {
    const key = bundleId || name || 'com.huawei.health';
    let existing = byBundle.get(key);
    if (!existing) {
      existing = { name: name || key, types: [] };
      byBundle.set(key, existing);
    }
    if (!existing.types.includes(typeName)) existing.types.push(typeName);
  };

  if (deviceLocked) {
    const watched = only ? [only.name] : await nativeHealthSync.loadWatchedTypes(backing);
    let earliestAsOf = 0;
    for (const typeName of watched) {
      const snap = await nativeHealthSync.loadWatchedSampleSnapshot(backing, typeName);
      if (!snap) continue;
      if (earliestAsOf === 0 || snap.asOfMs < earliestAsOf) earliestAsOf = snap.asOfMs;
      for (const s of snap.samples) {
        const src = s.json['source'];
        if (src && typeof src === 'object' && !Array.isArray(src)) {
          const rec = src as Record<string, Object>;
          addSource(Wire.text(rec, 'bundle_id'), Wire.text(rec, 'name'), typeName);
        }
      }
    }
    if (earliestAsOf === 0) {
      return jsonResult(Wire.payload(['status', 'sources', 'note'], ['device_locked', [], DEVICE_LOCKED_MESSAGE]));
    }
    const rows = Array.from(byBundle.keys()).sort().map((bundle: string): Record<string, Object> => {
      const info = byBundle.get(bundle)!;
      return Wire.payload(['name', 'bundle_id', 'types'], [info.name, bundle, info.types]);
    });
    return jsonResult(Wire.payload(
      ['days', 'sources', 'source', 'as_of'],
      [days, rows, 'snapshot', new Date(earliestAsOf).toISOString()]
    ));
  }

  try {
    await nativeHealthSync.ensureInitialized(context);
    const nowMs = Date.now();
    const startMs = nowMs - days * 86400000;
    const candidates = only ? [only] : HEALTH_TYPE_CATALOG.slice(0, 6);
    for (const entry of candidates) {
      try {
        const samples = await readLiveHealthSamplesForEntry(context, entry, startMs, nowMs);
        for (const s of samples) {
          const src = s.json['source'];
          if (src && typeof src === 'object' && !Array.isArray(src)) {
            const rec = src as Record<string, Object>;
            addSource(Wire.text(rec, 'bundle_id'), Wire.text(rec, 'name'), entry.name);
          }
        }
      } catch (_) { }
    }
    const rows = Array.from(byBundle.keys()).sort().map((bundle: string): Record<string, Object> => {
      const info = byBundle.get(bundle)!;
      return Wire.payload(['name', 'bundle_id', 'types'], [info.name, bundle, info.types]);
    });
    const out = Wire.payload(
      ['days', 'sources', 'source', 'note'],
      [days, rows, 'live', 'Health data goes only to the hub that asked and is not written to logs.']
    );
    if (only) out['type'] = only.name;
    return jsonResult(out);
  } catch (error) {
    return textResult('Health sources failed: ' + (error as Error).message, true);
  }
}

export async function runHealthRequestAccess(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>,
  foregrounded: boolean
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const rawTypes = args['types'];
  if (!Array.isArray(rawTypes) || (rawTypes as Object[]).length === 0) {
    return textResult('types is required: type names from phone_health_types or ["all"].', true);
  }
  const names = (rawTypes as Object[]).filter((item: Object) => typeof item === 'string').map((item: Object) => (item as string).trim()).filter(Boolean);
  if (names.length === 0) return textResult('types is required: type names from phone_health_types.', true);

  let entries: HealthCatalogEntry[] = [];
  if (names.some((n: string) => n.toLowerCase() === 'all')) {
    entries = HEALTH_TYPE_CATALOG.slice();
  } else {
    for (const name of names) {
      const found = findHealthEntry(name);
      if (!found) return textResult('unknown health type "' + name + '"; call phone_health_types for the names.', true);
      if (!entries.some((e: HealthCatalogEntry) => e.name === found.name)) entries.push(found);
    }
  }

  if (!foregrounded) {
    return jsonResult(Wire.payload(
      ['status', 'note'],
      ['needs_foreground', 'Persona is not open on screen, so the permission prompt cannot show. Ask the user to open Persona and retry.']
    ));
  }

  const readDataTypes: healthStore.DataType[] = [];
  for (const entry of entries) {
    const dt = resolveHealthDataType(entry.helperKey);
    if (dt && typeof dt.id === 'number' && !readDataTypes.some((item: healthStore.DataType) => item.id === dt.id)) {
      readDataTypes.push(dt);
    }
  }

  let asked = false;
  try {
    await nativeHealthSync.ensureInitialized(context);
    if (readDataTypes.length > 0) {
      await healthStore.requestAuthorizations(context, { readDataTypes: readDataTypes, writeDataTypes: [] });
      asked = true;
    }
  } catch (error) {
    return textResult('Health Service Kit could not ask for access: ' + (error as Error).message, true);
  }

  const accessMap = await queryHealthAccessMap(context, entries);
  const rows = entries.map((entry: HealthCatalogEntry): Record<string, Object> => Wire.payload(
    ['type', 'identifier', 'kind', 'access'],
    [entry.name, entry.identifier, entry.kind, accessMap.get(entry.name) || 'unknown']
  ));
  return jsonResult(Wire.payload(
    ['asked', 'types', 'note'],
    [asked, rows, asked ? 'The user saw the Huawei Health authorization screen.' : 'No new types required authorization.']
  ));
}

export async function runHealthWatch(
  context: common.UIAbilityContext | undefined,
  backing: HealthSnapshotBacking | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const rawTypes = args['types'];
  if (!Array.isArray(rawTypes) || (rawTypes as Object[]).length === 0) {
    return textResult('types is required: type names from phone_health_types.', true);
  }
  const stop = args['stop'] === true;
  const entries: HealthCatalogEntry[] = [];
  for (const item of rawTypes as Object[]) {
    if (typeof item !== 'string') continue;
    const found = findHealthEntry(item);
    if (!found) return textResult('unknown health type "' + item + '"; call phone_health_types for the names.', true);
    if (!entries.some((e: HealthCatalogEntry) => e.name === found.name)) entries.push(found);
  }

  const current = await nativeHealthSync.loadWatchedTypes(backing);
  const nextSet = new Set<string>(current);
  const refused: string[] = [];

  if (stop) {
    for (const entry of entries) {
      nextSet.delete(entry.name);
      await nativeHealthSync.removeWatchedSampleSnapshot(backing, entry.name);
    }
  } else {
    const nowMs = Date.now();
    const startMs = nowMs - HEALTH_WATCH_WINDOW_DAYS * 86400000;
    for (const entry of entries) {
      if (!nextSet.has(entry.name) && nextSet.size >= HEALTH_WATCH_MAX_TYPES) {
        refused.push(entry.name);
        continue;
      }
      nextSet.add(entry.name);
      try {
        const samples = (await readLiveHealthSamplesForEntry(context, entry, startMs, nowMs)).slice(0, HEALTH_WATCH_MAX_SAMPLES);
        await nativeHealthSync.saveWatchedSampleSnapshot(backing, entry.name, {
          asOfMs: nowMs,
          type: entry.name,
          samples: samples
        });
      } catch (_) { }
    }
  }

  const watched = Array.from(nextSet).sort();
  await nativeHealthSync.saveWatchedTypes(backing, watched);
  const out = Wire.payload(
    ['watched', 'background_delivery', 'note'],
    [
      watched,
      false,
      'Watched health snapshots are cached locally in LocalStore and refresh when Persona is foregrounded while unlocked.'
    ]
  );
  if (refused.length > 0) out['not_added'] = refused;
  return jsonResult(out);
}

function workoutRow(seq: healthStore.ExerciseSequence, index: number): Record<string, Object> {
  const canonical = canonicalWorkoutActivity(seq.exerciseType?.id ?? 0);
  const id = 'workout-' + String(seq.startTime) + '-' + String(seq.endTime) + '-' + String(seq.exerciseType?.id ?? index);
  const durationSec = Math.round(((typeof seq.duration === 'number' && seq.duration > 0) ? seq.duration : Math.max(0, seq.endTime - seq.startTime)) / 1000);
  const summaries = (seq.summaries || {}) as Record<string, Record<string, Object>>;
  let distance: number | undefined = undefined;
  let energy: number | undefined = undefined;
  let elevation: number | undefined = undefined;
  let hrAvg: number | undefined = undefined;
  let hrMax: number | undefined = undefined;

  for (const key of Object.keys(summaries)) {
    const s = summaries[key];
    if (!s || typeof s !== 'object') continue;
    if (typeof s['totalDistance'] === 'number' && s['totalDistance'] > 0) distance = Math.round(s['totalDistance'] as number);
    else if (typeof s['distance'] === 'number' && s['distance'] > 0 && distance === undefined) distance = Math.round(s['distance'] as number);
    if (typeof s['totalCalories'] === 'number' && s['totalCalories'] > 0) energy = Math.round(s['totalCalories'] as number);
    else if (typeof s['calorie'] === 'number' && s['calorie'] > 0 && energy === undefined) energy = Math.round(s['calorie'] as number);
    if (typeof s['totalAscent'] === 'number' && s['totalAscent'] >= 0) elevation = Math.round(s['totalAscent'] as number);
    if (typeof s['avgHeartRate'] === 'number' && s['avgHeartRate'] > 0) hrAvg = Math.round(s['avgHeartRate'] as number);
    if (typeof s['maxHeartRate'] === 'number' && s['maxHeartRate'] > 0) hrMax = Math.round(s['maxHeartRate'] as number);
  }

  const row = Wire.payload(
    ['id', 'activity', 'start', 'end', 'duration'],
    [id, workoutDisplayName(canonical), new Date(seq.startTime).toISOString(), new Date(seq.endTime).toISOString(), durationSec]
  );
  const srcName = typeof seq.dataSourceId === 'string' ? seq.dataSourceId.trim() : '';
  if (srcName) row['source'] = srcName;
  if (distance !== undefined) row['distance'] = distance;
  if (energy !== undefined) row['energy'] = energy;
  if (elevation !== undefined) row['elevation_gain'] = elevation;
  if (hrAvg !== undefined) row['heart_rate_avg'] = hrAvg;
  if (hrMax !== undefined) row['heart_rate_max'] = hrMax;
  if (distance !== undefined && distance >= 500 && ['running', 'walking', 'hiking', 'cycling'].includes(canonical)) {
    row['pace'] = Math.round(durationSec / (distance / 1000));
  }
  return row;
}

export async function runWorkoutsRecent(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const days = intArg(args, 'days', 30, 1, 365);
  const limit = intArg(args, 'limit', 20, 1, 50);
  const activityRaw = optionalText(args, 'activity').toLowerCase().replace(/\s+/g, '_');
  if (activityRaw && !WORKOUT_ACTIVITY_NAMES.includes(activityRaw)) {
    return textResult('unknown activity "' + activityRaw + '"; use one of ' + WORKOUT_ACTIVITY_NAMES.join(', '), true);
  }
  const workoutType = resolveHealthDataType('exerciseSequence');
  if (!workoutType) return textResult('Workouts are not supported on this device.', true);
  try {
    await nativeHealthSync.ensureInitialized(context);
    const nowMs = Date.now();
    const startMs = nowMs - days * 86400000;
    const sequences = await healthStore.readData({ startTime: startMs, endTime: nowMs, exerciseType: workoutType });
    const sorted = sequences.slice().sort((a: healthStore.ExerciseSequence, b: healthStore.ExerciseSequence) => b.startTime - a.startTime);
    const rows: Record<string, Object>[] = [];
    for (let i = 0; i < sorted.length; i++) {
      const seq = sorted[i];
      const canonical = canonicalWorkoutActivity(seq.exerciseType?.id ?? 0);
      if (activityRaw && canonical !== activityRaw) continue;
      rows.push(workoutRow(seq, i));
      if (rows.length >= limit) break;
    }
    return jsonResult(Wire.payload(['workouts'], [rows]));
  } catch (error) {
    return textResult('Failed to read workouts: ' + (error as Error).message, true);
  }
}

export async function runWorkoutDetail(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_HEALTH_STORE) || !context) {
    return textResult('Health Service Kit is unavailable on this device.', true);
  }
  const id = optionalText(args, 'id');
  if (!id) return textResult('id must be a workout id from phone_workouts_recent.', true);
  const workoutType = resolveHealthDataType('exerciseSequence');
  if (!workoutType) return textResult('Workouts are not supported on this device.', true);
  try {
    await nativeHealthSync.ensureInitialized(context);
    const nowMs = Date.now();
    const sequences = await healthStore.readData({ startTime: nowMs - 365 * 86400000, endTime: nowMs, exerciseType: workoutType });
    let matched: healthStore.ExerciseSequence | undefined = undefined;
    let matchedIdx = 0;
    for (let i = 0; i < sequences.length; i++) {
      const candidate = workoutRow(sequences[i], i);
      if (Wire.text(candidate, 'id') === id) {
        matched = sequences[i];
        matchedIdx = i;
        break;
      }
    }
    if (!matched) return textResult('No workout with id ' + id + ' found in Huawei Health.', true);
    const row = workoutRow(matched, matchedIdx);
    const details = (matched.details || {}) as Record<string, healthStore.SequencePoint[]>;
    const distSamples: WorkoutDistanceSample[] = [];
    const hrSamples: WorkoutHeartRateSample[] = [];
    for (const key of Object.keys(details)) {
      const pts = details[key] || [];
      for (const pt of pts) {
        const rec = pt as Record<string, Object>;
        const startT = typeof rec['startTime'] === 'number' ? (rec['startTime'] as number) : matched.startTime;
        const endT = typeof rec['endTime'] === 'number' ? (rec['endTime'] as number) : startT + 1000;
        const dist = rec['distance'] ?? rec['totalDistance'];
        if (typeof dist === 'number' && dist > 0) {
          distSamples.push({ startMs: startT, endMs: Math.max(startT, endT), meters: dist });
        }
        const bpm = rec['heartRate'] ?? rec['bpm'];
        if (typeof bpm === 'number' && bpm > 0) {
          hrSamples.push({ timestampMs: startT, bpm: bpm });
        }
      }
    }
    const splits = computeWorkoutSplits(distSamples, matched.startTime, matched.endTime);
    if (splits.length > 0) {
      row['splits'] = splits.map((s) => Wire.payload(['km', 'seconds'], [s.km, s.seconds]));
    }
    const hrSeries = computeWorkoutHeartRates(hrSamples, matched.startTime, matched.endTime);
    if (hrSeries.length > 0) {
      row['heart_rate'] = hrSeries.map((r) => Wire.payload(['minute', 'bpm'], [r.minute, r.bpm]));
    }
    return jsonResult(row);
  } catch (error) {
    return textResult('Failed to load workout detail: ' + (error as Error).message, true);
  }
}

// ============================================================================
// 2. Photos (2 tools via @kit.MediaLibraryKit photoAccessHelper)
// ============================================================================

export async function runPhotosRecent(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_PHOTOS) || !context) {
    return textResult('Photo library access is unavailable on this device.', true);
  }
  const limit = intArg(args, 'limit', 20, 1, 100);
  const days = typeof args['days'] === 'number' && Number.isFinite(args['days'])
    ? Math.min(3650, Math.max(1, Math.round(args['days'] as number)))
    : 0;
  const screenshotsOnly = args['screenshots_only'] === true;

  let helper: photoAccessHelper.PhotoAccessHelper | undefined = undefined;
  let fetchResult: photoAccessHelper.FetchResult<photoAccessHelper.PhotoAsset> | undefined = undefined;
  try {
    helper = photoAccessHelper.getPhotoAccessHelper(context);
    const predicates = new dataSharePredicates.DataSharePredicates();
    if (days > 0) {
      const cutoffSeconds = Math.floor((Date.now() - days * 86400000) / 1000);
      predicates.greaterThanOrEqualTo(photoAccessHelper.PhotoKeys.DATE_ADDED, cutoffSeconds);
    }
    predicates.orderByDesc(photoAccessHelper.PhotoKeys.DATE_ADDED);
    const fetchColumns: string[] = [
      photoAccessHelper.PhotoKeys.URI,
      photoAccessHelper.PhotoKeys.PHOTO_TYPE,
      photoAccessHelper.PhotoKeys.DISPLAY_NAME,
      photoAccessHelper.PhotoKeys.DATE_ADDED,
      photoAccessHelper.PhotoKeys.WIDTH,
      photoAccessHelper.PhotoKeys.HEIGHT,
      photoAccessHelper.PhotoKeys.DURATION,
      photoAccessHelper.PhotoKeys.FAVORITE
    ];
    fetchResult = await helper.getAssets({ fetchColumns: fetchColumns, predicates: predicates });
    const allAssets = await fetchResult.getAllObjects();
    const rows: Record<string, Object>[] = [];
    for (const asset of allAssets) {
      const displayName = String(asset.displayName || '');
      const isScreenshot = /screenshot|截屏|屏幕截图/i.test(displayName);
      if (screenshotsOnly && !isScreenshot) continue;
      const isVideo = asset.photoType === photoAccessHelper.PhotoType.VIDEO;
      const dateAddedSec = Number(asset.get(photoAccessHelper.PhotoKeys.DATE_ADDED) || 0);
      const width = Number(asset.get(photoAccessHelper.PhotoKeys.WIDTH) || 0);
      const height = Number(asset.get(photoAccessHelper.PhotoKeys.HEIGHT) || 0);
      const durationMs = Number(asset.get(photoAccessHelper.PhotoKeys.DURATION) || 0);
      const favorite = Boolean(asset.get(photoAccessHelper.PhotoKeys.FAVORITE));
      const row = Wire.payload(
        ['id', 'created', 'type', 'width', 'height', 'favorite'],
        [
          asset.uri,
          new Date(dateAddedSec > 0 ? dateAddedSec * 1000 : Date.now()).toISOString(),
          isVideo ? 'video' : 'image',
          width,
          height,
          favorite
        ]
      );
      if (isScreenshot) row['subtypes'] = ['screenshot'];
      if (isVideo && durationMs > 0) row['duration_seconds'] = Math.round((durationMs / 1000) * 10) / 10;
      rows.push(row);
      if (rows.length >= limit) break;
    }
    const out = Wire.payload(['count', 'access', 'assets'], [rows.length, 'full', rows]);
    if (rows.length === 0) {
      out['note'] = screenshotsOnly
        ? 'No screenshots matched. Try without screenshots_only.'
        : 'No photos matched.';
    }
    return jsonResult(out);
  } catch (error) {
    return textResult('Failed to list recent photos: ' + (error as Error).message, true);
  } finally {
    try { fetchResult?.close(); } catch (_) { }
    try { await helper?.release(); } catch (_) { }
  }
}

export async function runPhotoGet(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_PHOTOS) || !context) {
    return textResult('Photo library access is unavailable on this device.', true);
  }
  const id = optionalText(args, 'id');
  if (!id) return textResult('id is required.', true);
  const maxSize = intArg(args, 'max_size', 1280, 256, 2048);

  let file: fileIo.File | undefined = undefined;
  let source: image.ImageSource | undefined = undefined;
  let pixelMap: image.PixelMap | undefined = undefined;
  let packer: image.ImagePacker | undefined = undefined;
  try {
    file = fileIo.openSync(id, fileIo.OpenMode.READ_ONLY);
    source = image.createImageSource(file.fd);
    const info = await source.getImageInfo();
    const origW = info.size.width;
    const origH = info.size.height;
    const longEdge = Math.max(origW, origH);
    const scale = longEdge > maxSize ? maxSize / longEdge : 1;
    const outW = Math.max(1, Math.round(origW * scale));
    const outH = Math.max(1, Math.round(origH * scale));
    pixelMap = await source.createPixelMap({
      desiredPixelFormat: image.PixelMapFormat.RGBA_8888,
      desiredSize: { width: outW, height: outH }
    });
    packer = image.createImagePacker();
    const jpegBuf = await packer.packToData(pixelMap, { format: 'image/jpeg', quality: 70 });
    const bytes = new Uint8Array(jpegBuf);
    const base64 = new util.Base64Helper().encodeToStringSync(bytes);
    const meta = Wire.payload(
      ['id', 'width', 'height', 'returned_width', 'returned_height', 'bytes'],
      [id, origW, origH, outW, outH, bytes.byteLength]
    );
    return {
      content: [
        Wire.payload(['type', 'text'], ['text', JSON.stringify(meta)]),
        Wire.payload(['type', 'data', 'mime_type'], ['image', base64, 'image/jpeg'])
      ],
      is_error: false
    };
  } catch (error) {
    return textResult('Failed to load photo: ' + (error as Error).message, true);
  } finally {
    try { await packer?.release(); } catch (_) { }
    try { await pixelMap?.release(); } catch (_) { }
    try { await source?.release(); } catch (_) { }
    if (file) {
      try { fileIo.closeSync(file); } catch (_) { }
    }
  }
}

// ============================================================================
// 3. Maps (3 tools via @kit.MapKit: site, navi, petalMaps)
// ============================================================================

async function resolveCurrentLatLng(): Promise<LatLngPoint> {
  const loc = await geoLocationManager.getCurrentLocation({ timeoutMs: 15000, maxAccuracy: 100 });
  return { latitude: loc.latitude, longitude: loc.longitude };
}

export async function runMapsSearchNearby(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_MAP_CORE) || !context) {
    return textResult('Huawei Map Kit is unavailable on this device.', true);
  }
  const query = optionalText(args, 'query');
  if (!query) return textResult('query is required.', true);
  const radius = intArg(args, 'radius_meters', 1500, 100, 50000);
  const limit = intArg(args, 'limit', 8, 1, 20);

  let center: LatLngPoint;
  let centerSource = 'given';
  if (typeof args['latitude'] === 'number' && typeof args['longitude'] === 'number') {
    const lat = args['latitude'] as number;
    const lon = args['longitude'] as number;
    if (lat < -90 || lat > 90 || lon < -180 || lon > 180) {
      return textResult('latitude (-90..90) and longitude (-180..180) are out of range.', true);
    }
    center = { latitude: lat, longitude: lon };
  } else {
    center = await resolveCurrentLatLng();
    centerSource = 'current_location';
  }

  try {
    const params: site.NearbySearchParams = {
      query: query,
      location: { latitude: center.latitude, longitude: center.longitude },
      radius: radius,
      pageIndex: 1,
      pageSize: limit
    };
    const res = await site.nearbySearch(context, params);
    const sites = res?.sites || [];
    const rows: Record<string, Object>[] = [];
    for (const s of sites) {
      if (!s.location) continue;
      const dist = typeof s.distance === 'number' && Number.isFinite(s.distance)
        ? Math.round(s.distance)
        : Math.round(haversineMeters(center.latitude, center.longitude, s.location.latitude, s.location.longitude));
      const row = Wire.payload(
        ['name', 'address', 'latitude', 'longitude', 'distance_meters'],
        [s.name || '', s.formatAddress || '', s.location.latitude, s.location.longitude, dist]
      );
      if (s.poi?.poiTypes && s.poi.poiTypes.length > 0) row['category'] = s.poi.poiTypes[0];
      if (s.poi?.phone) row['phone'] = s.poi.phone;
      if (s.poi?.websiteUrl) row['url'] = s.poi.websiteUrl;
      rows.push(row);
    }
    rows.sort((a: Record<string, Object>, b: Record<string, Object>) =>
      Wire.number(a, 'distance_meters', 0) - Wire.number(b, 'distance_meters', 0)
    );
    const bounded = rows.slice(0, limit);
    return jsonResult(Wire.payload(
      ['query', 'center', 'radius_meters', 'count', 'places', 'source'],
      [
        query,
        Wire.payload(['latitude', 'longitude', 'from'], [center.latitude, center.longitude, centerSource]),
        radius,
        bounded.length,
        bounded,
        'Petal Maps (Huawei Map Kit)'
      ]
    ));
  } catch (error) {
    return textResult('Nearby place search failed: ' + (error as Error).message, true);
  }
}

export async function runMapsNavigate(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>,
  foregrounded: boolean
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_MAP_CORE) || !context) {
    return textResult('Huawei Map Kit is unavailable on this device.', true);
  }
  if (!foregrounded) {
    return textResult('Persona must be open on screen to open Maps.', true);
  }
  const dest = parseMapsDestination(args);
  const vehicle = dest.mode === 'walking'
    ? petalMaps.VehicleType.WALKING
    : dest.mode === 'transit'
      ? petalMaps.VehicleType.TRANSIT
      : petalMaps.VehicleType.DRIVING;
  try {
    if (dest.mode === 'transit') {
      await petalMaps.openMapRoutePlan(context, {
        destinationPosition: { latitude: dest.latitude, longitude: dest.longitude },
        destinationName: dest.name || undefined,
        vehicleType: vehicle
      });
    } else {
      await petalMaps.openMapNavi(context, {
        destinationPosition: { latitude: dest.latitude, longitude: dest.longitude },
        destinationName: dest.name || undefined,
        vehicleType: vehicle
      });
    }
    const out = Wire.payload(
      ['opened', 'latitude', 'longitude', 'mode', 'note'],
      ['maps', dest.latitude, dest.longitude, dest.mode, 'Directions are open in Petal Maps; navigation runs there, not in Persona.']
    );
    if (dest.name) out['destination'] = dest.name;
    return jsonResult(out);
  } catch (error) {
    return textResult('Could not open Petal Maps: ' + (error as Error).message, true);
  }
}

export async function runMapsRoute(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_MAP_CORE) || !context) {
    return textResult('Huawei Map Kit is unavailable on this device.', true);
  }
  const dest = parseMapsDestination(args);
  const startArg = parseMapsRouteStart(args);
  const origin = startArg ? startArg : await resolveCurrentLatLng();

  try {
    let distanceMeters = 0;
    let expectedSeconds = 0;
    let routeName = '';
    const rawLine: LatLngPoint[] = [];

    if (dest.mode === 'transit') {
      const transitRes = await navi.getTransitRoutes(context, {
        origin: { latitude: origin.latitude, longitude: origin.longitude },
        destination: { latitude: dest.latitude, longitude: dest.longitude }
      });
      const first = transitRes?.routes && transitRes.routes.length > 0 ? transitRes.routes[0] : undefined;
      if (!first) return textResult('Map Kit found no transit route to the destination.', true);
      expectedSeconds = Math.round(first.busSortInfo?.totalCost || 0);
      distanceMeters = Math.round(first.busSortInfo?.walkLength || haversineMeters(origin.latitude, origin.longitude, dest.latitude, dest.longitude));
    } else {
      const routeParams: navi.RouteParams = {
        origins: [{ latitude: origin.latitude, longitude: origin.longitude }],
        destination: { latitude: dest.latitude, longitude: dest.longitude }
      };
      const routeRes = dest.mode === 'walking'
        ? await navi.getWalkingRoutes(context, routeParams)
        : await navi.getDrivingRoutes(context, routeParams);
      const first = routeRes?.routes && routeRes.routes.length > 0 ? routeRes.routes[0] : undefined;
      if (!first) return textResult('Map Kit found no ' + dest.mode + ' route to the destination.', true);
      for (const step of first.steps || []) {
        distanceMeters += step.distance || 0;
        expectedSeconds += step.durationInTraffic || step.duration || 0;
      }
      distanceMeters = Math.round(distanceMeters);
      expectedSeconds = Math.round(expectedSeconds);
      const poly: mapCommon.LatLng[] = first.overviewPolyline || [];
      for (const pt of poly) {
        rawLine.push({ latitude: pt.latitude, longitude: pt.longitude });
      }
      if (rawLine.length < 2) {
        rawLine.push(origin);
        rawLine.push({ latitude: dest.latitude, longitude: dest.longitude });
      }
      if (first.steps && first.steps[0]?.endAddress) {
        routeName = first.steps[0].endAddress;
      }
    }

    const out = Wire.payload(
      ['latitude', 'longitude', 'mode', 'distance_meters', 'expected_seconds', 'from', 'source', 'note'],
      [
        dest.latitude,
        dest.longitude,
        dest.mode,
        distanceMeters,
        expectedSeconds,
        startArg ? 'given' : 'current_location',
        'Petal Maps (Huawei Map Kit directions)',
        'Nothing was opened: Persona renders the route inline in chat. Use phone_maps_navigate when the user wants to start navigation.'
      ]
    );
    if (dest.name) out['destination'] = dest.name;
    if (routeName) out['route_name'] = routeName;
    if (rawLine.length >= 2) {
      out['line'] = simplifyRoutePolyline(rawLine, 48);
    }
    return jsonResult(out);
  } catch (error) {
    return textResult('Route planning failed: ' + (error as Error).message, true);
  }
}

// ============================================================================
// 4. Notifications (1 tool via @kit.NotificationKit + ReminderAgent)
// ============================================================================

export async function runPhoneNotify(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>
): Promise<ExtendedToolResult> {
  const title = optionalText(args, 'title').slice(0, 256);
  const body = optionalText(args, 'body').slice(0, 2048);
  if (!title || !body) return textResult('title and body are required.', true);
  const delaySeconds = intArg(args, 'delay_seconds', 0, 0, 86400);
  const url = optionalText(args, 'url').slice(0, 1024);
  if (url && !/^(persona:\/\/|https?:\/\/)/i.test(url)) {
    return textResult('url must start with persona:// or https://.', true);
  }
  try {
    const enabled = await notificationManager.isNotificationEnabled();
    if (!enabled) {
      return textResult('Notifications are turned off for Persona on this phone.', true);
    }
    const id = NOTIFY_ID_BASE + ((notifySequence++) % 1000000);
    if (delaySeconds > 0) {
      if (!safeCanIUse(SYSCAP_REMINDER_AGENT)) {
        return textResult('Delayed notifications are unavailable on this device.', true);
      }
      const bundleName = context?.abilityInfo?.bundleName || 'com.example.persona.harmony';
      const abilityName = context?.abilityInfo?.name || 'EntryAbility';
      const params: Record<string, Object> = url ? Wire.payload(['deep_link'], [url]) : {};
      const timerReq: reminderAgentManager.ReminderRequestTimer = {
        reminderType: reminderAgentManager.ReminderType.REMINDER_TYPE_TIMER,
        triggerTimeInSeconds: delaySeconds,
        title: title,
        content: body,
        notificationId: id,
        slotType: notificationManager.SlotType.SOCIAL_COMMUNICATION,
        wantAgent: { pkgName: bundleName, abilityName: abilityName, parameters: params }
      };
      await reminderAgentManager.publishReminder(timerReq);
      return jsonResult(Wire.payload(['scheduled', 'delay_seconds', 'id'], [true, delaySeconds, String(id)]));
    }

    const request: notificationManager.NotificationRequest = {
      id: id,
      content: {
        notificationContentType: notificationManager.ContentType.NOTIFICATION_CONTENT_BASIC_TEXT,
        normal: { title: title, text: body }
      },
      notificationSlotType: notificationManager.SlotType.SOCIAL_COMMUNICATION,
      isAlertOnce: true,
      tapDismissed: true
    };
    if (url && context) {
      try {
        const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
        request.wantAgent = await wantAgent.getWantAgent({
          wants: [{ bundleName: info.name, abilityName: 'EntryAbility', uri: url }],
          actionType: wantAgent.OperationType.START_ABILITY,
          requestCode: id,
          actionFlags: [wantAgent.WantAgentFlags.UPDATE_PRESENT_FLAG]
        });
      } catch (_) { }
    }
    await notificationManager.publish(request);
    return jsonResult(Wire.payload(['scheduled', 'delay_seconds', 'id'], [true, 0, String(id)]));
  } catch (error) {
    return textResult('Notification failed: ' + (error as Error).message, true);
  }
}

// ============================================================================
// 5. Media (4 tools via @kit.AVSessionKit + Want)
// ============================================================================

function avPlaybackStateName(state: avSession.PlaybackState | undefined): string {
  switch (state) {
    case avSession.PlaybackState.PLAYBACK_STATE_PLAY: return 'playing';
    case avSession.PlaybackState.PLAYBACK_STATE_PAUSE: return 'paused';
    case avSession.PlaybackState.PLAYBACK_STATE_STOP: return 'stopped';
    case avSession.PlaybackState.PLAYBACK_STATE_BUFFERING: return 'buffering';
    default: return 'idle';
  }
}

async function resolveActiveAvController(): Promise<avSession.AVSessionController | undefined> {
  if (!safeCanIUse(SYSCAP_AVSESSION_CORE)) return undefined;
  try {
    if (typeof avSession.getAllSessionDescriptors === 'function' && typeof avSession.createController === 'function') {
      const descriptors = await avSession.getAllSessionDescriptors();
      if (descriptors && descriptors.length > 0) {
        const active = descriptors.find((d) => d.isActive) || descriptors[0];
        return await avSession.createController(active.sessionId);
      }
      return await avSession.createController('default');
    }
  } catch (_) { }
  return undefined;
}

export async function runMediaControl(args: Record<string, Object>): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_AVSESSION_CORE)) {
    return textResult('AVSession media control is unavailable on this device.', true);
  }
  const action = optionalText(args, 'action').toLowerCase();
  if (!['play', 'pause', 'next', 'previous', 'status'].includes(action)) {
    return textResult('action must be play, pause, next, previous or status.', true);
  }
  const controller = await resolveActiveAvController();
  if (!controller) {
    return textResult('No controllable system media session is available right now.', true);
  }
  try {
    if (action === 'play') await controller.sendControlCommand({ command: 'play' });
    else if (action === 'pause') await controller.sendControlCommand({ command: 'pause' });
    else if (action === 'next') await controller.sendControlCommand({ command: 'playNext' });
    else if (action === 'previous') await controller.sendControlCommand({ command: 'playPrevious' });

    const playback = await controller.getAVPlaybackState();
    const meta = await controller.getAVMetadata();
    const out = Wire.payload(
      ['action', 'playback'],
      [action, avPlaybackStateName(playback?.state)]
    );
    if (meta?.title) out['title'] = meta.title;
    if (meta?.artist || meta?.subtitle) out['subtitle'] = meta.artist || meta.subtitle || '';
    return jsonResult(out);
  } catch (error) {
    return textResult('Media control failed: ' + (error as Error).message, true);
  }
}

export async function runMediaOpen(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>,
  foregrounded: boolean
): Promise<ExtendedToolResult> {
  if (!foregrounded || !context) return textResult('Persona must be open on screen to open a media service.', true);
  const service = optionalText(args, 'service').toLowerCase();
  const query = optionalText(args, 'query');
  if (!['spotify', 'youtube', 'huawei_music'].includes(service)) {
    return textResult('service must be spotify, youtube or huawei_music.', true);
  }
  if (!query) return textResult('query is required.', true);
  const url = mediaSearchUrl(service, query);
  try {
    const want: Want = { action: 'ohos.want.action.viewData', entities: ['entity.system.browsable'], uri: url };
    await context.startAbility(want);
    return jsonResult(Wire.payload(
      ['opened', 'query', 'url', 'note'],
      [service, query, url, 'Opened search in ' + service + '; nothing started playing automatically.']
    ));
  } catch (error) {
    return textResult('Could not open ' + service + ': ' + (error as Error).message, true);
  }
}

export async function runMediaPlay(
  context: common.UIAbilityContext | undefined,
  args: Record<string, Object>,
  foregrounded: boolean
): Promise<ExtendedToolResult> {
  const query = optionalText(args, 'query');
  if (!query) return textResult('query is required.', true);
  const kind = optionalText(args, 'kind') || 'song';
  if (!['song', 'album', 'playlist'].includes(kind)) {
    return textResult('kind must be song, album or playlist.', true);
  }
  // If an active AVSession already matches the query, resume it directly; otherwise open Huawei Music search.
  const controller = await resolveActiveAvController();
  if (controller) {
    try {
      const meta = await controller.getAVMetadata();
      const haystack = ((meta?.title || '') + ' ' + (meta?.artist || '') + ' ' + (meta?.album || '')).toLowerCase();
      if (haystack.includes(query.toLowerCase())) {
        await controller.sendControlCommand({ command: 'play' });
        const state = await controller.getAVPlaybackState();
        const out = Wire.payload(
          ['kind', 'title', 'playback', 'app'],
          [kind, meta?.title || query, avPlaybackStateName(state?.state), 'System Media']
        );
        if (meta?.artist) out['artist'] = meta.artist;
        return jsonResult(out);
      }
    } catch (_) { }
  }
  if (!foregrounded || !context) {
    return textResult('Persona must be open on screen to hand off media search.', true);
  }
  const url = mediaSearchUrl('huawei_music', query);
  try {
    await context.startAbility({ action: 'ohos.want.action.viewData', entities: ['entity.system.browsable'], uri: url });
    return jsonResult(Wire.payload(
      ['kind', 'title', 'playback', 'app', 'url', 'note'],
      [kind, query, 'opened_search', 'Huawei Music', url, 'Opened search in Huawei Music; playback begins when the user selects a track.']
    ));
  } catch (error) {
    return textResult('Could not open media player: ' + (error as Error).message, true);
  }
}

export async function runMusicSnapshot(_args: Record<string, Object>): Promise<ExtendedToolResult> {
  if (!safeCanIUse(SYSCAP_AVSESSION_CORE)) {
    return textResult('AVSession media metadata is unavailable on this device.', true);
  }
  const controller = await resolveActiveAvController();
  if (!controller) {
    return textResult('No active media session found.', true);
  }
  try {
    const playback = await controller.getAVPlaybackState();
    const meta = await controller.getAVMetadata();
    const out = Wire.payload(
      ['synced_at', 'recent', 'playlists'],
      [new Date().toISOString(), [], []]
    );
    if (meta && (meta.title || meta.artist || meta.album)) {
      const nowPlaying = Wire.payload(
        ['title', 'state', 'position_ms'],
        [meta.title || '', avPlaybackStateName(playback?.state), Math.max(0, Math.round(playback?.position?.elapsedTime || 0))]
      );
      if (meta.artist) nowPlaying['artist'] = meta.artist;
      if (meta.album) nowPlaying['album'] = meta.album;
      if (typeof meta.duration === 'number' && meta.duration > 0) nowPlaying['duration_ms'] = Math.round(meta.duration);
      out['now_playing'] = nowPlaying;
    }
    return jsonResult(out);
  } catch (error) {
    return textResult('Music snapshot failed: ' + (error as Error).message, true);
  }
}

// ============================================================================
// 6. Calls & Messages (2 write-confirmed tools via @kit.TelephonyKit / Want)
// ============================================================================

export async function prepareCallStartPlan(
  context: common.UIAbilityContext,
  args: Record<string, Object>
): Promise<NativePhoneWritePlan> {
  const req = parseCallRequest(args);
  if (req.kind !== 'phone') {
    throw new Error('Only standard phone calls (kind="phone") are supported on HarmonyOS.');
  }
  if (!safeCanIUse(SYSCAP_TELEPHONY_CALL) && !safeCanIUse(SYSCAP_CONTACTS_APP)) {
    throw new Error('Phone dialing capability is unavailable on this device.');
  }
  const after = Wire.payload(['action', 'kind', 'number'], ['open_dialer', req.kind, req.address]);
  if (req.name) after['name'] = req.name;
  return {
    before: Wire.payload([], []),
    after: after,
    execute: async (admit: () => boolean): Promise<Record<string, Object>> => {
      if (!admit()) throw new Error('phone_action_cancelled');
      if (typeof call.hasVoiceCapability === 'function' && !call.hasVoiceCapability()) {
        throw new Error('This device does not support voice calls.');
      }
      await call.makeCall(context, req.address);
      return Wire.payload(
        ['handed_to_system', 'handed_to_ios', 'platform', 'kind', 'number', 'note'],
        [
          true,
          false,
          'harmony',
          req.kind,
          req.address,
          'HarmonyOS opened the dialer screen with the number prefilled; the call starts only if the user taps Call.'
        ]
      );
    }
  };
}

export async function prepareMessagesComposePlan(
  context: common.UIAbilityContext,
  args: Record<string, Object>
): Promise<NativePhoneWritePlan> {
  const draft = parseMessageDraft(args);
  const after = Wire.payload(
    ['action', 'recipients', 'body'],
    ['open_messages_composer', draft.recipients, draft.body]
  );
  return {
    before: Wire.payload([], []),
    after: after,
    execute: async (admit: () => boolean): Promise<Record<string, Object>> => {
      if (!admit()) throw new Error('phone_action_cancelled');
      const contactsParam = JSON.stringify(
        draft.recipients.map((num: string): Record<string, Object> => Wire.payload(['telephone'], [num]))
      );
      const want: Want = {
        bundleName: 'com.ohos.mms',
        abilityName: 'com.ohos.mms.MainAbility',
        parameters: {
          contactObjects: contactsParam,
          pageFlag: 'conversation',
          content: draft.body
        }
      };
      try {
        await context.startAbility(want);
      } catch (_) {
        const smsUri = 'sms:' + encodeURIComponent(draft.recipients.join(',')) + '?body=' + encodeURIComponent(draft.body);
        await context.startAbility({ action: 'ohos.want.action.sendData', uri: smsUri });
      }
      return Wire.payload(
        ['result', 'recipients', 'note'],
        [
          'opened_composer',
          draft.recipients,
          'Opened the system Messages composer prefilled with the draft. Nothing is sent unless the user taps Send.'
        ]
      );
    }
  };
}

// ============================================================================
// 7. On-Device Vision Intelligence (2 tools: phone_vision_ocr, phone_document_scan)
// ============================================================================

export async function runVisionOcr(args: Record<string, Object>): Promise<ExtendedToolResult> {
  if (!NativeVisionTools.isOcrSupported()) {
    return textResult('On-device OCR (CoreVisionKit) is not supported on this device.', true);
  }
  const uri = optionalText(args, 'uri') || optionalText(args, 'photo_id');
  if (!uri) {
    return textResult('uri or photo_id is required.', true);
  }
  const maxSize = intArg(args, 'max_size', 2048, 256, 4096);
  const res = await NativeVisionTools.recognizeStructuredFromUri(uri, maxSize);
  const blocks = res.blocks.map((b): Record<string, Object> => Wire.payload(
    ['text', 'lines'],
    [b.text, b.lines.map((l): Record<string, Object> => {
      const lineObj = Wire.payload(['text'], [l.text]);
      if (l.cornerPoints && l.cornerPoints.length > 0) {
        lineObj['box'] = l.cornerPoints.map((pt) => [pt.x, pt.y]);
      }
      return lineObj;
    })]
  ));
  return jsonResult(Wire.payload(
    ['text', 'blocks', 'block_count', 'characters', 'on_device', 'source'],
    [res.text, blocks, blocks.length, res.characters, true, 'CoreVisionKit textRecognition']
  ));
}

export async function runDocumentScan(
  args: Record<string, Object>,
  foregrounded: boolean
): Promise<ExtendedToolResult> {
  if (!NativeVisionTools.isDocScanSupported()) {
    return textResult('On-device DocumentScanner (VisionKit) is not supported on this device.', true);
  }
  if (!foregrounded) {
    return textResult('Persona must be open on screen to scan documents.', true);
  }
  const maxPages = intArg(args, 'max_pages', 5, 1, 20);
  const docTypeRaw = optionalText(args, 'doc_type') || 'doc';
  if (docTypeRaw !== 'doc' && docTypeRaw !== 'sheet') {
    return textResult('doc_type must be doc or sheet.', true);
  }
  const runOcr = args['run_ocr'] !== false;
  const uris: string[] = Array.isArray(args['uris'])
    ? (args['uris'] as Object[]).filter((u: Object) => typeof u === 'string').map((u: Object) => (u as string).trim()).filter(Boolean)
    : [];

  const scan = await NativeVisionTools.scanDocumentPages(maxPages, docTypeRaw, runOcr, uris);
  if (scan.cancelled) {
    return jsonResult(Wire.payload(
      ['cancelled', 'pages', 'page_count', 'combined_text', 'doc_type', 'on_device'],
      [true, [], 0, '', scan.docType, true]
    ));
  }
  const pages = scan.pages.map((p): Record<string, Object> => Wire.payload(
    ['index', 'uri', 'text', 'block_count'],
    [p.index, p.uri, p.text, p.blockCount]
  ));
  return jsonResult(Wire.payload(
    ['cancelled', 'pages', 'page_count', 'combined_text', 'doc_type', 'on_device'],
    [false, pages, pages.length, scan.combinedText, scan.docType, true]
  ));
}
