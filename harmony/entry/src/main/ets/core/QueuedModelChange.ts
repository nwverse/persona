import { extractDriverDescriptor, resolveDriver } from './DriverDescriptor.ts';
import { catalogModelName, explicitEffort } from './ModelDisplay.ts';

type Fields = Record<string, Object>;

export interface PendingModel {
  model: string;
  effort: string;
  error: string;
}

export interface ModelQueueState {
  enabled: boolean;
  busy: boolean;
  pending?: PendingModel;
}

export interface ModelPickPlan {
  // A queued model and a waiting engine switch are mutually exclusive. Clear the latter first.
  clearLauncher: string;
  body?: Fields;
}

function text(row: Fields, key: string): string {
  const value = row[key];
  return typeof value === 'string' ? (value as string).trim() : '';
}

// An explicit empty startup choice means “launcher default”, not the running variant ID.
export function queueRunningModel(data: Fields, fallback: string = 'default'): string {
  return text(data, 'requested_model') || text(data, 'model') || fallback;
}

export function isAntigravity(data: Fields): boolean {
  return resolveDriver({ agent: text(data, 'agent'), agentType: text(data, 'agent_type'),
    launcher: text(data, 'launcher'), driver: extractDriverDescriptor(data) }).family === 'agy';
}

interface EffortVariant {
  base: string;
  level: string;
  window: string;
}

function effortVariant(id: string): EffortVariant | undefined {
  const parts = /^(.+)-(low|medium|high|xhigh|max)(\[1m\])?$/i.exec(id.trim());
  if (!parts || /^(?:.*\/)?gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$/i.test(parts[1])) return undefined;
  return { base: parts[1], level: parts[2].toLowerCase(), window: parts[3] || '' };
}

export function resolveAgyEffortVariant(id: string, effort: string): string {
  const variant = effortVariant(id), level = effort.trim().toLowerCase();
  if (!variant || !['low', 'medium', 'high', 'xhigh', 'max'].includes(level)) return '';
  return variant.base + '-' + level + variant.window;
}

// Compare wire identities, not display names. A catalog alias (not the default sentinel) can be the running model.
function catalogID(id: string, catalog: Fields[]): string {
  const key = id.toLowerCase();
  if (!key) return '';
  if (catalog.some((item: Fields): boolean => text(item, 'id').toLowerCase() === key)) return key;
  const resolved = catalog.find((item: Fields): boolean => text(item, 'id') !== 'default' && text(item, 'resolved').toLowerCase() === key);
  return resolved ? text(resolved, 'id').toLowerCase() : key;
}

export function waitingModel(state: ModelQueueState, catalog: Fields[], id: string): boolean {
  const pick = state.pending;
  return !!pick && !pick.error && catalogID(pick.model, catalog) === id.toLowerCase();
}

export function waitingEffort(state: ModelQueueState, data: Fields, running: string): string {
  const pick = state.pending;
  if (!pick || pick.error) return '';
  if (pick.effort) return pick.effort !== text(data, 'effort') ? pick.effort : '';
  if (!isAntigravity(data)) return '';
  const next = effortVariant(pick.model), current = effortVariant(running);
  return next && current && next.base === current.base && next.level !== current.level ? next.level : '';
}

export function pendingModelNote(pick: PendingModel | undefined, current: string, catalog: Fields[], tr: (key: string) => string): string {
  if (!pick) return '';
  const item = catalog.find((entry: Fields): boolean => text(entry, 'id').toLowerCase() === pick.model.toLowerCase());
  const name = pick.model === 'default' ? tr('rm_default_row') : catalogModelName(pick.model, item ? text(item, 'name') : '');
  // Never render the runtime's raw error in the composer.
  return (pick.error ? tr('model_queue_failed') : tr('model_queue_after_reply'))
    .replace('{model}', () => name || pick.model).replace('{current}', () => current || tr('token_usage_unknown_model'));
}

/** Undefined keeps the normal single-field path. A plan without a body is an intentional no-op. */
export function queuedModelPlan(state: ModelQueueState, data: Fields, catalog: Fields[], running: string,
  field: string, value: string, waitingLauncher: string, launcher: string): ModelPickPlan | undefined {
  const keep: ModelPickPlan = { clearLauncher: '' };
  const cancel: ModelPickPlan = { clearLauncher: '', body: { cancel_queued_model: true } };
  if (field === 'cancel_queued_model') return state.enabled && state.pending ? cancel : keep;
  if (!state.enabled || !state.busy) return undefined;
  const agy = isAntigravity(data);
  let id = value;
  if (field === 'effort' && agy) {
    // An effort alone would modify the reply in progress. Never fall back to that write.
    id = resolveAgyEffortVariant(running, value);
    if (!id) return keep;
  } else if (field !== 'model' && field !== 'custom_model') return undefined;
  if (!id) return keep;
  const target = catalogID(id, catalog);
  if (target === catalogID(running, catalog)) return state.pending ? cancel : keep;
  const choice = catalog.find((entry: Fields): boolean => text(entry, 'id').toLowerCase() === target);
  const levels = choice ? choice['efforts'] : undefined;
  const before = explicitEffort(text(data, 'effort'));
  const effort = !agy && before && Array.isArray(levels) && levels.includes(before) ? before : '';
  if (waitingModel(state, catalog, target) && state.pending?.effort === effort) return keep;
  const body: Fields = { model: id, queue: true };
  if (effort) body['effort'] = effort;
  return { clearLauncher: waitingLauncher && waitingLauncher !== launcher ? launcher : '', body };
}
