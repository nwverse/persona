import { BackgroundProjection, projectionText } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectMainChatBackgroundOrFallback } from './CoreProjections.ts';
import type { MainChatDetachCategory, MainChatDetachEvidence } from './MainChatBackgroundDetach.ts';

const categories = new BackgroundProjection(8);

export function bindMainChatBackgroundCore(worker: ProjectionWorker | undefined): void { categories.bind(worker); }
export function clearMainChatBackgroundCore(): void { categories.clear(); }

const flags: readonly string[] = [
  'has_items', 'supervision_user', 'owner_request_context', 'owner_subscribed', 'owner_quoted', 'quiet_scheduled_run',
  'has_notify_user', 'has_ask_user', 'has_urgent_call', 'has_user_facing_task_review', 'waiting_on_owner',
  'has_terminal_error_or_refusal', 'absorbed_owner_message', 'wake'
];
const tags: Record<string, readonly string[]> = {
  'source_kind': ['', 'supervision', 'conversation', 'patrol', 'followup', 'scheduled_task'],
  'source_push': ['', 'asked'],
  'injected_kind': ['', 'task_notice', 'extension_event', 'system', 'followup'],
  'injected_state': ['', 'supervise', 'done', 'failed', 'interrupted', 'needs', 'info', 'warning', 'critical',
    'limit_continue', 'limit_fallback', 'wake', 'once', 'daily', 'interval'],
  'supervision_level': ['', 'user', 'info', 'triage'],
  'owner_alert': ['', 'none'], 'unrecovered_error': ['', 'none']
};

// Only the opening evidence assembled by the reader. Keep tool inventories, receipt grammars,
// cut-off text and extension fields local. Never key a hit on a lossy JSON serialization.
function snapshot(ev: MainChatDetachEvidence): string {
  if (!ev || Object.getPrototypeOf(ev) !== Object.prototype || 'toJSON' in ev ||
    !Object.prototype.hasOwnProperty.call(ev, 'has_items')) return '';
  for (const key of Object.getOwnPropertyNames(ev)) {
    const field = Object.getOwnPropertyDescriptor(ev, key);
    if (!field?.enumerable || field.get || field.set) return '';
    const value: Object = field.value;
    if (flags.includes(key)) {
      if (typeof value !== 'boolean') return '';
    } else if (key === 'source_title') {
      if (!projectionText(value, 512) || /[\u0085\uFEFF]/.test(value)) return '';
    } else if (!Object.prototype.hasOwnProperty.call(tags, key) || typeof value !== 'string' || !tags[key].includes(value)) {
      return '';
    }
  }
  // Only Rust synthesizes a missing source from a quiet follow-up or a bare supervision level.
  if (!ev.source_kind && (ev.injected_kind === 'followup' || (ev.supervision_level && !ev.injected_state))) return '';
  return JSON.stringify(ev);
}

export function projectedDetachCategory(ev: MainChatDetachEvidence,
  pureTS: () => MainChatDetachCategory): MainChatDetachCategory {
  if (!categories.enabled) return pureTS();
  let input: string;
  try { input = snapshot(ev); } catch (_) { return pureTS(); }
  if (!input) return pureTS();
  return projectMainChatBackgroundOrFallback(input, (raw: string): MainChatDetachCategory => JSON.parse(raw) as MainChatDetachCategory,
    (): MainChatDetachCategory => {
      const local = pureTS();
      // JSON "" means keep the round inline. A failed worker returns no JSON at all.
      if (categories.canSubmit) categories.read(input, JSON.stringify(local));
      return local;
    }, categories);
}
