import { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { formBindingData, formProvider } from '@kit.FormKit';
import type { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import type { WidgetSnapshot } from '../core/WidgetSnapshot';
import {
  buildWidgetSnapshot,
  defaultWidgetSnapshot,
  serializeWidgetSnapshot,
  toFormBindingObject
} from '../core/WidgetSnapshot';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  buildWidgetCardsSnapshot,
  defaultWidgetCardsSnapshot,
  normalizeWidgetFormName,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject
} from '../core/WidgetCards';
import type {
  WidgetAgentSource,
  WidgetCardsSnapshot,
  WidgetComputerSource,
  WidgetFormName,
  WidgetPendingTodoToggle,
  WidgetTodoSource
} from '../core/WidgetCards';
import {
  WIDGET_FORM_DIMS_KEY,
  WIDGET_FORM_IDS_KEY,
  WIDGET_PREFS_NAME,
  WIDGET_SNAPSHOT_KEY
} from '../formability/PersonaFormAbility';

const WIDGET_SYNC_DEBOUNCE_MS: number = 600;

function readStoredFormIds(store: preferences.Preferences): string[] {
  try {
    const raw = store.getSync(WIDGET_FORM_IDS_KEY, '') as string;
    if (!raw) return [];
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const out: string[] = [];
    for (const item of items) {
      if (typeof item === 'string' && item.trim().length > 0 && !out.includes(item.trim())) {
        out.push(item.trim());
      }
    }
    return out;
  } catch (_) {
    return [];
  }
}

function readStoredFormDims(store: preferences.Preferences): Record<string, string> {
  const dims: Record<string, string> = {};
  try {
    const raw = store.getSync(WIDGET_FORM_DIMS_KEY, '') as string;
    if (!raw) return dims;
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return dims;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec)) {
      const value = rec[key];
      if (value === '2*2' || value === '2*4' || value === '4*4') dims[key] = value as string;
    }
  } catch (_) {}
  return dims;
}

function readStoredFormNames(store: preferences.Preferences): Record<string, WidgetFormName> {
  const names: Record<string, WidgetFormName> = {};
  try {
    const raw = store.getSync(WIDGET_STORE_FORM_NAMES_KEY, '') as string;
    if (!raw) return names;
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return names;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec)) {
      names[key] = normalizeWidgetFormName(rec[key]);
    }
  } catch (_) {}
  return names;
}

function readPendingToggles(store: preferences.Preferences): WidgetPendingTodoToggle[] {
  try {
    const raw = store.getSync(WIDGET_STORE_PENDING_TOGGLES_KEY, '') as string;
    return parsePendingTodoToggles(raw);
  } catch (_) {
    return [];
  }
}

async function applyWidgetSnapshot(
  context: common.Context,
  snapshot: WidgetSnapshot,
  cardsSnapshot?: WidgetCardsSnapshot
): Promise<void> {
  try {
    const store = await preferences.getPreferences(context, WIDGET_PREFS_NAME);
    const serialized = serializeWidgetSnapshot(snapshot);
    await store.put(WIDGET_SNAPSHOT_KEY, serialized);
    if (cardsSnapshot) {
      await store.put(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(cardsSnapshot));
    }
    const effectiveCards = cardsSnapshot || parseWidgetCardsSnapshot(
      store.getSync(WIDGET_STORE_CARDS_KEY, '') as string
    );
    const formIds = readStoredFormIds(store);
    const dims = readStoredFormDims(store);
    const names = readStoredFormNames(store);
    const staleIds: string[] = [];
    for (const formId of formIds) {
      try {
        const dim = dims[formId] || '2*4';
        const formName = names[formId] || 'PersonaWidgetCard';
        const payload = formName === 'PersonaWidgetCard'
          ? toFormBindingObject(snapshot, dim)
          : toCardFormBindingObject(formName, effectiveCards, dim);
        const binding = formBindingData.createFormBindingData(payload);
        await formProvider.updateForm(formId, binding);
      } catch (_) {
        staleIds.push(formId);
      }
    }
    if (staleIds.length > 0) {
      const remaining = formIds.filter((id: string) => !staleIds.includes(id));
      await store.put(WIDGET_FORM_IDS_KEY, JSON.stringify(remaining));
      const nextDims: Record<string, string> = {};
      for (const key of Object.keys(dims)) {
        if (!staleIds.includes(key)) {
          nextDims[key] = dims[key];
        }
      }
      await store.put(WIDGET_FORM_DIMS_KEY, JSON.stringify(nextDims));
      const nextNames: Record<string, WidgetFormName> = {};
      for (const key of Object.keys(names)) {
        if (!staleIds.includes(key)) {
          nextNames[key] = names[key];
        }
      }
      await store.put(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify(nextNames));
    }
    await store.flush();
  } catch (_) {}
}

class NativeFormSyncController {
  private debounceTimer: number = -1;
  private pendingContext: common.Context | undefined;
  private pendingSnapshot: WidgetSnapshot | undefined;
  private pendingCards: WidgetCardsSnapshot | undefined;
  private lastSerialized: string = '';

  schedule(context: common.Context, snapshot: WidgetSnapshot, cards?: WidgetCardsSnapshot): void {
    const clean = buildWidgetSnapshot(snapshot);
    const serialized = serializeWidgetSnapshot(clean) + '|' + (cards ? serializeWidgetCardsSnapshot(cards) : '');
    if (serialized === this.lastSerialized && this.debounceTimer === -1) return;
    this.pendingContext = context;
    this.pendingSnapshot = clean;
    this.pendingCards = cards;
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.debounceTimer = setTimeout(() => {
      this.debounceTimer = -1;
      const ctx = this.pendingContext;
      const snap = this.pendingSnapshot;
      const nextCards = this.pendingCards;
      this.pendingContext = undefined;
      this.pendingSnapshot = undefined;
      this.pendingCards = undefined;
      if (!ctx || !snap) return;
      this.lastSerialized = serializeWidgetSnapshot(snap) + '|' + (nextCards ? serializeWidgetCardsSnapshot(nextCards) : '');
      applyWidgetSnapshot(ctx, snap, nextCards).catch(() => {});
    }, WIDGET_SYNC_DEBOUNCE_MS);
  }

  async syncNow(context: common.Context, snapshot: WidgetSnapshot, cards?: WidgetCardsSnapshot): Promise<void> {
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.pendingContext = undefined;
    this.pendingSnapshot = undefined;
    this.pendingCards = undefined;
    const clean = buildWidgetSnapshot(snapshot);
    this.lastSerialized = serializeWidgetSnapshot(clean) + '|' + (cards ? serializeWidgetCardsSnapshot(cards) : '');
    await applyWidgetSnapshot(context, clean, cards);
  }

  async clear(context: common.Context): Promise<void> {
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.pendingContext = undefined;
    this.pendingSnapshot = undefined;
    this.pendingCards = undefined;
    const empty = defaultWidgetSnapshot();
    const emptyCards = defaultWidgetCardsSnapshot();
    this.lastSerialized = serializeWidgetSnapshot(empty) + '|' + serializeWidgetCardsSnapshot(emptyCards);
    try {
      const store = await preferences.getPreferences(context, WIDGET_PREFS_NAME);
      await store.put(WIDGET_STORE_PENDING_TOGGLES_KEY, '[]');
      await store.flush();
    } catch (_) {}
    await applyWidgetSnapshot(context, empty, emptyCards);
  }
}

const formSyncController = new NativeFormSyncController();

export function resolveWidgetTodayTokens(model: ClientModel): number {
  if (typeof model.todayTokens === 'number' && Number.isFinite(model.todayTokens) && model.todayTokens > 0) {
    return Math.floor(model.todayTokens);
  }
  const now = new Date();
  const startOfDayMs = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  let messageTotal = 0;
  for (const msg of model.messages) {
    if (msg.role === 'assistant' && msg.replyUsage !== null && msg.at >= startOfDayMs) {
      messageTotal += msg.replyUsage.total;
    }
  }
  return Math.max(0, Math.floor(messageTotal));
}

export function buildWidgetSnapshotFromModel(model: ClientModel): WidgetSnapshot {
  let needsYouCount = 0;
  let workingCount = 0;
  let unreadCount = 0;
  let topTitle = '';
  let fallbackTitle = '';

  for (const row of model.sessions) {
    const data = row.data();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant')) continue;
    const rawState = (row.state || Wire.text(data, 'status')).toLowerCase();
    const isNeedsYou = Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked';
    const isWorking = Wire.bool(data, 'working') || rawState === 'working' || rawState === 'running';
    const isUnread = Wire.bool(data, 'unread') || rawState === 'unread' || rawState === 'done';
    if (isNeedsYou) {
      needsYouCount++;
      if (!topTitle && row.title) topTitle = row.title;
    } else if (isWorking) {
      workingCount++;
      if (!fallbackTitle && row.title) fallbackTitle = row.title;
    } else if (isUnread) {
      unreadCount++;
      if (!fallbackTitle && row.title) fallbackTitle = row.title;
    }
  }
  if (model.pendingDecisions.length > needsYouCount) {
    needsYouCount = model.pendingDecisions.length;
  }
  if (!topTitle) {
    topTitle = fallbackTitle || model.selected.title || '';
  }

  let openTodos = 0;
  for (const todo of model.todos) {
    const data = todo.data();
    const state = (todo.state || Wire.text(data, 'state') || Wire.text(data, 'status')).toLowerCase();
    if (state !== 'done' && state !== 'completed' && !Wire.bool(data, 'done')) {
      openTodos++;
    }
  }

  return buildWidgetSnapshot({
    needsYouCount: needsYouCount,
    workingCount: workingCount,
    unreadCount: unreadCount,
    topTitle: topTitle,
    todayTokens: resolveWidgetTodayTokens(model),
    openTodos: openTodos,
    updatedAt: Date.now(),
    demoMode: model.demo
  });
}

export function buildWidgetCardsSnapshotFromModel(
  model: ClientModel,
  pendingToggles: readonly WidgetPendingTodoToggle[] = []
): WidgetCardsSnapshot {
  const todos: WidgetTodoSource[] = [];
  for (let i = 0; i < model.todos.length; i++) {
    const todo = model.todos[i];
    const data = todo.data();
    const state = (todo.state || Wire.text(data, 'state') || Wire.text(data, 'status')).toLowerCase();
    todos.push({
      id: todo.id,
      title: todo.title || Wire.text(data, 'title'),
      done: Wire.bool(data, 'done') || state === 'done' || state === 'completed',
      urgent: state === 'needs_you' || Wire.bool(data, 'urgent') || Wire.text(data, 'priority') === 'high',
      dueDate: Wire.text(data, 'due_date'),
      dueAt: Wire.text(data, 'due_at'),
      stage: Wire.text(data, 'stage'),
      state: state
    });
  }

  const agents: WidgetAgentSource[] = [];
  for (let i = 0; i < model.sessions.length; i++) {
    const row = model.sessions[i];
    const data = row.data();
    const rawState = (row.state || Wire.text(data, 'status')).toLowerCase();
    agents.push({
      machine: row.machine,
      session: row.session || row.id,
      title: row.title,
      state: rawState,
      needsYou: Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked',
      working: Wire.bool(data, 'working') || rawState === 'working' || rawState === 'running',
      unread: Wire.bool(data, 'unread') || rawState === 'unread' || rawState === 'done',
      archived: Wire.bool(data, 'archived'),
      assistant: Wire.bool(data, 'assistant')
    });
  }

  const computers: WidgetComputerSource[] = [];
  for (let i = 0; i < model.machines.length; i++) {
    const machine = model.machines[i];
    const data = machine.data();
    computers.push({
      id: machine.id,
      name: machine.title || Wire.text(data, 'hostname') || machine.id,
      online: Wire.bool(data, 'online')
    });
  }

  return buildWidgetCardsSnapshot({
    todos: todos,
    agents: agents,
    computers: computers,
    pendingDecisionsCount: model.pendingDecisions.length,
    todayTokens: resolveWidgetTodayTokens(model),
    pendingToggles: pendingToggles,
    reconcilePendingCount: model.unresolvedWrites.length + pendingToggles.length,
    updatedAt: Date.now(),
    demoMode: model.demo
  });
}

function readPendingTogglesSync(context: common.Context): WidgetPendingTodoToggle[] {
  try {
    const store = preferences.getPreferencesSync(context, { name: WIDGET_PREFS_NAME });
    return readPendingToggles(store);
  } catch (_) {
    return [];
  }
}

export function syncWidgetSnapshot(
  context: common.Context,
  snapshot: WidgetSnapshot,
  cardsSnapshot?: WidgetCardsSnapshot
): Promise<void> {
  return formSyncController.syncNow(context, snapshot, cardsSnapshot);
}

export function scheduleWidgetSnapshotSync(context: common.Context, model: ClientModel): void {
  if (!model.ready) return;
  const pending = readPendingTogglesSync(context);
  formSyncController.schedule(
    context,
    buildWidgetSnapshotFromModel(model),
    buildWidgetCardsSnapshotFromModel(model, pending)
  );
}

export function clearWidgetSnapshot(context: common.Context): Promise<void> {
  return formSyncController.clear(context);
}

/**
 * Reconciles interactive todo completion toggles queued from `TodosInteractiveWidget`
 * while the app was backgrounded or closed. Leaves unconfirmed toggles queued if offline.
 */
export async function drainPendingWidgetTodoToggles(
  context: common.Context,
  model: ClientModel
): Promise<number> {
  if (!model.ready || (!model.connected && !model.demo)) return 0;
  let appliedCount = 0;
  try {
    const store = await preferences.getPreferences(context, WIDGET_PREFS_NAME);
    const pending = readPendingToggles(store);
    if (pending.length === 0) return 0;

    const remaining: WidgetPendingTodoToggle[] = [];
    for (let i = 0; i < pending.length; i++) {
      const entry = pending[i];
      const ok = await model.applyWidgetTodoToggle(entry.todoId, entry.done);
      if (ok) {
        appliedCount++;
      } else {
        remaining.push(entry);
      }
    }
    await store.put(WIDGET_STORE_PENDING_TOGGLES_KEY, serializePendingTodoToggles(remaining));
    await store.flush();
    if (appliedCount > 0) {
      await refreshWidgetFromModelNow(context, model);
    }
  } catch (_) {}
  return appliedCount;
}

export async function refreshWidgetFromModelNow(context: common.Context, model: ClientModel): Promise<void> {
  if (model.ready) {
    const pending = readPendingTogglesSync(context);
    await formSyncController.syncNow(
      context,
      buildWidgetSnapshotFromModel(model),
      buildWidgetCardsSnapshotFromModel(model, pending)
    );
    return;
  }
  try {
    const store = await preferences.getPreferences(context, WIDGET_PREFS_NAME);
    const raw = store.getSync(WIDGET_SNAPSHOT_KEY, '') as string;
    const rawCards = store.getSync(WIDGET_STORE_CARDS_KEY, '') as string;
    const snap = buildWidgetSnapshot(raw ? JSON.parse(raw) as Record<string, Object> : defaultWidgetSnapshot());
    const cards = parseWidgetCardsSnapshot(rawCards);
    await applyWidgetSnapshot(context, snap, cards);
  } catch (_) {}
}
