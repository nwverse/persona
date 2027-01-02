import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectRewindEditOrFallback } from './CoreProjections.ts';
import type { JsonObject, TranscriptItem } from './Domain';
import type { BranchBannerState, BranchPayload, BranchSwitcherState, BranchViewInput, BranchViewProjection,
  SelectedBranchRef, TailDisclosureState } from './RewindEdit.ts';

const views = new BackgroundProjection();

export function bindBranchViewCore(worker: ProjectionWorker | undefined): void { views.bind(worker); }
export function clearBranchViewCore(): void { views.clear(); }

interface Version {
  branch_id?: string;
  version_index: number;
  current: boolean;
}

interface Group {
  group_id: string;
  anchor_item_id: string;
  current_index: number;
  total: number;
  versions: Version[];
}

interface Row {
  id: string;
  ts?: string;
  fold?: Record<string, string>;
  branch_group?: Group;
}

interface Card {
  id: string;
  after_item_id?: string;
  at?: string;
}

interface History {
  branch_id: string;
  anchor_item_id: string;
  replaced_item_id: string;
  superseded_by_item_id?: string;
  version_index: number;
  total?: number;
  return_version_index?: number;
  items: Row[];
  feed: Card[];
}

interface Snapshot {
  active_items: Row[];
  active_feed: Card[];
  tail_branches: Record<string, string>[];
  branch_payloads: Record<string, History>;
  selected_branch: SelectedBranchRef | null;
}

interface View {
  viewing_history: boolean;
  composer_read_only: boolean;
  banner: BranchBannerState | null;
  visible_item_ids: string[];
  visible_feed_ids: string[];
  switchers: Record<string, BranchSwitcherState>;
  tail_disclosure: TailDisclosureState | null;
}

function bounded(s: string): boolean {
  return typeof s === 'string' && s.length <= 256 && !/[\ud800-\udfff]/u.test(s);
}

function id(s: string): boolean {
  return bounded(s) && !!s.trim() && s !== '__proto__' && s !== 'constructor' && s !== 'prototype';
}

function positive(n: number): boolean { return Number.isSafeInteger(n) && n > 0 && n <= 4294967295; }

// The cache stores identities, never rows. Build unique indexes from this read, including the selected
// payload only. Bypass collisions rather than substituting an active row for a historical one.
class BranchRead {
  readonly items = new Map<string, TranscriptItem>();
  readonly cards = new Map<string, JsonObject>();
  private versions: number = 0;

  private group(raw: JsonObject): Group | undefined {
    const g = raw as Object as Group;
    if (!id(g.group_id) || !bounded(g.anchor_item_id) || !positive(g.total) || !positive(g.current_index) ||
      !Array.isArray(g.versions) || !g.versions.length || g.versions.length > 128 - this.versions) return undefined;
    this.versions += g.versions.length;
    const versions: Version[] = [];
    for (const v of g.versions) {
      if (!v || !positive(v.version_index) || (v.branch_id !== undefined && !id(v.branch_id))) return undefined;
      versions.push({ branch_id: v.branch_id, version_index: v.version_index, current: v.current === true });
    }
    return { group_id: g.group_id, anchor_item_id: g.anchor_item_id, current_index: g.current_index, total: g.total, versions };
  }

  private rows(items: readonly TranscriptItem[], active: boolean): Row[] | undefined {
    const rows: Row[] = [];
    for (const item of items) {
      if (!id(item.id) || this.items.has(item.id)) return undefined;
      this.items.set(item.id, item);
      const row: Row = { id: item.id };
      if (active) {
        if (typeof item.ts === 'string') {
          if (!bounded(item.ts)) return undefined;
          row.ts = item.ts;
        }
        if (item.fold) {
          if (!bounded(item.fold.through_id)) return undefined;
          row.fold = { 'through_id': item.fold.through_id };
        }
        if (item.branch_group !== undefined) {
          if (!item.branch_group) return undefined;
          row.branch_group = this.group(item.branch_group);
          if (!row.branch_group) return undefined;
        }
      }
      rows.push(row);
    }
    return rows;
  }

  private feed(feed: readonly JsonObject[]): Card[] | undefined {
    const cards: Card[] = [];
    for (const card of feed) {
      const key = card['id'];
      if (typeof key !== 'string' || !id(key) || this.cards.has(key)) return undefined;
      this.cards.set(key, card);
      const after = card['after_item_id'];
      const at = card['at'];
      const entry: Card = { id: key };
      if (typeof after === 'string') {
        if (!bounded(after)) return undefined;
        entry.after_item_id = after;
      }
      if (typeof at === 'string') {
        if (!bounded(at)) return undefined;
        entry.at = at;
      }
      cards.push(entry);
    }
    return cards;
  }

  request(input: BranchViewInput, history: BranchPayload | undefined): string {
    const selection = input.selected_branch;
    if (selection && (!id(selection.branch_id) || !id(selection.group_id))) return '';
    const count = input.active_items.length + input.active_feed.length + input.tail_branches.length +
      (history ? history.items.length + history.feed.length : 0);
    if (!count || count > 128) return '';
    const active = this.rows(input.active_items, true);
    const feed = this.feed(input.active_feed);
    if (!active || !feed) return '';
    const tails: Record<string, string>[] = [];
    for (const tail of input.tail_branches) {
      if (!id(tail.branch_id) || !id(tail.group_id) || !bounded(tail.anchor_item_id)) return '';
      tails.push({ 'branch_id': tail.branch_id, 'group_id': tail.group_id, 'anchor_item_id': tail.anchor_item_id });
    }
    const payloads: Record<string, History> = {};
    if (history) {
      if (!selection || history.branch_id !== selection.branch_id || !bounded(history.anchor_item_id) ||
        !bounded(history.replaced_item_id) || !bounded(history.superseded_by_item_id ?? '') || !positive(history.version_index) ||
        (history.total !== undefined && !positive(history.total)) ||
        (history.return_version_index !== undefined && !positive(history.return_version_index))) return '';
      const rows = this.rows(history.items, false);
      const cards = this.feed(history.feed);
      if (!rows || !cards) return '';
      payloads[history.branch_id] = { branch_id: history.branch_id, anchor_item_id: history.anchor_item_id,
        replaced_item_id: history.replaced_item_id, superseded_by_item_id: history.superseded_by_item_id,
        version_index: history.version_index, total: history.total, return_version_index: history.return_version_index,
        items: rows, feed: cards };
    }
    const snapshot: Snapshot = { active_items: active, active_feed: feed, tail_branches: tails, branch_payloads: payloads,
      selected_branch: selection ? { group_id: selection.group_id, branch_id: selection.branch_id } : null };
    const request: Record<string, Object> = { 'operation': 'branch_view', 'input': snapshot };
    return JSON.stringify(request);
  }

  decode(raw: string, history: BranchPayload | undefined): BranchViewProjection | undefined {
    const v = JSON.parse(raw) as View;
    if (v.viewing_history !== !!history || v.composer_read_only !== !!history || !Array.isArray(v.visible_item_ids) ||
      !Array.isArray(v.visible_feed_ids) || !v.switchers || typeof v.switchers !== 'object') return undefined;
    const items: TranscriptItem[] = [];
    const feed: JsonObject[] = [];
    const switchers: Record<string, BranchSwitcherState> = {};
    for (const key of v.visible_item_ids) {
      const item = this.items.get(key);
      if (!item) return undefined;
      items.push(item);
      if (v.switchers[key] && Object.prototype.hasOwnProperty.call(v.switchers, key)) switchers[key] = v.switchers[key];
    }
    if (Object.keys(switchers).length !== Object.keys(v.switchers).length) return undefined;
    for (const key of v.visible_feed_ids) {
      const card = this.cards.get(key);
      if (!card) return undefined;
      feed.push(card);
    }
    return { viewing_history: v.viewing_history, composer_read_only: v.composer_read_only, banner: v.banner,
      visible_items: items, visible_item_ids: v.visible_item_ids, visible_feed: feed, visible_feed_ids: v.visible_feed_ids,
      switchers, tail_disclosure: v.tail_disclosure, partial: history ? history.partial : false };
  }
}

function encode(view: BranchViewProjection): string {
  const switchers: Record<string, BranchSwitcherState> = {};
  for (const key of Object.keys(view.switchers).sort()) switchers[key] = view.switchers[key];
  const expected: View = { viewing_history: view.viewing_history, composer_read_only: view.composer_read_only,
    banner: view.banner, visible_item_ids: view.visible_item_ids.slice(), visible_feed_ids: view.visible_feed_ids.slice(),
    switchers, tail_disclosure: view.tail_disclosure };
  return JSON.stringify(expected);
}

export function projectedBranchView(input: BranchViewInput, pureTS: (input: BranchViewInput) => BranchViewProjection): BranchViewProjection {
  if (!views.enabled) return pureTS(input);
  const read = new BranchRead();
  const history = input.selected_branch ? input.branch_payloads[input.selected_branch.branch_id] : undefined;
  const request = read.request(input, history);
  if (!request || request.length > 65536) return pureTS(input);
  return projectRewindEditOrFallback(request, (raw: string) => read.decode(raw, history), (): BranchViewProjection => {
    const local = pureTS(input);
    if (views.canSubmit) views.read(request, encode(local));
    return local;
  }, views);
}
