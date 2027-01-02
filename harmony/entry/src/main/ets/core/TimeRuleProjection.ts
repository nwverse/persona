import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectTimeRuleOrFallback } from './CoreProjections.ts';
import type { CalendarDayParts, WhenForm, WhenUnitsForm } from './TimeRule.ts';

const forms = new BackgroundProjection(16);

export function bindTimeRuleCore(worker: ProjectionWorker | undefined): void {
  forms.bind(worker);
}

export function clearTimeRuleCore(): void {
  forms.clear();
}

interface DateReply {
  form: 'date';
  date: string;
  shows_year: boolean;
}

function encode(value: WhenForm): string {
  if (value.form !== 'date') return JSON.stringify(value);
  const date: DateReply = { form: 'date', date: value.date, shows_year: value.showsYear };
  return JSON.stringify(date);
}

function decode(raw: string, at: CalendarDayParts, now: CalendarDayParts): WhenForm | undefined {
  if (raw === '{"form":"just_now"}') return { form: 'just_now' };
  const reply = JSON.parse(raw) as DateReply | WhenUnitsForm;
  if (reply.form === 'date') {
    const date: WhenForm = { form: 'date', date: at.key, showsYear: at.year !== now.year };
    return encode(date) === raw ? date : undefined;
  }
  if (reply.form !== 'minutes' && reply.form !== 'hours') return undefined;
  const count = reply.count;
  if (!Number.isInteger(count) || count < 1 || count > (reply.form === 'minutes' ? 59 : 23)) return undefined;
  const units: WhenForm = { form: reply.form, count };
  return encode(units) === raw ? units : undefined;
}

function supported(ms: number, day: CalendarDayParts): boolean {
  return Number.isSafeInteger(ms) && ms >= 0 && ms <= 253402300799999 && day.year > 0 && day.year <= 9999;
}

// The two days are resolved by the caller, including across DST. No clock or zone lookup here.
export function projectedWhenForm(atMs: number, nowMs: number, at: CalendarDayParts, now: CalendarDayParts,
  pureTS: (atMs: number, nowMs: number, at: CalendarDayParts, now: CalendarDayParts) => WhenForm): WhenForm {
  if (!forms.enabled || !supported(atMs, at) || !supported(nowMs, now)) return pureTS(atMs, nowMs, at, now);
  const key = `${atMs}/${nowMs}/${at.key}/${now.key}`;
  return projectTimeRuleOrFallback(key, (raw: string) => decode(raw, at, now), (): WhenForm => {
    const local = pureTS(atMs, nowMs, at, now);
    if (forms.canSubmit) {
      const calendar: Record<string, Object> = { 'source': 'local', 'at': [at.year, at.month, at.day], 'now': [now.year, now.month, now.day] };
      const request: Record<string, Object> = { 'at': new Date(atMs).toISOString(), 'now': new Date(nowMs).toISOString(), 'calendar': calendar };
      // The legacy reader rounds seconds first. Do not reuse a different threshold or a different day.
      forms.read(JSON.stringify(request), encode(local), key);
    }
    return local;
  }, forms);
}
