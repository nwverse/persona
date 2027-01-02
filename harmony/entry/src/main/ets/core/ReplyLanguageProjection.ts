import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectReplyLanguageOrFallback } from './CoreProjections.ts';

const replies = new BackgroundProjection(4);

export function bindReplyLanguageCore(worker: ProjectionWorker | undefined): void { replies.bind(worker); }
export function clearReplyLanguageCore(): void { replies.clear(); }

type Language = string | undefined | null;
type Offer = (hint: Language, target: string) => boolean;
interface ReplyDecision {
  lang: string | null;
  offer: Record<string, boolean>;
}

function encode(hint: string, family: string, offer: Offer): string {
  const decision: ReplyDecision = { lang: family || null, offer: {
    'en': offer(hint, 'en'), 'ja': offer(hint, 'ja'), 'zh-Hans': offer(hint, 'zh-Hans')
  } };
  return JSON.stringify(decision);
}

/** Only the model has the reply itself. A tag alone is never input to language detection.
 * Keep both the hub hint and all three local offers authoritative, including an inconclusive hint. */
export function projectedReplyOffer(hint: Language, target: string, text: string | undefined,
  family: (tag: Language) => string, pureTS: Offer): boolean {
  if (!replies.enabled || typeof text !== 'string' || !text || text.length > 16384 || /[\ud800-\udfff]/u.test(text) ||
    typeof hint !== 'string' || hint.length > 128 || typeof target !== 'string' || target.length > 128) {
    return pureTS(hint, target);
  }
  const key = JSON.stringify([hint, target, text]);
  if (key.length > 65536) return pureTS(hint, target);
  const locale = family(target);
  const tag = locale === 'zh' ? 'zh-Hans' : locale;
  if (tag !== 'zh-Hans' && tag !== 'en' && tag !== 'ja') return pureTS(hint, target);
  return projectReplyLanguageOrFallback(key, (raw: string): boolean | undefined => {
    // Only an exact encoding from the cold comparison can be in this cache.
    const decision = JSON.parse(raw) as ReplyDecision;
    const value = decision.offer[tag];
    return typeof value === 'boolean' ? value : undefined;
  }, (): boolean => {
    const local = pureTS(hint, target);
    if (replies.canSubmit) {
      const source = family(hint);
      if (source === 'en' || source === 'zh' || source === 'ja' || !hint.trim()) {
        const request: Record<string, string> = { 'text': text };
        replies.read(JSON.stringify(request), encode(hint, source, pureTS), key);
      }
    }
    return local;
  }, replies);
}
