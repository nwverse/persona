import type { MemoryPressureTier } from './RuntimeMemoryBudget';

// Only durations and aggregate counters cross the diagnostics boundary. Absolute
// clocks, SDK event payloads and eviction targets stay out of the snapshot.
export interface StartupTiming {
  kind: 'cold' | 'warm';
  ttiMs: number;
  withinBudget: boolean;
}

export interface ColdTiming extends StartupTiming {
  create_to_window_ms: number;
  window_to_paint_ms: number;
  paint_to_interactive_ms: number;
}

export interface StartupSnapshot {
  cold_budget_ms: number;
  warm_budget_ms: number;
  cold?: ColdTiming;
  warm?: StartupTiming;
  warmCount: number;
}

const COLD_BUDGET_MS = 1500;
const WARM_BUDGET_MS = 400;

export class StartupTtiTracker {
  private created?: number;
  private window?: number;
  private painted?: number;
  private interactive?: number;
  private interrupted = false;
  private foreground?: number;
  private lastMs = 0;
  private warmMs = 0;
  private warmCount = 0;

  private advance(nowMs: number): number {
    if (Number.isFinite(nowMs)) this.lastMs = Math.max(this.lastMs, nowMs);
    return this.lastMs;
  }

  markAbilityCreate(nowMs: number): void {
    if (this.created === undefined) this.created = this.advance(nowMs);
  }

  markWindowStageCreate(nowMs: number): void {
    if (this.created !== undefined && this.window === undefined) this.window = this.advance(nowMs);
  }

  markFirstPaint(nowMs: number): void {
    if (this.window !== undefined && this.painted === undefined) this.painted = this.advance(nowMs);
  }

  markInteractive(nowMs: number): void {
    if (!this.interrupted && this.painted !== undefined && this.interactive === undefined) this.interactive = this.advance(nowMs);
  }

  markForeground(nowMs: number): void {
    if (this.foreground === undefined) this.foreground = this.advance(nowMs);
  }

  markWarmInteractive(nowMs: number): void {
    if (this.foreground === undefined) return;
    this.warmMs = this.advance(nowMs) - this.foreground;
    this.warmCount++;
    this.foreground = undefined;
  }

  markBackground(): void {
    // A launch abandoned before interactivity is not a cold TTI measurement.
    if (this.interactive === undefined) this.interrupted = true;
    this.foreground = undefined;
  }

  snapshot(): StartupSnapshot {
    const result: StartupSnapshot = {
      cold_budget_ms: COLD_BUDGET_MS, warm_budget_ms: WARM_BUDGET_MS, warmCount: this.warmCount
    };
    if (this.created !== undefined && this.window !== undefined && this.painted !== undefined &&
      this.interactive !== undefined) {
      const ttiMs = this.interactive - this.created;
      result.cold = {
        kind: 'cold', ttiMs, withinBudget: ttiMs <= COLD_BUDGET_MS,
        create_to_window_ms: this.window - this.created,
        window_to_paint_ms: this.painted - this.window,
        paint_to_interactive_ms: this.interactive - this.painted
      };
    }
    if (this.warmCount > 0) {
      result.warm = { kind: 'warm', ttiMs: this.warmMs, withinBudget: this.warmMs <= WARM_BUDGET_MS };
    }
    return result;
  }
}

class SampleRing<T> {
  private readonly capacity: number;
  private readonly items: T[] = [];
  private cursor = 0;

  constructor(capacity: number) { this.capacity = capacity; }

  push(item: T): void {
    this.items[this.cursor] = item;
    this.cursor = (this.cursor + 1) % this.capacity;
  }

  get size(): number { return this.items.length; }

  latest(): T | undefined {
    return this.items[(this.cursor + this.capacity - 1) % this.capacity];
  }

  values(): T[] {
    return this.items.slice(this.cursor).concat(this.items.slice(0, this.cursor));
  }
}

export interface FrameSample {
  durationMs: number;
  budgetMs: number;
  slowFrame: boolean;
  jankFrame: boolean;
  frozenFrame: boolean;
  hitchMs: number;
  atMs: number;
}

export interface FrameSnapshot {
  refreshHz: number;
  budgetMs: number;
  sampleCount: number;
  nominalFrames: number;
  slowFrames: number;
  jankFrames: number;
  frozenFrames: number;
  fps: number;
  meanMs: number;
  p95Ms: number;
  p99Ms: number;
  hitchMs: number;
  totalWindowMs: number;
  hitchTimeRatio: number;
  recentHitchesMs: number[];
}

export class FrameJankTracker {
  private readonly samples = new SampleRing<FrameSample>(300);
  private readonly hitches = new SampleRing<number>(50);
  private anchorNs?: number;
  private refreshHz = 60;

  constructor(refreshHz: number = 60) { this.setRefreshHz(refreshHz); }

  setRefreshHz(refreshHz: number): void {
    if (Number.isFinite(refreshHz) && refreshHz >= 24 && refreshHz <= 240) this.refreshHz = refreshHz;
  }

  onBackground(): void { this.anchorNs = undefined; }

  onFrame(timestampNs: number, targetTimestampNs?: number): void {
    if (!Number.isFinite(timestampNs) || timestampNs < 0 ||
      (this.anchorNs !== undefined && timestampNs <= this.anchorNs)) return;
    if (this.anchorNs !== undefined) {
      this.recordFrameDurationMs((timestampNs - this.anchorNs) / 1e6, timestampNs / 1e6);
    }
    this.anchorNs = timestampNs;
    // The SDK predicts the NEXT interval. Never infer a slower display from a missed vsync.
    if (targetTimestampNs !== undefined && targetTimestampNs > timestampNs) {
      const rate = 1e9 / (targetTimestampNs - timestampNs);
      this.setRefreshHz(Math.round(rate));
    }
  }

  recordFrameDurationMs(durationMs: number, nowMs: number = 0): void {
    if (!Number.isFinite(durationMs) || durationMs <= 0) return;
    const budgetMs = 1000 / this.refreshHz;
    // Inclusive counters: every frozen frame is also jank and slow. Count only
    // the excess over one vsync for a hitch, not the whole slow frame.
    const slowFrame = durationMs > 1.5 * budgetMs;
    const sample: FrameSample = {
      durationMs, budgetMs, slowFrame, jankFrame: durationMs > 2 * budgetMs,
      frozenFrame: durationMs >= 700, hitchMs: slowFrame ? durationMs - budgetMs : 0,
      atMs: nonnegative(nowMs)
    };
    this.samples.push(sample);
    if (slowFrame) this.hitches.push(sample.hitchMs);
  }

  snapshot(): FrameSnapshot {
    const durations: number[] = [];
    let slow = 0;
    let jank = 0;
    let frozen = 0;
    let hitchMs = 0;
    let total = 0;
    for (const sample of this.samples.values()) {
      durations.push(sample.durationMs);
      if (sample.slowFrame) slow++;
      if (sample.jankFrame) jank++;
      if (sample.frozenFrame) frozen++;
      hitchMs += sample.hitchMs;
      total += sample.durationMs;
    }
    durations.sort((a: number, b: number): number => a - b);
    const n = durations.length;
    return {
      refreshHz: this.refreshHz, budgetMs: 1000 / this.refreshHz, sampleCount: n,
      nominalFrames: n - slow, slowFrames: slow, jankFrames: jank, frozenFrames: frozen,
      fps: total > 0 ? 1000 * n / total : 0, meanMs: n ? total / n : 0,
      p95Ms: n ? durations[Math.ceil(n * 0.95) - 1] : 0,
      p99Ms: n ? durations[Math.ceil(n * 0.99) - 1] : 0,
      hitchMs, totalWindowMs: total, hitchTimeRatio: total > 0 ? hitchMs / total : 0,
      recentHitchesMs: this.hitches.values()
    };
  }
}

function nonnegative(value: number): number {
  return Number.isFinite(value) ? Math.max(0, value) : 0;
}

export interface MemorySample {
  rssKb: number;
  pssKb: number;
  vmHeapUsedKb: number;
  vmHeapTotalKb: number;
  nativeHeapKb: number;
  atMs: number;
}

export interface TrimMetrics {
  level: MemoryPressureTier;
  evictedFilesCount: number;
  evictedModulesCount: number;
  reclaimedVmKb: number;
}

export interface MemorySnapshot {
  sampleCount: number;
  rssKb: number;
  pssKb: number;
  vmHeapUsedKb: number;
  vmHeapTotalKb: number;
  nativeHeapKb: number;
  peakRssKb: number;
  peakPssKb: number;
  peakVmHeapUsedKb: number;
  peakNativeHeapKb: number;
  trimCount: number;
  lastTrim?: TrimMetrics;
  risingWindows: number;
  slopeWarning: boolean;
}

export class MemoryWatermarkTracker {
  private readonly samples = new SampleRing<MemorySample>(120);
  private readonly warningWindows: number;
  private readonly windowMs: number;
  private peakRssKb = 0;
  private peakPssKb = 0;
  private peakVmHeapUsedKb = 0;
  private peakNativeHeapKb = 0;
  private trimCount = 0;
  private lastTrim?: TrimMetrics;
  private trendBase?: MemorySample;
  private vmGrowth = 0;
  private rssGrowth = 0;
  private pssGrowth = 0;
  private nativeGrowth = 0;

  constructor(warningWindows: number = 3, windowMs: number = 30000) {
    this.warningWindows = Math.max(1, Math.floor(nonnegative(warningWindows)));
    this.windowMs = Math.max(1, nonnegative(windowMs));
  }

  recordSample(input: MemorySample): void {
    const sample: MemorySample = {
      rssKb: nonnegative(input.rssKb), pssKb: nonnegative(input.pssKb),
      vmHeapUsedKb: nonnegative(input.vmHeapUsedKb), vmHeapTotalKb: nonnegative(input.vmHeapTotalKb),
      nativeHeapKb: nonnegative(input.nativeHeapKb), atMs: nonnegative(input.atMs)
    };
    this.samples.push(sample);
    this.peakRssKb = Math.max(this.peakRssKb, sample.rssKb);
    this.peakPssKb = Math.max(this.peakPssKb, sample.pssKb);
    this.peakVmHeapUsedKb = Math.max(this.peakVmHeapUsedKb, sample.vmHeapUsedKb);
    this.peakNativeHeapKb = Math.max(this.peakNativeHeapKb, sample.nativeHeapKb);
    const base = this.trendBase;
    if (!base) {
      this.trendBase = sample;
    } else if (sample.atMs - base.atMs >= this.windowMs) {
      // Keep independent streaks: a missing VM counter cannot hide a rising RSS.
      this.vmGrowth = this.growth(this.vmGrowth, base.vmHeapUsedKb, sample.vmHeapUsedKb);
      this.rssGrowth = this.growth(this.rssGrowth, base.rssKb, sample.rssKb);
      this.pssGrowth = this.growth(this.pssGrowth, base.pssKb, sample.pssKb);
      this.nativeGrowth = this.growth(this.nativeGrowth, base.nativeHeapKb, sample.nativeHeapKb);
      this.trendBase = sample;
    }
  }

  private growth(streak: number, before: number, after: number): number {
    return before > 0 && after > before ? streak + 1 : 0;
  }

  recordTrim(level: MemoryPressureTier, files: number, modules: number,
    beforeVmKb: number, afterVmKb: number): void {
    // A missing post-trim reading must never look like the entire heap was freed.
    const reclaimed = afterVmKb > 0 ? nonnegative(beforeVmKb - afterVmKb) : 0;
    const safeLevel: MemoryPressureTier = level === 'moderate' || level === 'low' || level === 'critical' ? level : 'normal';
    this.trimCount++;
    this.lastTrim = {
      level: safeLevel, evictedFilesCount: nonnegative(files), evictedModulesCount: nonnegative(modules),
      reclaimedVmKb: reclaimed
    };
    if (reclaimed > 0) this.resetTrend();
  }

  resetTrend(): void {
    this.vmGrowth = 0;
    this.rssGrowth = 0;
    this.pssGrowth = 0;
    this.nativeGrowth = 0;
    this.trendBase = undefined;
  }

  snapshot(): MemorySnapshot {
    const latest = this.samples.latest();
    const risingWindows = Math.max(this.vmGrowth, this.rssGrowth, this.pssGrowth, this.nativeGrowth);
    const result: MemorySnapshot = {
      sampleCount: this.samples.size,
      rssKb: latest?.rssKb ?? 0, pssKb: latest?.pssKb ?? 0, nativeHeapKb: latest?.nativeHeapKb ?? 0,
      vmHeapUsedKb: latest?.vmHeapUsedKb ?? 0, vmHeapTotalKb: latest?.vmHeapTotalKb ?? 0,
      peakRssKb: this.peakRssKb, peakPssKb: this.peakPssKb,
      peakVmHeapUsedKb: this.peakVmHeapUsedKb, peakNativeHeapKb: this.peakNativeHeapKb,
      trimCount: this.trimCount, risingWindows,
      slopeWarning: risingWindows >= this.warningWindows
    };
    if (this.lastTrim) result.lastTrim = { ...this.lastTrim };
    return result;
  }
}

export interface PerfDiagnosticsSnapshot {
  startup: StartupSnapshot;
  frames: FrameSnapshot;
  memory: MemorySnapshot;
  appFreezes: number;
  mainThreadJanks: number;
  resourceOverlimits: number;
  status: 'ok' | 'degraded';
}
