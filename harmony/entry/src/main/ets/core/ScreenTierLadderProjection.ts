import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectScreenTierLadderOrFallback } from './CoreProjections.ts';
import type { ScreenVideoQualityBias, ScreenVideoTier } from './ScreenVideoProtocol.ts';

const ladders = new BackgroundProjection(8);

export function bindScreenTierLadderCore(worker: ProjectionWorker | undefined): void { ladders.bind(worker); }
export function clearScreenTierLadderCore(): void { ladders.clear(); }

function int32(value: number): boolean {
  return Number.isInteger(value) && !Object.is(value, -0) && value >= -2147483648 && value <= 2147483647;
}

// The two scale fields are doubles, even on an integral step. Compare the complete ordered
// wire reply before parsing: a rounded ratio, missing fallback or duplicate key is not a hit.
function decimal(value: number): string { return Number.isInteger(value) ? `${value}.0` : String(value); }

function expected(tiers: ScreenVideoTier[]): string {
  const rows = tiers.map((t: ScreenVideoTier): string =>
    `{"scale":${decimal(t.scale)},"fps":${t.fps},"width":${t.width},"height":${t.height},` +
    `"minKbps":${t.minKbps},"maxKbps":${t.maxKbps},"pixelsPerPoint":${decimal(t.pixelsPerPoint)}}`);
  return '[' + rows.join(',') + ']';
}

export function projectedTierLadder(pointsW: number, pointsH: number, pixelsW: number, pixelsH: number,
  maxSize: number, bias: ScreenVideoQualityBias, capKbps: number, maxFps: number,
  pureTS: () => ScreenVideoTier[]): ScreenVideoTier[] {
  // Local planning falls back per axis, Rust switches both axes at once. There is no codec
  // parameter here: the native default and H.264 currently have identical rate factors.
  if (!ladders.enabled || ![pointsW, pointsH, pixelsW, pixelsH, maxSize, capKbps, maxFps].every(int32) ||
    (pointsW > 0) !== (pointsH > 0) || (bias !== 'auto' && bias !== 'sharper' && bias !== 'smoother')) return pureTS();
  const request: Record<string, Object> = { 'points': [pointsW, pointsH], 'pixels': [pixelsW, pixelsH],
    'maxSize': maxSize, 'bias': bias, 'capKbps': capKbps, 'maxFps': maxFps };
  const input = JSON.stringify(request);
  return projectScreenTierLadderOrFallback(input, (raw: string): ScreenVideoTier[] => JSON.parse(raw) as ScreenVideoTier[],
    (): ScreenVideoTier[] => {
      const tiers = pureTS();
      if (ladders.canSubmit) ladders.read(input, expected(tiers));
      return tiers;
    }, ladders);
}
