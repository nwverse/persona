import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';

const count = new BackgroundProjection(32);

export function bindTokenFormatCore(worker: ProjectionWorker | undefined): void {
  count.bind(worker);
}

export function clearTokenFormatCore(): void {
  count.clear();
}

interface TokenLabel {
  text: string;
}

export function projectedTokenCount(n: number, pureTS: (n: number) => string): string {
  if (!count.enabled || !Number.isSafeInteger(n) || n < 0) return pureTS(n);
  // HarmonyOS divides before rounding. The default decimal mode differs at ties such as 1005.
  // A safe integer has a unique decimal spelling. Avoid serializing two objects on every list row.
  const input = '{"tokens":' + String(n) + ',"rounding":"binary64"}';
  const cached = count.cached(input);
  if (!cached) {
    const local = pureTS(n);
    if (count.canSubmit) {
      const label: TokenLabel = { text: local };
      count.read(input, JSON.stringify(label));
    }
    return local;
  }
  try {
    const label = JSON.parse(cached) as TokenLabel;
    if (typeof label.text === 'string' && /^\d+(?:\.\d{1,2})?[KMBT]?$/.test(label.text)) return label.text;
  } catch (_) {
    return pureTS(n);
  }
  return pureTS(n);
}
