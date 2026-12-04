/**
 * Pure-TS multi-card FormKit desktop widget projections, privacy sanitization,
 * and interactive widget event / pending-toggle queue state machine.
 * Strictly strips tokens, secrets, passwords, SSH keys, cookies, and credentialed URLs.
 */

import { TokenFormat } from './TokenFormat.ts';

export const WIDGET_CARDS_VERSION: number = 1;
export const WIDGET_MAX_TODOS: number = 6;
export const WIDGET_TODO_TITLE_MAX_LEN: number = 72;
export const WIDGET_NAME_MAX_LEN: number = 64;
export const WIDGET_PENDING_TOGGLES_LIMIT: number = 32;

export const WIDGET_STORE_NAME: string = 'persona_widget_store';
export const WIDGET_STORE_SNAPSHOT_KEY: string = 'snapshot';
export const WIDGET_STORE_CARDS_KEY: string = 'cards_snapshot';
export const WIDGET_STORE_FORM_IDS_KEY: string = 'form_ids';
export const WIDGET_STORE_FORM_DIMS_KEY: string = 'form_dims';
export const WIDGET_STORE_FORM_NAMES_KEY: string = 'form_names';
export const WIDGET_STORE_PENDING_TOGGLES_KEY: string = 'pending_todo_toggles';
export const WIDGET_STORE_RECONCILE_FLAG_KEY: string = 'work_reconcile_needed';
export const WIDGET_STORE_LAST_BG_REFRESH_KEY: string = 'work_last_refresh_at';

export type WidgetFormName =
  | 'PersonaWidgetCard'
  | 'TodosInteractiveWidget'
  | 'AgentsPulseWidget'
  | 'UsageComputersWidget'
  | 'QuickRecordWidget';

export interface WidgetTodoItem {
  id: string;
  title: string;
  done: boolean;
  urgent: boolean;
  dueLabel: string;
  stage: string;
}

export interface WidgetTodoSource {
  id: string;
  title: string;
  done: boolean;
  urgent: boolean;
  dueDate: string;
  dueAt: string;
  stage: string;
  state: string;
}

export interface WidgetAgentSource {
  machine: string;
  session: string;
  title: string;
  state: string;
  needsYou: boolean;
  working: boolean;
  unread: boolean;
  archived: boolean;
  assistant: boolean;
}

export interface WidgetComputerSource {
  id: string;
  name: string;
  online: boolean;
}

export interface WidgetPendingTodoToggle {
  todoId: string;
  done: boolean;
  queuedAt: number;
}

export interface WidgetCardsSnapshot {
  version: number;
  todos: WidgetTodoItem[];
  openTodos: number;
  pendingToggleCount: number;
  needsYouCount: number;
  workingCount: number;
  idleCount: number;
  unreadCount: number;
  topAgentTitle: string;
  topAgentState: string;
  topAgentMachine: string;
  topAgentSession: string;
  todayTokens: string;
  todayTokensRaw: number;
  onlineComputers: number;
  totalComputers: number;
  topComputerName: string;
  reconcilePendingCount: number;
  updatedAt: number;
  lastBackgroundRefreshAt: number;
  demoMode: boolean;
}

export interface WidgetCardsBuildInput {
  todos?: readonly WidgetTodoSource[];
  agents?: readonly WidgetAgentSource[];
  computers?: readonly WidgetComputerSource[];
  pendingDecisionsCount?: number;
  todayTokens?: number;
  pendingToggles?: readonly WidgetPendingTodoToggle[];
  reconcilePendingCount?: number;
  updatedAt?: number;
  lastBackgroundRefreshAt?: number;
  demoMode?: boolean;
  nowMs?: number;
}

export interface ParsedWidgetFormEvent {
  op: 'toggle_todo' | 'refresh' | 'unknown';
  todoId: string;
}

export interface TodoToggleApplyResult {
  snapshot: WidgetCardsSnapshot;
  pendingToggles: WidgetPendingTodoToggle[];
  changed: boolean;
  nextDone: boolean;
}

const SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bBearer\s+[A-Za-z0-9._\-]{8,}/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:token|password|secret|apikey|api_key|cookie)\s*[:=]\s*\S+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z ]*PRIVATE KEY-----/i
];

function clampNonNegativeInt(value: Object | number | undefined, fallback: number = 0): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  return Math.max(0, Math.floor(value));
}

function stripControlChars(raw: string): string {
  let out = '';
  for (let i = 0; i < raw.length; i++) {
    const code = raw.charCodeAt(i);
    out += code < 0x20 || code === 0x7f ? ' ' : raw.charAt(i);
  }
  return out.replace(/\s+/g, ' ').trim();
}

function hasSensitiveText(value: string): boolean {
  for (let i = 0; i < SENSITIVE_PATTERNS.length; i++) {
    if (SENSITIVE_PATTERNS[i].test(value)) return true;
  }
  return false;
}

export function sanitizeWidgetLabel(raw: Object | string | undefined, maxLen: number): string {
  if (typeof raw !== 'string') return '';
  const cleaned = stripControlChars(raw);
  if (!cleaned || hasSensitiveText(cleaned)) return '';
  if (cleaned.length <= maxLen) return cleaned;
  return cleaned.slice(0, Math.max(1, maxLen - 1)).trimEnd() + '…';
}

export function sanitizeWidgetId(raw: Object | string | undefined): string {
  if (typeof raw !== 'string') return '';
  if (/[\u0000-\u001f\u007f]/.test(raw)) return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 128) return '';
  if (hasSensitiveText(trimmed)) return '';
  return trimmed;
}

export function normalizeWidgetFormName(raw: Object | string | undefined): WidgetFormName {
  if (raw === 'TodosInteractiveWidget') return 'TodosInteractiveWidget';
  if (raw === 'AgentsPulseWidget') return 'AgentsPulseWidget';
  if (raw === 'UsageComputersWidget') return 'UsageComputersWidget';
  if (raw === 'QuickRecordWidget') return 'QuickRecordWidget';
  return 'PersonaWidgetCard';
}

function formatDayKey(nowMs: number): string {
  const dt = new Date(nowMs);
  const y = String(dt.getFullYear());
  const m = String(dt.getMonth() + 1).padStart(2, '0');
  const d = String(dt.getDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
}

function resolveDueLabel(dueDate: string, dueAt: string, todayKey: string): string {
  const raw = (dueDate || dueAt || '').trim();
  if (!raw) return '';
  const dayPart = raw.length >= 10 ? raw.slice(0, 10) : raw;
  if (dayPart === todayKey) return 'today';
  if (/^\d{4}-\d{2}-\d{2}$/.test(dayPart)) {
    return dayPart < todayKey ? 'overdue' : dayPart.slice(5);
  }
  return '';
}

function todoSortWeight(item: WidgetTodoItem): number {
  let score = 0;
  if (item.done) score += 1000;
  if (item.urgent) score -= 200;
  if (item.dueLabel === 'overdue') score -= 120;
  else if (item.dueLabel === 'today') score -= 80;
  else if (item.dueLabel) score -= 20;
  return score;
}

export function defaultWidgetCardsSnapshot(): WidgetCardsSnapshot {
  return {
    version: WIDGET_CARDS_VERSION,
    todos: [],
    openTodos: 0,
    pendingToggleCount: 0,
    needsYouCount: 0,
    workingCount: 0,
    idleCount: 0,
    unreadCount: 0,
    topAgentTitle: '',
    topAgentState: '',
    topAgentMachine: '',
    topAgentSession: '',
    todayTokens: '0',
    todayTokensRaw: 0,
    onlineComputers: 0,
    totalComputers: 0,
    topComputerName: '',
    reconcilePendingCount: 0,
    updatedAt: 0,
    lastBackgroundRefreshAt: 0,
    demoMode: false
  };
}

/**
 * Projects ClientModel collections into a privacy-safe multi-card snapshot.
 * Overlays any queued local widget todo toggles so optimistic checkmarks persist until Hub sync.
 */
export function buildWidgetCardsSnapshot(input: WidgetCardsBuildInput): WidgetCardsSnapshot {
  const nowMs = typeof input.nowMs === 'number' && Number.isFinite(input.nowMs) && input.nowMs > 0
    ? input.nowMs
    : Date.now();
  const todayKey = formatDayKey(nowMs);
  const pendingToggles = sanitizePendingTodoToggles(input.pendingToggles || []);
  const pendingMap = new Map<string, boolean>();
  for (let i = 0; i < pendingToggles.length; i++) {
    pendingMap.set(pendingToggles[i].todoId, pendingToggles[i].done);
  }

  // 1. Todos projection
  const projectedTodos: WidgetTodoItem[] = [];
  let openTodos = 0;
  const srcTodos = input.todos || [];
  for (let i = 0; i < srcTodos.length; i++) {
    const raw = srcTodos[i];
    const id = sanitizeWidgetId(raw.id);
    if (!id) continue;
    const title = sanitizeWidgetLabel(raw.title, WIDGET_TODO_TITLE_MAX_LEN);
    if (!title) continue;
    const stateLower = (raw.state || '').toLowerCase();
    const baseDone = raw.done || stateLower === 'done' || stateLower === 'completed';
    const done = pendingMap.has(id) ? (pendingMap.get(id) === true) : baseDone;
    if (!done) openTodos++;
    const dueLabel = resolveDueLabel(raw.dueDate, raw.dueAt, todayKey);
    const urgent = raw.urgent || stateLower === 'needs_you' || dueLabel === 'overdue';
    projectedTodos.push({
      id: id,
      title: title,
      done: done,
      urgent: urgent,
      dueLabel: dueLabel,
      stage: sanitizeWidgetLabel(raw.stage, 24)
    });
  }
  projectedTodos.sort((a: WidgetTodoItem, b: WidgetTodoItem) => {
    const diff = todoSortWeight(a) - todoSortWeight(b);
    return diff !== 0 ? diff : a.id.localeCompare(b.id);
  });
  const visibleTodos = projectedTodos.slice(0, WIDGET_MAX_TODOS);

  // 2. Agents pulse projection
  let needsYouCount = 0;
  let workingCount = 0;
  let idleCount = 0;
  let unreadCount = 0;
  let topNeeds: WidgetAgentSource | undefined;
  let topWorking: WidgetAgentSource | undefined;
  let topFallback: WidgetAgentSource | undefined;

  const srcAgents = input.agents || [];
  for (let i = 0; i < srcAgents.length; i++) {
    const agent = srcAgents[i];
    if (agent.archived || agent.assistant) continue;
    const st = (agent.state || '').toLowerCase();
    const isNeeds = agent.needsYou || st === 'needs_you' || st === 'blocked';
    const isWorking = !isNeeds && (agent.working || st === 'working' || st === 'running');
    const isUnread = !isNeeds && !isWorking && (agent.unread || st === 'unread' || st === 'done');
    if (isNeeds) {
      needsYouCount++;
      if (!topNeeds) topNeeds = agent;
    } else if (isWorking) {
      workingCount++;
      if (!topWorking) topWorking = agent;
    } else {
      idleCount++;
      if (isUnread) unreadCount++;
      if (!topFallback) topFallback = agent;
    }
  }
  const pendingDecisions = clampNonNegativeInt(input.pendingDecisionsCount, 0);
  if (pendingDecisions > needsYouCount) {
    needsYouCount = pendingDecisions;
  }
  const chosenAgent = topNeeds || topWorking || topFallback;
  const topAgentState = topNeeds
    ? 'needs_you'
    : topWorking
      ? 'working'
      : chosenAgent
        ? 'idle'
        : '';

  // 3. Usage & computers projection (NEVER fabricate tokens!)
  const rawTokens = clampNonNegativeInt(input.todayTokens, 0);
  const formattedTokens = rawTokens > 0 ? TokenFormat.count(rawTokens) : '0';

  const srcComputers = input.computers || [];
  let onlineComputers = 0;
  let topComputerName = '';
  for (let i = 0; i < srcComputers.length; i++) {
    const comp = srcComputers[i];
    if (comp.online) {
      onlineComputers++;
      if (!topComputerName) {
        topComputerName = sanitizeWidgetLabel(comp.name || comp.id, WIDGET_NAME_MAX_LEN);
      }
    }
  }

  return {
    version: WIDGET_CARDS_VERSION,
    todos: visibleTodos,
    openTodos: openTodos,
    pendingToggleCount: pendingToggles.length,
    needsYouCount: needsYouCount,
    workingCount: workingCount,
    idleCount: idleCount,
    unreadCount: unreadCount,
    topAgentTitle: chosenAgent ? sanitizeWidgetLabel(chosenAgent.title, WIDGET_NAME_MAX_LEN) : '',
    topAgentState: topAgentState,
    topAgentMachine: chosenAgent ? sanitizeWidgetId(chosenAgent.machine) : '',
    topAgentSession: chosenAgent ? sanitizeWidgetId(chosenAgent.session) : '',
    todayTokens: formattedTokens,
    todayTokensRaw: rawTokens,
    onlineComputers: onlineComputers,
    totalComputers: srcComputers.length,
    topComputerName: topComputerName,
    reconcilePendingCount: clampNonNegativeInt(input.reconcilePendingCount, 0),
    updatedAt: clampNonNegativeInt(input.updatedAt, nowMs),
    lastBackgroundRefreshAt: clampNonNegativeInt(input.lastBackgroundRefreshAt, 0),
    demoMode: input.demoMode === true
  };
}

export function sanitizePendingTodoToggles(
  items: readonly WidgetPendingTodoToggle[]
): WidgetPendingTodoToggle[] {
  const byId = new Map<string, WidgetPendingTodoToggle>();
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    const todoId = sanitizeWidgetId(item.todoId);
    if (!todoId) continue;
    byId.set(todoId, {
      todoId: todoId,
      done: item.done === true,
      queuedAt: clampNonNegativeInt(item.queuedAt, 0)
    });
  }
  const out = Array.from(byId.values());
  out.sort((a: WidgetPendingTodoToggle, b: WidgetPendingTodoToggle) => a.queuedAt - b.queuedAt);
  return out.slice(-WIDGET_PENDING_TOGGLES_LIMIT);
}

export function parsePendingTodoToggles(raw: string | undefined | null): WidgetPendingTodoToggle[] {
  if (typeof raw !== 'string' || !raw.trim()) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const list = parsed as Object[];
    const collected: WidgetPendingTodoToggle[] = [];
    for (let i = 0; i < list.length; i++) {
      const entry = list[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const rec = entry as Record<string, Object>;
      const todoId = sanitizeWidgetId(rec['todoId']);
      if (!todoId) continue;
      collected.push({
        todoId: todoId,
        done: rec['done'] === true,
        queuedAt: clampNonNegativeInt(rec['queuedAt'], 0)
      });
    }
    return sanitizePendingTodoToggles(collected);
  } catch (_) {
    return [];
  }
}

export function serializePendingTodoToggles(items: readonly WidgetPendingTodoToggle[]): string {
  return JSON.stringify(sanitizePendingTodoToggles(items));
}

export function parseWidgetCardsSnapshot(raw: string | undefined | null): WidgetCardsSnapshot {
  if (typeof raw !== 'string' || !raw.trim()) return defaultWidgetCardsSnapshot();
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return defaultWidgetCardsSnapshot();
    }
    const rec = parsed as Record<string, Object>;
    const rawTodos = Array.isArray(rec['todos']) ? (rec['todos'] as Object[]) : [];
    const todos: WidgetTodoItem[] = [];
    for (let i = 0; i < rawTodos.length && todos.length < WIDGET_MAX_TODOS; i++) {
      const entry = rawTodos[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const t = entry as Record<string, Object>;
      const id = sanitizeWidgetId(t['id']);
      const title = sanitizeWidgetLabel(t['title'], WIDGET_TODO_TITLE_MAX_LEN);
      if (!id || !title) continue;
      todos.push({
        id: id,
        title: title,
        done: t['done'] === true,
        urgent: t['urgent'] === true,
        dueLabel: sanitizeWidgetLabel(t['dueLabel'], 24),
        stage: sanitizeWidgetLabel(t['stage'], 24)
      });
    }
    const rawTokens = clampNonNegativeInt(rec['todayTokensRaw'], 0);
    const todayTokensStr = sanitizeWidgetLabel(rec['todayTokens'], 32) ||
      (rawTokens > 0 ? TokenFormat.count(rawTokens) : '0');

    return {
      version: clampNonNegativeInt(rec['version'], WIDGET_CARDS_VERSION) || WIDGET_CARDS_VERSION,
      todos: todos,
      openTodos: clampNonNegativeInt(rec['openTodos'], 0),
      pendingToggleCount: clampNonNegativeInt(rec['pendingToggleCount'], 0),
      needsYouCount: clampNonNegativeInt(rec['needsYouCount'], 0),
      workingCount: clampNonNegativeInt(rec['workingCount'], 0),
      idleCount: clampNonNegativeInt(rec['idleCount'], 0),
      unreadCount: clampNonNegativeInt(rec['unreadCount'], 0),
      topAgentTitle: sanitizeWidgetLabel(rec['topAgentTitle'], WIDGET_NAME_MAX_LEN),
      topAgentState: sanitizeWidgetLabel(rec['topAgentState'], 24),
      topAgentMachine: sanitizeWidgetId(rec['topAgentMachine']),
      topAgentSession: sanitizeWidgetId(rec['topAgentSession']),
      todayTokens: todayTokensStr,
      todayTokensRaw: rawTokens,
      onlineComputers: clampNonNegativeInt(rec['onlineComputers'], 0),
      totalComputers: clampNonNegativeInt(rec['totalComputers'], 0),
      topComputerName: sanitizeWidgetLabel(rec['topComputerName'], WIDGET_NAME_MAX_LEN),
      reconcilePendingCount: clampNonNegativeInt(rec['reconcilePendingCount'], 0),
      updatedAt: clampNonNegativeInt(rec['updatedAt'], 0),
      lastBackgroundRefreshAt: clampNonNegativeInt(rec['lastBackgroundRefreshAt'], 0),
      demoMode: rec['demoMode'] === true
    };
  } catch (_) {
    return defaultWidgetCardsSnapshot();
  }
}

export function serializeWidgetCardsSnapshot(snapshot: WidgetCardsSnapshot): string {
  return JSON.stringify(snapshot);
}

/**
 * Parses a FormKit `postCardAction({ action: 'message', params })` payload received in
 * `PersonaFormAbility.onFormEvent(formId, message)`.
 */
export function parseWidgetFormEvent(message: string | undefined | null): ParsedWidgetFormEvent {
  if (typeof message !== 'string' || !message.trim()) {
    return { op: 'unknown', todoId: '' };
  }
  try {
    const parsed = JSON.parse(message) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { op: 'unknown', todoId: '' };
    }
    const rec = parsed as Record<string, Object>;
    const op = rec['op'];
    if (op === 'toggle_todo') {
      const todoId = sanitizeWidgetId(rec['todoId']);
      if (todoId) {
        return { op: 'toggle_todo', todoId: todoId };
      }
      return { op: 'unknown', todoId: '' };
    }
    if (op === 'refresh') {
      return { op: 'refresh', todoId: '' };
    }
    return { op: 'unknown', todoId: '' };
  } catch (_) {
    return { op: 'unknown', todoId: '' };
  }
}

/**
 * Applies an optimistic todo completion toggle inside `PersonaFormAbility.onFormEvent()` and
 * queues the toggle for Hub reconciliation when the app next becomes active.
 */
export function applyOptimisticTodoToggle(
  snapshot: WidgetCardsSnapshot,
  existingQueue: readonly WidgetPendingTodoToggle[],
  todoId: string,
  nowMs: number
): TodoToggleApplyResult {
  const cleanId = sanitizeWidgetId(todoId);
  if (!cleanId) {
    return {
      snapshot: snapshot,
      pendingToggles: sanitizePendingTodoToggles(existingQueue),
      changed: false,
      nextDone: false
    };
  }
  let matched = false;
  let nextDone = true;
  const nextTodos: WidgetTodoItem[] = [];
  let deltaOpen = 0;

  for (let i = 0; i < snapshot.todos.length; i++) {
    const item = snapshot.todos[i];
    if (item.id === cleanId) {
      matched = true;
      nextDone = !item.done;
      deltaOpen = nextDone ? -1 : 1;
      nextTodos.push({
        id: item.id,
        title: item.title,
        done: nextDone,
        urgent: item.urgent,
        dueLabel: item.dueLabel,
        stage: item.stage
      });
    } else {
      nextTodos.push(item);
    }
  }

  if (!matched) {
    return {
      snapshot: snapshot,
      pendingToggles: sanitizePendingTodoToggles(existingQueue),
      changed: false,
      nextDone: false
    };
  }

  const nextQueue = sanitizePendingTodoToggles(
    existingQueue.concat([{ todoId: cleanId, done: nextDone, queuedAt: clampNonNegativeInt(nowMs, 0) }])
  );
  const nextSnapshot: WidgetCardsSnapshot = {
    version: snapshot.version,
    todos: nextTodos,
    openTodos: Math.max(0, snapshot.openTodos + deltaOpen),
    pendingToggleCount: nextQueue.length,
    needsYouCount: snapshot.needsYouCount,
    workingCount: snapshot.workingCount,
    idleCount: snapshot.idleCount,
    unreadCount: snapshot.unreadCount,
    topAgentTitle: snapshot.topAgentTitle,
    topAgentState: snapshot.topAgentState,
    topAgentMachine: snapshot.topAgentMachine,
    topAgentSession: snapshot.topAgentSession,
    todayTokens: snapshot.todayTokens,
    todayTokensRaw: snapshot.todayTokensRaw,
    onlineComputers: snapshot.onlineComputers,
    totalComputers: snapshot.totalComputers,
    topComputerName: snapshot.topComputerName,
    reconcilePendingCount: snapshot.reconcilePendingCount,
    updatedAt: clampNonNegativeInt(nowMs, snapshot.updatedAt),
    lastBackgroundRefreshAt: snapshot.lastBackgroundRefreshAt,
    demoMode: snapshot.demoMode
  };

  return {
    snapshot: nextSnapshot,
    pendingToggles: nextQueue,
    changed: true,
    nextDone: nextDone
  };
}

/**
 * Serializes a `WidgetCardsSnapshot` into the flat FormKit binding payload consumed by
 * `TodosInteractiveWidget`, `AgentsPulseWidget`, `UsageComputersWidget`, and `QuickRecordWidget`.
 */
export function toCardFormBindingObject(
  formName: WidgetFormName,
  snapshot: WidgetCardsSnapshot,
  dimension: string = '2*4'
): Record<string, Object> {
  const validDim = dimension === '2*2' || dimension === '2*4' || dimension === '4*4' ? dimension : '2*4';
  const result: Record<string, Object> = {};
  result['version'] = snapshot.version;
  result['dimension'] = validDim;
  result['demoMode'] = snapshot.demoMode;
  result['updatedAt'] = snapshot.updatedAt;
  result['lastBackgroundRefreshAt'] = snapshot.lastBackgroundRefreshAt;
  result['reconcilePendingCount'] = snapshot.reconcilePendingCount;

  if (formName === 'TodosInteractiveWidget') {
    result['todosJson'] = JSON.stringify(snapshot.todos);
    result['openTodos'] = snapshot.openTodos;
    result['pendingToggleCount'] = snapshot.pendingToggleCount;
    return result;
  }

  if (formName === 'AgentsPulseWidget') {
    result['needsYouCount'] = snapshot.needsYouCount;
    result['workingCount'] = snapshot.workingCount;
    result['idleCount'] = snapshot.idleCount;
    result['unreadCount'] = snapshot.unreadCount;
    result['topAgentTitle'] = snapshot.topAgentTitle;
    result['topAgentState'] = snapshot.topAgentState;
    result['topAgentMachine'] = snapshot.topAgentMachine;
    result['topAgentSession'] = snapshot.topAgentSession;
    return result;
  }

  if (formName === 'UsageComputersWidget') {
    result['todayTokens'] = snapshot.todayTokens;
    result['onlineComputers'] = snapshot.onlineComputers;
    result['totalComputers'] = snapshot.totalComputers;
    result['topComputerName'] = snapshot.topComputerName;
    return result;
  }

  if (formName === 'QuickRecordWidget') {
    result['needsYouCount'] = snapshot.needsYouCount;
    result['openTodos'] = snapshot.openTodos;
    return result;
  }

  // PersonaWidgetCard legacy binding shape preserved 100%
  result['needsYouCount'] = snapshot.needsYouCount;
  result['workingCount'] = snapshot.workingCount;
  result['unreadCount'] = snapshot.unreadCount;
  result['topTitle'] = snapshot.topAgentTitle;
  result['todayTokens'] = snapshot.todayTokens;
  result['openTodos'] = snapshot.openTodos;
  return result;
}
