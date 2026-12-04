import { common, shortcutManager } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import type { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import {
  computeShortcutVisibilityPlan,
  parseRecentChatShortcuts,
  projectRecentChatShortcuts,
  serializeRecentChatShortcuts
} from '../core/HomeShortcuts';
import type {
  RecentChatCandidate,
  RecentChatShortcutItem
} from '../core/HomeShortcuts';

export const HOME_SHORTCUTS_PREFS_NAME: string = 'persona_shortcuts_store';
export const HOME_SHORTCUTS_RECENTS_KEY: string = 'recent_chats';

function parseRowTimestampMs(raw: Record<string, Object>): number {
  const stamp = Wire.text(raw, 'updated_at') || Wire.text(raw, 'last_activity_at') || Wire.text(raw, 'created_at');
  if (!stamp) return 0;
  const parsed = Date.parse(stamp);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

/**
 * Guarded wrapper around HarmonyOS API 26 public `shortcutManager` (`@kit.AbilityKit`).
 * Uses ONLY public third-party APIs (`isShortcutSupported`, `getAllShortcutInfoForSelf`,
 * `setShortcutVisibleForSelf`) paired with persisted recent-chat slot metadata so launcher
 * shortcuts route cleanly into active recent chats without calling any system-only API.
 */
export class NativeHomeShortcutsController {
  private visibilityCache: Map<string, boolean> = new Map();
  private lastRecentsSerialized: string = '';

  isSupported(): boolean {
    try {
      return canIUse('SystemCapability.BundleManager.BundleFramework.Launcher') &&
        shortcutManager.isShortcutSupported();
    } catch (_) {
      return false;
    }
  }

  async queryDeclaredShortcutIds(): Promise<string[]> {
    if (!this.isSupported()) return [];
    try {
      const list = await shortcutManager.getAllShortcutInfoForSelf();
      return list.map((info: shortcutManager.ShortcutInfo) => info.id).filter((id: string) => id.length > 0);
    } catch (_) {
      return [];
    }
  }

  async setShortcutVisible(shortcutId: string, visible: boolean): Promise<void> {
    if (!shortcutId) return;
    if (this.visibilityCache.get(shortcutId) === visible) return;
    if (!this.isSupported()) return;
    this.visibilityCache.set(shortcutId, visible);
    try {
      await shortcutManager.setShortcutVisibleForSelf(shortcutId, visible);
    } catch (_) {}
  }

  readCachedRecentChatsSync(context: common.Context): RecentChatShortcutItem[] {
    try {
      const store = preferences.getPreferencesSync(context, { name: HOME_SHORTCUTS_PREFS_NAME });
      const raw = store.getSync(HOME_SHORTCUTS_RECENTS_KEY, '') as string;
      return parseRecentChatShortcuts(raw);
    } catch (_) {
      return [];
    }
  }

  async persistRecentChats(context: common.Context, items: readonly RecentChatShortcutItem[]): Promise<void> {
    const serialized = serializeRecentChatShortcuts(items);
    if (serialized === this.lastRecentsSerialized) return;
    this.lastRecentsSerialized = serialized;
    try {
      const store = await preferences.getPreferences(context, HOME_SHORTCUTS_PREFS_NAME);
      await store.put(HOME_SHORTCUTS_RECENTS_KEY, serialized);
      await store.flush();
    } catch (_) {}
  }

  async syncFromCandidates(
    context: common.Context,
    candidates: readonly RecentChatCandidate[],
    pendingCount: number,
    connected: boolean,
    demoMode: boolean
  ): Promise<RecentChatShortcutItem[]> {
    const projected = projectRecentChatShortcuts(candidates, connected, demoMode);
    await this.persistRecentChats(context, projected);
    const plan = computeShortcutVisibilityPlan(pendingCount, projected.length, connected, demoMode);
    for (let i = 0; i < plan.length; i++) {
      await this.setShortcutVisible(plan[i].shortcutId, plan[i].visible);
    }
    return projected;
  }

  async clearOnForget(_hubId: string, context: common.Context): Promise<void> {
    this.visibilityCache.clear();
    this.lastRecentsSerialized = '';
    try {
      const store = await preferences.getPreferences(context, HOME_SHORTCUTS_PREFS_NAME);
      await store.put(HOME_SHORTCUTS_RECENTS_KEY, '[]');
      await store.flush();
    } catch (_) {}
    const hiddenPlan = computeShortcutVisibilityPlan(0, 0, false, false);
    for (let i = 0; i < hiddenPlan.length; i++) {
      await this.setShortcutVisible(hiddenPlan[i].shortcutId, false);
    }
  }

  resetCache(): void {
    this.visibilityCache.clear();
    this.lastRecentsSerialized = '';
  }
}

export const nativeHomeShortcuts: NativeHomeShortcutsController = new NativeHomeShortcutsController();

export function buildRecentChatCandidatesFromModel(model: ClientModel): RecentChatCandidate[] {
  const profileId = model.profile.id || '';
  const managerId = model.profile.manager || '';
  if (!profileId) return [];

  const candidates: RecentChatCandidate[] = [];
  for (let i = 0; i < model.conversations.length; i++) {
    const row = model.conversations[i];
    const data = row.data();
    candidates.push({
      profile: profileId,
      manager: row.manager || managerId,
      machine: row.machine,
      session: row.session || row.id,
      title: row.title,
      kind: 'conversation',
      updatedAtMs: parseRowTimestampMs(data),
      archived: Wire.bool(data, 'archived')
    });
  }
  for (let i = 0; i < model.sessions.length; i++) {
    const row = model.sessions[i];
    const data = row.data();
    candidates.push({
      profile: profileId,
      manager: row.manager || managerId,
      machine: row.machine,
      session: row.session || row.id,
      title: row.title,
      kind: 'session',
      updatedAtMs: parseRowTimestampMs(data),
      archived: Wire.bool(data, 'archived')
    });
  }
  return candidates;
}

export function syncHomeShortcutsFromModel(model: ClientModel, context: common.Context): void {
  const candidates = buildRecentChatCandidatesFromModel(model);
  const pendingCount = model.pendingDecisions.length;
  nativeHomeShortcuts.syncFromCandidates(
    context,
    candidates,
    pendingCount,
    model.connected,
    model.demo
  ).catch(() => {});
}

export function readCachedRecentChatShortcutsSync(context: common.Context): RecentChatShortcutItem[] {
  return nativeHomeShortcuts.readCachedRecentChatsSync(context);
}

export function clearHomeShortcutsOnForget(hubId: string, context: common.Context): Promise<void> {
  return nativeHomeShortcuts.clearOnForget(hubId, context);
}
