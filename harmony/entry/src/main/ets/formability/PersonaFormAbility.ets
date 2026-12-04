import { Want } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { FormExtensionAbility, formBindingData, formInfo, formProvider } from '@kit.FormKit';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  applyOptimisticTodoToggle,
  defaultWidgetCardsSnapshot,
  normalizeWidgetFormName,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  parseWidgetFormEvent,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject
} from '../core/WidgetCards';
import type { WidgetCardsSnapshot, WidgetFormName } from '../core/WidgetCards';
import {
  buildWidgetSnapshot,
  defaultWidgetSnapshot,
  parseWidgetSnapshot,
  serializeWidgetSnapshot,
  toFormBindingObject
} from '../core/WidgetSnapshot';
import type { WidgetSnapshot } from '../core/WidgetSnapshot';

export const WIDGET_PREFS_NAME: string = WIDGET_STORE_NAME;
export const WIDGET_SNAPSHOT_KEY: string = WIDGET_STORE_SNAPSHOT_KEY;
export const WIDGET_FORM_IDS_KEY: string = WIDGET_STORE_FORM_IDS_KEY;
export const WIDGET_FORM_DIMS_KEY: string = WIDGET_STORE_FORM_DIMS_KEY;
export const WIDGET_FORM_NAMES_KEY: string = WIDGET_STORE_FORM_NAMES_KEY;
export const WIDGET_CARDS_SNAPSHOT_KEY: string = WIDGET_STORE_CARDS_KEY;
export const WIDGET_PENDING_TODO_TOGGLES_KEY: string = WIDGET_STORE_PENDING_TOGGLES_KEY;

function dimensionLabel(rawDimension: Object | undefined): string {
  const num = typeof rawDimension === 'number' ? rawDimension : Number(rawDimension);
  if (num === formInfo.FormDimension.Dimension_2_2) return '2*2';
  if (num === formInfo.FormDimension.Dimension_4_4) return '4*4';
  return '2*4';
}

function parseFormIds(raw: string): string[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const ids: string[] = [];
    for (const item of items) {
      if (typeof item === 'string' && item.trim().length > 0 && !ids.includes(item.trim())) {
        ids.push(item.trim());
      }
    }
    return ids;
  } catch (_) {
    return [];
  }
}

function parseFormDims(raw: string): Record<string, string> {
  const dims: Record<string, string> = {};
  if (!raw) return dims;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return dims;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec)) {
      const value = rec[key];
      if (value === '2*2' || value === '2*4' || value === '4*4') {
        dims[key] = value as string;
      }
    }
  } catch (_) {}
  return dims;
}

function parseFormNames(raw: string): Record<string, WidgetFormName> {
  const names: Record<string, WidgetFormName> = {};
  if (!raw) return names;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return names;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec)) {
      names[key] = normalizeWidgetFormName(rec[key]);
    }
  } catch (_) {}
  return names;
}

export default class PersonaFormAbility extends FormExtensionAbility {
  private readStoredSnapshot(): WidgetSnapshot {
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const raw = store.getSync(WIDGET_SNAPSHOT_KEY, '') as string;
      return parseWidgetSnapshot(raw);
    } catch (_) {
      return defaultWidgetSnapshot();
    }
  }

  private readStoredCardsSnapshot(): WidgetCardsSnapshot {
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const raw = store.getSync(WIDGET_CARDS_SNAPSHOT_KEY, '') as string;
      if (raw) {
        return parseWidgetCardsSnapshot(raw);
      }
    } catch (_) {}
    return defaultWidgetCardsSnapshot();
  }

  private readFormDimension(formId: string): string {
    if (!formId) return '2*4';
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const dims = parseFormDims(store.getSync(WIDGET_FORM_DIMS_KEY, '') as string);
      return dims[formId] || '2*4';
    } catch (_) {
      return '2*4';
    }
  }

  private readFormName(formId: string): WidgetFormName {
    if (!formId) return 'PersonaWidgetCard';
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const names = parseFormNames(store.getSync(WIDGET_FORM_NAMES_KEY, '') as string);
      return names[formId] || 'PersonaWidgetCard';
    } catch (_) {
      return 'PersonaWidgetCard';
    }
  }

  private recordForm(formId: string, dimension?: string, formName?: WidgetFormName): void {
    if (!formId) return;
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const ids = parseFormIds(store.getSync(WIDGET_FORM_IDS_KEY, '') as string);
      if (!ids.includes(formId)) {
        ids.push(formId);
        store.putSync(WIDGET_FORM_IDS_KEY, JSON.stringify(ids));
      }
      if (dimension) {
        const dims = parseFormDims(store.getSync(WIDGET_FORM_DIMS_KEY, '') as string);
        dims[formId] = dimension;
        store.putSync(WIDGET_FORM_DIMS_KEY, JSON.stringify(dims));
      }
      if (formName) {
        const names = parseFormNames(store.getSync(WIDGET_FORM_NAMES_KEY, '') as string);
        names[formId] = formName;
        store.putSync(WIDGET_FORM_NAMES_KEY, JSON.stringify(names));
      }
      store.flush().catch(() => {});
    } catch (_) {}
  }

  private forgetForm(formId: string): void {
    if (!formId) return;
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const ids = parseFormIds(store.getSync(WIDGET_FORM_IDS_KEY, '') as string).filter((id: string) => id !== formId);
      store.putSync(WIDGET_FORM_IDS_KEY, JSON.stringify(ids));
      const dims = parseFormDims(store.getSync(WIDGET_FORM_DIMS_KEY, '') as string);
      if (dims[formId] !== undefined) {
        const nextDims: Record<string, string> = {};
        for (const key of Object.keys(dims)) {
          if (key !== formId) nextDims[key] = dims[key];
        }
        store.putSync(WIDGET_FORM_DIMS_KEY, JSON.stringify(nextDims));
      }
      const names = parseFormNames(store.getSync(WIDGET_FORM_NAMES_KEY, '') as string);
      if (names[formId] !== undefined) {
        const nextNames: Record<string, WidgetFormName> = {};
        for (const key of Object.keys(names)) {
          if (key !== formId) nextNames[key] = names[key];
        }
        store.putSync(WIDGET_FORM_NAMES_KEY, JSON.stringify(nextNames));
      }
      store.flush().catch(() => {});
    } catch (_) {}
  }

  private buildBindingForForm(
    formName: WidgetFormName,
    dim: string,
    legacySnapshot: WidgetSnapshot,
    cardsSnapshot: WidgetCardsSnapshot
  ): formBindingData.FormBindingData {
    if (formName === 'PersonaWidgetCard') {
      return formBindingData.createFormBindingData(toFormBindingObject(legacySnapshot, dim));
    }
    return formBindingData.createFormBindingData(toCardFormBindingObject(formName, cardsSnapshot, dim));
  }

  private pushFormUpdate(formId: string, dimension?: string): void {
    if (!formId) return;
    try {
      const legacy = this.readStoredSnapshot();
      const cards = this.readStoredCardsSnapshot();
      const dim = dimension || this.readFormDimension(formId);
      const name = this.readFormName(formId);
      const binding = this.buildBindingForForm(name, dim, legacy, cards);
      formProvider.updateForm(formId, binding).catch(() => {});
    } catch (_) {}
  }

  private handleInteractiveTodoToggle(formId: string, todoId: string): void {
    try {
      const store = preferences.getPreferencesSync(this.context, { name: WIDGET_PREFS_NAME });
      const cards = parseWidgetCardsSnapshot(store.getSync(WIDGET_CARDS_SNAPSHOT_KEY, '') as string);
      const queue = parsePendingTodoToggles(store.getSync(WIDGET_PENDING_TODO_TOGGLES_KEY, '') as string);
      const applied = applyOptimisticTodoToggle(cards, queue, todoId, Date.now());
      if (!applied.changed) {
        this.pushFormUpdate(formId);
        return;
      }

      const legacy = parseWidgetSnapshot(store.getSync(WIDGET_SNAPSHOT_KEY, '') as string);
      const nextLegacy = buildWidgetSnapshot({
        needsYouCount: legacy.needsYouCount,
        workingCount: legacy.workingCount,
        unreadCount: legacy.unreadCount,
        topTitle: legacy.topTitle,
        todayTokens: legacy.todayTokens,
        openTodos: applied.snapshot.openTodos,
        updatedAt: applied.snapshot.updatedAt,
        demoMode: legacy.demoMode
      });

      store.putSync(WIDGET_CARDS_SNAPSHOT_KEY, serializeWidgetCardsSnapshot(applied.snapshot));
      store.putSync(WIDGET_PENDING_TODO_TOGGLES_KEY, serializePendingTodoToggles(applied.pendingToggles));
      store.putSync(WIDGET_SNAPSHOT_KEY, serializeWidgetSnapshot(nextLegacy));
      store.flush().catch(() => {});

      // Immediately update the clicked card plus any other pinned forms reflecting openTodos.
      const formIds = parseFormIds(store.getSync(WIDGET_FORM_IDS_KEY, '') as string);
      const dims = parseFormDims(store.getSync(WIDGET_FORM_DIMS_KEY, '') as string);
      const names = parseFormNames(store.getSync(WIDGET_FORM_NAMES_KEY, '') as string);
      const targets = formIds.includes(formId) ? formIds : formIds.concat([formId]);
      for (let i = 0; i < targets.length; i++) {
        const targetId = targets[i];
        const dim = dims[targetId] || '2*4';
        const formName = names[targetId] || (targetId === formId ? 'TodosInteractiveWidget' : 'PersonaWidgetCard');
        const binding = this.buildBindingForForm(formName, dim, nextLegacy, applied.snapshot);
        formProvider.updateForm(targetId, binding).catch(() => {});
      }
    } catch (_) {
      this.pushFormUpdate(formId);
    }
  }

  onAddForm(want: Want): formBindingData.FormBindingData {
    const params = want.parameters || {};
    const rawId = params[formInfo.FormParam.IDENTITY_KEY];
    const formId = typeof rawId === 'string' ? rawId : rawId !== undefined ? String(rawId) : '';
    const dim = dimensionLabel(params[formInfo.FormParam.DIMENSION_KEY]);
    const formName = normalizeWidgetFormName(params[formInfo.FormParam.NAME_KEY]);
    this.recordForm(formId, dim, formName);
    const legacy = this.readStoredSnapshot();
    const cards = this.readStoredCardsSnapshot();
    return this.buildBindingForForm(formName, dim, legacy, cards);
  }

  onCastToNormalForm(formId: string): void {
    this.recordForm(formId);
  }

  onUpdateForm(formId: string, _wantParams?: Record<string, Object>): void {
    this.pushFormUpdate(formId);
  }

  onFormEvent(formId: string, message: string): void {
    const parsed = parseWidgetFormEvent(message);
    if (parsed.op === 'toggle_todo' && parsed.todoId) {
      this.handleInteractiveTodoToggle(formId, parsed.todoId);
      return;
    }
    this.pushFormUpdate(formId);
  }

  onSizeChanged(formId: string, newDimension: formInfo.FormDimension, _newRect: formInfo.Rect): void {
    const dim = dimensionLabel(newDimension);
    this.recordForm(formId, dim);
    this.pushFormUpdate(formId, dim);
  }

  onRemoveForm(formId: string): void {
    this.forgetForm(formId);
  }
}
