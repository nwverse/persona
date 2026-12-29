import native from 'libpersona_core_ohos.so';
import type { AgentListInput, AgentListRow, CoreAgentListProjection, CoreSortInput } from './AgentListProjection';


export interface AgentListAdapter {
  project(input: AgentListInput): CoreAgentListProjection;
}

export interface AgentListSortCacheStats {
  readonly hits: number;
  readonly misses: number;
  readonly size: number;
  readonly rowSerializations: number;
  readonly internalPassReuses: number;
}

interface SortCacheEntry {
  readonly len: number;
  readonly head: string;
  readonly tail: string;
  readonly rawResult: string;
}

const MAX_SORT_CACHE_ENTRIES: number = 32;
const MAX_TRACKED_ADAPTERS: number = 16;
const BOUNDARY_SLICE_LEN: number = 48;
const trackedAdapters: Set<CoreAgentListAdapter> = new Set<CoreAgentListAdapter>();

/** Fast 64-bit content digest + exact length for compact sort-cache keys (4x unrolled for ArkTS hot path). */
export function sortPayloadDigest(value: string): string {
  let h1 = 0x811c9dc5;
  let h2 = 0x9e3779b1;
  const len = value.length;
  let i = 0;
  const limit = len - 3;
  while (i < limit) {
    const c0 = value.charCodeAt(i);
    const c1 = value.charCodeAt(i + 1);
    const c2 = value.charCodeAt(i + 2);
    const c3 = value.charCodeAt(i + 3);
    h1 = Math.imul(h1 ^ (c0 | (c1 << 16)), 0x01000193);
    h2 = Math.imul(h2 ^ (c2 | (c3 << 16)), 0x27d4eb2d);
    i += 4;
  }
  while (i < len) {
    const c = value.charCodeAt(i++);
    h1 = Math.imul(h1 ^ c, 0x01000193);
    h2 = Math.imul(h2 ^ (c + i), 0x27d4eb2d);
  }
  return (h1 >>> 0).toString(36) + ':' + (h2 >>> 0).toString(36) + ':' + String(len);
}

/** Clears disposable sort caches across active `CoreAgentListAdapter` instances on memory pressure. */
export function clearAgentListSortCaches(): void {
  trackedAdapters.forEach((adapter: CoreAgentListAdapter): void => {
    adapter.clearCache();
  });
}

/** Number of currently tracked live `CoreAgentListAdapter` instances (for lifecycle/leak assertions). */
export function activeAgentListAdapterCount(): number {
  return trackedAdapters.size;
}

function emptyQuickBucketFrom(base: CoreAgentListProjection): CoreAgentListProjection {
  const next: CoreAgentListProjection = {
    ...base,
    groups: [],
    unread_shown: [],
    filtered: [],
    unpinned: []
  };
  if ('quiet_title' in base) next.quiet_title = null;
  if ('rows' in (base as Object as Record<string, Object>)) {
    (next as Object as Record<string, Object>)['rows'] = [];
  }
  return next;
}

/** The production adapter has one sorter: the shared Rust core. */
export class CoreAgentListAdapter implements AgentListAdapter {
  private readonly sortCache: Map<string, SortCacheEntry> = new Map<string, SortCacheEntry>();
  private cacheHits: number = 0;
  private cacheMisses: number = 0;
  private rowSerializationCount: number = 0;
  private internalPassReuseCount: number = 0;

  constructor() {
    if (trackedAdapters.size >= MAX_TRACKED_ADAPTERS) {
      const oldest = trackedAdapters.values().next().value;
      if (oldest !== undefined) trackedAdapters.delete(oldest);
    }
    trackedAdapters.add(this);
  }

  clearCache(): void {
    this.sortCache.clear();
  }

  /** Releases caches and unregisters this instance from global memory-trim tracking (zero retained references). */
  dispose(): void {
    this.clearCache();
    trackedAdapters.delete(this);
  }

  cacheStats(): AgentListSortCacheStats {
    return {
      hits: this.cacheHits,
      misses: this.cacheMisses,
      size: this.sortCache.size,
      rowSerializations: this.rowSerializationCount,
      internalPassReuses: this.internalPassReuseCount
    };
  }

  private serializeRowsOnce(rows: AgentListRow[]): string[] {
    const rowRawJson: string[] = new Array<string>(rows.length);
    for (let i = 0; i < rows.length; i++) {
      rowRawJson[i] = JSON.stringify(rows[i].raw);
      this.rowSerializationCount++;
    }
    return rowRawJson;
  }

  project(input: AgentListInput): CoreAgentListProjection {
    if (!input.includeSourceFilters) {
      const coreInput = coreAgentSortInput(input);
      const rowRawJson = this.serializeRowsOnce(input.rows);
      const encoded =
        '{"sessions":[' + rowRawJson.join(',') + ']' +
        ',"machines":' + JSON.stringify(coreInput.machines) +
        ',"pins":' + JSON.stringify(coreInput.pins) +
        ',"mutes":' + JSON.stringify(coreInput.mutes) +
        ',"hub_preferences":' + JSON.stringify(coreInput.hub_preferences) +
        ',"manager_preferences":' + JSON.stringify(coreInput.manager_preferences) +
        ',"interactions":' + JSON.stringify(coreInput.interactions || []) +
        ',"settings":' + JSON.stringify(coreInput.settings) + '}';
      return this.sortEncoded(encoded);
    }

    const sourceFilter = input.quick === 'feishu' || input.quick === 'terminal';
    // The companion phone layouts consume the core's same filtered, unpinned inventory.
    const grouping = ['repo','todo','direction','app','recent'].includes(input.grouping) ? 'state' : input.grouping;
    const baseInput = coreAgentSortInput({ ...input, grouping, quick: sourceFilter ? 'all' : input.quick });
    const families: Record<string,string> = {};
    for (const row of input.rows) if (row.familyRoot) families[row.id] = row.familyRoot;
    const hasFamilies = Object.keys(families).length > 0;
    if (hasFamilies) baseInput.settings['filter_families'] = families;
    const selectedQuick = baseInput.settings['quick'];
    baseInput.settings['quick'] = 'all';
    baseInput.settings['inventory'] = true;

    // Serialize rows, machines, preferences, and interactions freshly ONCE per `project()` call,
    // and reuse both serialized fragments and per-row digests across all internal filter/family/attention passes.
    const rowRawJson = this.serializeRowsOnce(input.rows);
    const rowDigests: string[] = new Array<string>(rowRawJson.length);
    for (let i = 0; i < rowRawJson.length; i++) {
      rowDigests[i] = sortPayloadDigest(rowRawJson[i]);
    }
    const baseSessionsJson = '[' + rowRawJson.join(',') + ']';
    const baseSessionsDigest = sortPayloadDigest(rowDigests.join('|'));
    const sharedTail =
      ',"machines":' + JSON.stringify(baseInput.machines) +
      ',"pins":' + JSON.stringify(baseInput.pins) +
      ',"mutes":' + JSON.stringify(baseInput.mutes) +
      ',"hub_preferences":' + JSON.stringify(baseInput.hub_preferences) +
      ',"manager_preferences":' + JSON.stringify(baseInput.manager_preferences) +
      ',"interactions":' + JSON.stringify(baseInput.interactions || []);
    const sharedTailDigest = sortPayloadDigest(sharedTail);

    const baseSettingsJson = JSON.stringify(baseInput.settings);
    const base = this.sortEncoded(
      '{"sessions":' + baseSessionsJson + sharedTail + ',"settings":' + baseSettingsJson + '}',
      baseSessionsDigest + '#' + sharedTailDigest + '#' + sortPayloadDigest(baseSettingsJson)
    );
    if (!base.filtered) throw new Error('missing_core_inventory');
    const included = new Set(base.filtered), kept = new Set(input.kept);
    const counts: Record<string, Object> = { ...base.filter_counts, feishu: 0, terminal: 0 };
    const paneOwners: Record<string, Set<string>> = { feishu: new Set<string>(), terminal: new Set<string>() };
    const selected: Record<string, Object>[] = [];
    const selectedJson: string[] = [];
    const selectedDigests: string[] = [];
    for (let i = 0; i < input.rows.length; i++) {
      const row = input.rows[i];
      if (!included.has(row.id)) continue;
      const origin = agentPaneSource(rowText(row.raw, 'pane_id'));
      if (origin && (row.familyRoot || row.raw['nested_subtask'] !== true)) paneOwners[origin].add(row.familyRoot || row.id);
      if (sourceFilter && (origin === input.quick || kept.has(row.id))) {
        selected.push(row.raw);
        selectedJson.push(rowRawJson[i]);
        selectedDigests.push(rowDigests[i]);
      }
    }
    counts['feishu'] = paneOwners.feishu.size;
    counts['terminal'] = paneOwners.terminal.size;
    let shown = base;
    let shownSessionsJson = baseSessionsJson;
    let shownSessionsDigest = baseSessionsDigest;
    if (sourceFilter) {
      baseInput.sessions = selected;
      if (selected.length === input.rows.length && base.filtered.length === input.rows.length) {
        shown = base;
      } else {
        this.internalPassReuseCount++;
        shownSessionsJson = '[' + selectedJson.join(',') + ']';
        shownSessionsDigest = sortPayloadDigest(selectedDigests.join('|'));
        shown = this.sortEncoded(
          '{"sessions":' + shownSessionsJson + sharedTail + ',"settings":' + baseSettingsJson + '}',
          shownSessionsDigest + '#' + sharedTailDigest + '#' + sortPayloadDigest(baseSettingsJson)
        );
      }
    } else if (input.quick !== 'all') {
      baseInput.settings['quick'] = selectedQuick;
      const quickBucketCount = typeof selectedQuick === 'string' ? Number(counts[selectedQuick] ?? -1) : -1;
      if (base.filtered.length === 0 || (quickBucketCount === 0 && input.kept.length === 0)) {
        shown = emptyQuickBucketFrom(base);
      } else {
        this.internalPassReuseCount++;
        const quickSettingsJson = JSON.stringify(baseInput.settings);
        shown = this.sortEncoded(
          '{"sessions":' + baseSessionsJson + sharedTail + ',"settings":' + quickSettingsJson + '}',
          baseSessionsDigest + '#' + sharedTailDigest + '#' + sortPayloadDigest(quickSettingsJson)
        );
      }
    }
    let groupedInput = baseInput;
    let groupedSessionsJson = shownSessionsJson;
    let groupedSessionsDigest = shownSessionsDigest;
    if (hasFamilies) {
      if (!shown.filtered) throw new Error('missing_core_inventory');
      const matched = new Set(shown.filtered);
      const owners = new Set<string>(), members: string[] = [];
      for (const row of input.rows) {
        if (!matched.has(row.id) || row.raw['hidden_by_directory'] === true || row.raw['deleted'] === true) continue;
        const caps = row.raw['capabilities'] as Record<string, Object> | undefined;
        if (input.query && row.raw['state'] === 'offline' && caps?.['read'] === false) continue;
        owners.add(row.familyRoot || row.id);
        members.push(row.id);
      }
      const sessions: Record<string, Object>[] = [];
      const rootSessionsJson: string[] = [];
      const rootSessionsDigests: string[] = [];
      for (let i = 0; i < input.rows.length; i++) {
        const row = input.rows[i];
        if (row.familyRoot || !owners.has(row.id)) continue;
        // Group matches using their parents' own project, pin and timestamp.
        if (row.familyView) {
          const updated: Record<string, Object> = { ...row.raw, view: row.familyView };
          const serialized = JSON.stringify(updated);
          sessions.push(updated);
          rootSessionsJson.push(serialized);
          rootSessionsDigests.push(sortPayloadDigest(serialized));
        } else if (row.familyState) {
          const updated: Record<string, Object> = { ...row.raw, state: row.familyState };
          const serialized = JSON.stringify(updated);
          sessions.push(updated);
          rootSessionsJson.push(serialized);
          rootSessionsDigests.push(sortPayloadDigest(serialized));
        } else {
          sessions.push(row.raw);
          rootSessionsJson.push(rowRawJson[i]);
          rootSessionsDigests.push(rowDigests[i]);
        }
      }
      const settings: Record<string,Object> = { ...baseInput.settings, query: '', include_filter_counts: false,
        kept: baseInput.settings['quick'] === 'all' ? [] : Array.from(owners) };
      delete settings['filter_families'];
      groupedInput = { ...baseInput, sessions, settings };
      groupedSessionsJson = '[' + rootSessionsJson.join(',') + ']';
      groupedSessionsDigest = sortPayloadDigest(rootSessionsDigests.join('|'));
      this.internalPassReuseCount++;
      const groupedSettingsJson = JSON.stringify(settings);
      const grouped = this.sortEncoded(
        '{"sessions":' + groupedSessionsJson + sharedTail + ',"settings":' + groupedSettingsJson + '}',
        groupedSessionsDigest + '#' + sharedTailDigest + '#' + sortPayloadDigest(groupedSettingsJson)
      );
      grouped.unread_shown = shown.unread_shown;
      grouped.matchedMembers = members;
      shown = grouped;
    }
    if ((input.grouping === 'machine' || input.grouping === 'space') && !input.query &&
        (input.quick === 'all' || input.quick === 'needsYou') && Number(counts['needsYou']) > 0) {
      this.internalPassReuseCount++;
      const attentionSettings = { ...groupedInput.settings, grouping: 'state', quick: 'needsYou', kept: [] };
      const attentionSettingsJson = JSON.stringify(attentionSettings);
      const attention = this.sortEncoded(
        '{"sessions":' + groupedSessionsJson + sharedTail + ',"settings":' + attentionSettingsJson + '}',
        groupedSessionsDigest + '#' + sharedTailDigest + '#' + sortPayloadDigest(attentionSettingsJson)
      ).groups.find((group) => group.id === 'state/needs');
      if (attention) shown.groups = [attention, ...shown.groups];
    }
    shown.queryMatches = hasFamilies ? Array.from(new Set(base.filtered.map(id => families[id] || id))) : base.filtered;
    shown.filter_counts = counts;
    return shown;
  }

  private sortEncoded(encoded: string, precomputedDigest?: string): CoreAgentListProjection {
    const digest = precomputedDigest ?? sortPayloadDigest(encoded);
    const cached = this.sortCache.get(digest);
    if (cached !== undefined &&
        cached.len === encoded.length &&
        encoded.startsWith(cached.head) &&
        encoded.endsWith(cached.tail)) {
      this.cacheHits++;
      // Refresh LRU position without re-crossing the NAPI boundary.
      this.sortCache.delete(digest);
      this.sortCache.set(digest, cached);
      return JSON.parse(cached.rawResult) as CoreAgentListProjection;
    }
    this.cacheMisses++;
    const rawResult = native.coreProjectSort(encoded);
    const projected = JSON.parse(rawResult) as CoreAgentListProjection;
    if (!projected || !Array.isArray(projected.groups) || !Array.isArray(projected.unread_shown) || !projected.counts) {
      throw new Error('invalid_core_projection');
    }
    if (this.sortCache.size >= MAX_SORT_CACHE_ENTRIES) {
      const oldest = this.sortCache.keys().next().value;
      if (oldest !== undefined) this.sortCache.delete(oldest);
    }
    this.sortCache.set(digest, {
      len: encoded.length,
      head: encoded.slice(0, BOUNDARY_SLICE_LEN),
      tail: encoded.length > BOUNDARY_SLICE_LEN ? encoded.slice(encoded.length - BOUNDARY_SLICE_LEN) : encoded,
      rawResult
    });
    return projected;
  }
}

// Session.source on iPhone classifies the native pane identity, independently of the Agent provider.
export function agentPaneSource(pane: string): string {
  if (!pane) return '';
  const marker = pane.indexOf(':');
  const host = marker < 0 ? '' : pane.slice(0, marker);
  if (host === 'botmux') return 'feishu';
  return host === 'orca' ? '' : 'terminal';
}

export function coreAgentSortInput(input: AgentListInput): CoreSortInput {
  const machineFilter = coreMachineFilter(input);
  if (machineFilter === undefined) throw new Error('unsupported_machine_filter');
  const grouping = input.grouping === 'flat' ? 'state' : input.grouping === 'repository' ? 'space' : input.grouping;
  if (!['state', 'space', 'machine'].includes(grouping)) throw new Error('unsupported_grouping');
  const quick = {all: 'all', needs_you: 'needsYou', unread: 'unread', working: 'working'}[input.quick] || input.quick;
  if (!['all', 'needsYou', 'unread', 'working', 'backgroundWaiting'].includes(quick)) throw new Error('unsupported_quick_filter');
  const pinsSpaces: string[] = [], pinsSessions: string[] = [];
  const mutesSpaces: string[] = [], mutesSessions: string[] = [], mutesAllowed: string[] = [];
  const hubPreferences: Record<string, Object> = {};
  const managerPreferences: Record<string, Object> = {};
  // The wire maps are per owner. Read the last row for each owner, as repeated assignments did.
  const owners = new Set<string>();
  for (let i = input.rows.length - 1; i >= 0; i--) {
    const row = input.rows[i], group = rowText(row.raw, 'app_hub_group'), manager = rowText(row.raw, 'manager');
    const key = manager ? 'manager/' + group + '|' + manager : 'hub/' + group;
    if (owners.has(key)) continue;
    owners.add(key);
    const current = input.preferencesFor(row);
    const preferences: Record<string, Object> = {
      pins: {spaces: current.pinsSpaces.slice(), sessions: current.pinsSessions.slice()},
      mutes: {spaces: current.mutesSpaces.slice(), sessions: current.mutesSessions.slice(), allowed: current.mutesAllowed.slice()}
    };
    if (manager) {
      managerPreferences[group + '|' + manager] = preferences;
    } else if (group) hubPreferences[group] = preferences;
    else {
      // The legacy maps belong to the default Hub only; never concatenate owners.
      pinsSpaces.splice(0, pinsSpaces.length, ...current.pinsSpaces);
      pinsSessions.splice(0, pinsSessions.length, ...current.pinsSessions);
      mutesSpaces.splice(0, mutesSpaces.length, ...current.mutesSpaces);
      mutesSessions.splice(0, mutesSessions.length, ...current.mutesSessions);
      mutesAllowed.splice(0, mutesAllowed.length, ...current.mutesAllowed);
    }
  }
  return {sessions: input.rows.map((row) => row.raw), machines: input.machines,
    pins: {spaces: pinsSpaces, sessions: pinsSessions}, mutes: {spaces: mutesSpaces, sessions: mutesSessions, allowed: mutesAllowed},
    hub_preferences: hubPreferences,
    manager_preferences: managerPreferences,
    interactions: input.interactions || [],
    settings: {...input.coreSettings, grouping, quick, query: input.query, machine_filter: machineFilter, kept: input.kept, history: input.history}};
}

export function coreMachineFilter(input: AgentListInput): string | undefined {
  if (!input.machineFilter) return '';
  if (input.machineFilter.includes('|') && input.machineFilter[0] !== '[') return input.machineFilter;
  if (input.machineFilter[0] === '[') {
    try {
      const parsed = JSON.parse(input.machineFilter) as Object[];
      if (parsed.length !== 3) return undefined;
      const group = typeof parsed[0] === 'string' ? parsed[0] as string : '';
      const id = typeof parsed[2] === 'string' ? parsed[2] as string : '';
      const manager = typeof parsed[1] === 'string' ? parsed[1] as string : '';
      if (!id) return undefined;
      if (manager) return (group ? group + '|' : '') + manager + '|' + id;
      return group ? group + '|' + id : id;
    } catch (_) { return undefined; }
  }
  return input.machineFilter;
}

/** The shared core's old-hub AgentView fallback (`persona_core::state::legacy_views`). */
export function nativeAgentViews(input: string): string {
  return native.coreProjectAgentViews(input);
}

export function nativeCoreProjection(input: AgentListInput): CoreAgentListProjection {
  return JSON.parse(native.coreProjectSort(JSON.stringify(coreAgentSortInput(input)))) as CoreAgentListProjection;
}

function rowText(value: Record<string, Object>, key: string): string {
  const item = value[key];
  return typeof item === 'string' ? item : '';
}
