import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { SideFoldSession, SideFoldResult } from './SideFold.ts';

const inventory = new BackgroundProjection();
const route = new BackgroundProjection();

export function bindSideFoldCore(worker: ProjectionWorker | undefined): void {
  inventory.bind(worker);
  route.bind(worker);
}

export function clearSideFoldCore(): void {
  inventory.clear();
  route.clear();
}

interface Root {
  id: string;
  state: string;
}

interface Card {
  id: string;
  home: string;
  chat: string;
}

interface Page {
  fold: Record<string, Object>;
  rows: Root[];
  cards: Card[];
}

export function sideRoutesEnabled(): boolean { return route.enabled; }

function id(value: string): boolean {
  return typeof value === 'string' && value.length > 0 && value.length <= 128 && value.trim() === value;
}

function decode(raw: string): Page | undefined {
  try {
    const page = JSON.parse(raw) as Page;
    if (page.fold && typeof page.fold === 'object' && !Array.isArray(page.fold) && Object.keys(page.fold).length === 0 &&
      Array.isArray(page.rows) && Array.isArray(page.cards)) return page;
  } catch (_) {
    return undefined;
  }
  return undefined;
}

// The caller has already resolved nested records. A side's home is its parent, but its own chat
// (or that of a row going through it) is still the destination without side folding enabled.
export function projectedCardSession(machine: string, session: string, under: string, other: string,
  kind: string, side: string, fold: boolean, pureTS: () => string): string {
  if (!route.enabled || !id(machine) || machine.includes('/') || !id(session) || !id(under) || under === session ||
    (other && other !== machine) || (side && (!id(side) || kind === 'side'))) return pureTS();
  const card: Record<string, string> = { 'id': '0', 'machine_id': machine, 'session_id': session,
    'folded_under': under, 'folded_as': kind === 'side' ? 'side' : '', 'folded_side': side };
  const request: Record<string, Object> = { 'paged': true, 'sessions': [], 'interactions': [card] };
  const input = JSON.stringify(request);
  const cached = route.cached(input);
  if (!cached) {
    const local = pureTS();
    const chat = kind === 'side' ? session : (side || under);
    const expected: Page = { fold: {}, rows: [], cards: [{ id: '0', home: machine + '/' + under, chat: machine + '/' + chat }] };
    if (local === (fold ? under : chat)) route.read(input, JSON.stringify(expected));
    return local;
  }
  const page = decode(cached);
  if (!page || page.rows.length !== 0 || page.cards.length !== 1) return pureTS();
  const result = page.cards[0];
  const target = fold ? result.home : result.chat;
  if (result.id !== '0' || typeof target !== 'string' || !target.startsWith(machine + '/')) return pureTS();
  return target.slice(machine.length + 1);
}

/** Only placements and ordered roots are shared on a held page. TS still counts current members
 * (including locally seen rows), sorts the panel and produces the unread summary. With no members
 * the hub's side-only counts supply the entire state calculation. No titles or row objects are cached. */
export class SideFoldRun {
  private input: string = '';
  private readonly positions = new Map<string, number>();
  private readonly members: number[] = [];
  private readonly sessions: readonly SideFoldSession[];

  private constructor(sessions: readonly SideFoldSession[]) {
    this.sessions = sessions;
  }

  static start(sessions: readonly SideFoldSession[], groups: ReadonlySet<string>, candidates: number[]): SideFoldRun | undefined {
    if (!inventory.enabled || !sessions.length || sessions.length > 128) return undefined;
    const run = new SideFoldRun(sessions);
    const first = sessions[0];
    if (typeof first.group !== 'string' || typeof first.manager !== 'string' || first.group.length > 128 ||
      first.manager.length > 128 || !groups.has(first.group)) return undefined;
    const rows: Record<string, Object>[] = [];
    const cards: Record<string, string>[] = [];
    const unique = new Set<string>();
    for (let i = 0; i < sessions.length; i++) {
      const s = sessions[i];
      if (s.group !== first.group || s.manager !== first.manager || !id(s.machineId) || s.machineId.includes('/') ||
        !id(s.sessionId) || !s.key || s.key.length > 512 || unique.has(s.key) || !id(s.state)) return undefined;
      const path = s.machineId + '/' + s.sessionId;
      if (run.positions.has(path)) return undefined;
      unique.add(s.key);
      run.positions.set(path, i);
      const row: Record<string, Object> = { 'machine_id': s.machineId, 'session_id': s.sessionId, 'state': s.state,
        'assistant': s.assistant, 'awaits_reply': s.awaitsReply };
      if (i === 0) { row['group'] = first.group; row['manager'] = first.manager; }
      if (candidates[cards.length] === i) {
        if (!id(s.foldedUnder) || (s.foldedUnderMachineId && s.foldedUnderMachineId !== s.machineId) ||
          (s.foldedSide && (!id(s.foldedSide) || s.foldedAs === 'side'))) return undefined;
        row['folded_under'] = s.foldedUnder;
        row['folded_as'] = s.foldedAs === 'side' ? 'side' : '';
        row['folded_side'] = s.foldedSide;
        cards.push({ 'id': String(i), 'machine_id': s.machineId, 'session_id': s.sessionId });
        run.members.push(i);
      } else if (!candidates.length && s.children && s.children.sides > 0) {
        const c = s.children;
        if (![c.sides, c.sidesWorking, c.sidesNeedsYou, c.sidesUnread].every(n => Number.isSafeInteger(n) && n >= 0)) return undefined;
        const counts: Record<string, number> = { 'total': c.sides, 'working': c.sidesWorking,
          'needs_you': c.sidesNeedsYou, 'sides_unread': c.sidesUnread };
        row['children'] = counts;
      }
      rows.push(row);
    }
    const request: Record<string, Object> = { 'paged': true, 'sessions': rows, 'interactions': cards };
    run.input = JSON.stringify(request);
    return run.input.length <= 65536 ? run : undefined;
  }

  // The first read determines the complete expected plan, including both targets and array order.
  // A missing parent, fallback across managers or other non-equivalent lookup never seeds a cache hit.
  submit(local: SideFoldResult): void {
    const expected: Page = { fold: {}, rows: [], cards: [] };
    for (const row of local.listed) {
      const path = row.machineId + '/' + row.sessionId;
      const i = this.positions.get(path);
      if (i === undefined) return;
      expected.rows.push({ id: path, state: this.members.length ? this.sessions[i].state : row.state });
    }
    for (const i of this.members) {
      const s = this.sessions[i];
      const home = s.machineId + '/' + s.foldedUnder;
      const parent = this.positions.get(home);
      if (parent === undefined || local.homeByRow.get(s.key) !== this.sessions[parent].key) return;
      const chat = s.foldedAs === 'side' ? s.sessionId : s.foldedSide;
      if (local.chatByRow.get(s.key) !== JSON.stringify([s.group, s.manager, s.machineId, chat])) return;
      expected.cards.push({ id: String(i), home, chat: s.machineId + '/' + chat });
    }
    inventory.read(this.input, JSON.stringify(expected));
  }

  cached(): SidePlan | undefined {
    const raw = inventory.cached(this.input);
    if (!raw) return undefined;
    const page = decode(raw);
    if (!page || page.rows.length + this.members.length !== this.sessions.length || page.cards.length !== this.members.length) return undefined;
    const plan = new SidePlan();
    for (const row of page.rows) {
      const index = this.positions.get(row.id);
      if (index === undefined || typeof row.state !== 'string') return undefined;
      plan.roots.push(index);
      if (!this.members.length) plan.states.set(index, row.state);
    }
    for (let j = 0; j < page.cards.length; j++) {
      const i = this.members[j], card = page.cards[j];
      const parent = this.positions.get(card.home);
      const prefix = this.sessions[i].machineId + '/';
      if (card.id !== String(i) || parent === undefined || !card.chat.startsWith(prefix)) return undefined;
      plan.add(i, parent);
      plan.chats.set(i, card.chat.slice(prefix.length));
    }
    return plan;
  }
}

export class SidePlan {
  readonly roots: number[] = [];
  readonly folded = new Set<number>();
  readonly states = new Map<number, string>();
  readonly chats = new Map<number, string>();
  readonly members = new Map<number, number[]>();

  add(index: number, parent: number): void {
    this.folded.add(index);
    const list = this.members.get(parent) || [];
    list.push(index);
    this.members.set(parent, list);
  }
}
