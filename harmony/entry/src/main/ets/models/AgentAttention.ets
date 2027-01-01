import type { AgentView } from './AgentViewWire';
import { AgentViewCard, agentViews, rowView } from './AgentViews';
import { ResourceRow, Wire } from './Wire';

/** Routing and visibility feed the badge. Question evidence is available to the matching Needs You row. */
export class AgentAttentionCard {
  readonly id: string;
  readonly machine: string;
  readonly session: string;
  readonly kind: string;
  readonly held: boolean;
  readonly hiddenByDirectory: boolean;
  readonly muted: boolean;
  readonly hidden: boolean;
  readonly createdAt: string;
  readonly mirrorOf: string;
  readonly questionSourceUnavailable: boolean;
  readonly answerDelivery: string;
  readonly contextView?: Record<string, Object>;
  readonly contextQuestion: string;
  readonly contextCreatedAt: number;

  constructor(id: string, machine: string, session: string, card: Record<string, Object>, envelope: Record<string, Object>) {
    this.id = id;
    this.machine = machine;
    this.session = session;
    this.kind = Wire.text(card, 'kind') || Wire.text(envelope, 'kind');
    this.held = Wire.bool(card, 'delegating') || Wire.bool(envelope, 'delegating');
    this.hiddenByDirectory = Wire.bool(card, 'hidden_by_directory') || Wire.bool(envelope, 'hidden_by_directory');
    this.muted = Wire.bool(card, 'muted') || Wire.bool(envelope, 'muted');
    this.hidden = this.hiddenByDirectory || this.muted;
    this.createdAt = Wire.text(card, 'created_at');
    this.mirrorOf = Wire.text(card, 'mirror_of') || Wire.text(envelope, 'mirror_of');
    this.questionSourceUnavailable = Wire.bool(card, 'question_source_unavailable') || Wire.bool(envelope, 'question_source_unavailable');
    this.answerDelivery = Wire.text(card, 'answer_delivery') || Wire.text(envelope, 'answer_delivery');
    const expires = Date.parse(Wire.text(card, 'expires_at'));
    const context = this.kind === 'question' && Wire.text(card, 'tool_name') === 'ask_user' && !this.held && !this.hidden &&
      !Wire.bool(card, 'private') && !this.mirrorOf &&
      (!Number.isFinite(expires) || expires <= 0 || expires > Date.now()) ? Wire.object(card, 'context_view') : undefined;
    const fallback = context ? Wire.text(context, 'fallback') : '';
    if (context && fallback.length <= 4000 && fallback.trim() && Array.from(fallback).length <= 2000) {
      const question = Wire.rows(card, 'questions')[0];
      this.contextView = context;
      this.contextQuestion = question ? Wire.text(question, 'question') : '';
      this.contextCreatedAt = Date.parse(this.createdAt) || 0;
    } else {
      this.contextQuestion = '';
      this.contextCreatedAt = 0;
    }
  }
}

export function agentAttentionCards(input: Record<string, Object>[], manager: string): AgentAttentionCard[] {
  const result: AgentAttentionCard[] = [];
  const seen = new Set<string>();
  for (const envelope of input) {
    const nested = Wire.object(envelope, 'interaction');
    const card = Object.keys(nested).length ? nested : envelope;
    const owner = Wire.text(envelope, 'manager') || Wire.text(envelope, 'manager_id') ||
      Wire.text(card, 'manager') || Wire.text(card, 'manager_id') || manager;
    const id = Wire.text(card, 'id');
    const machine = Wire.text(card, 'machine_id') || Wire.text(envelope, 'machine_id');
    const session = Wire.text(card, 'session_id') || Wire.text(envelope, 'session_id');
    const key = JSON.stringify([machine, session, id]);
    const status = Wire.text(envelope, 'status') || Wire.text(card, 'status');
    if (owner !== manager || !id || !machine || seen.has(key) ||
      ['resolved', 'closed', 'expired', 'dismissed', 'cancelled'].includes(status)) continue;

    seen.add(key);
    result.push(new AgentAttentionCard(id, machine, session, card, envelope));
  }
  return result;
}

function sessionKey(machine: string, session: string): string {
  return machine + '/' + session;
}

export interface AssistantQuestionEvidenceRow {
  card: AgentAttentionCard;
  row: ResourceRow;
}

/** Route evidence through its Assistant chat. The open chat already presents its question in the transcript. */
export function assistantQuestionEvidenceRows(cards: AgentAttentionCard[], conversations: ResourceRow[], current: ResourceRow,
  hub: string, manager: string): AssistantQuestionEvidenceRow[] {
  const currentTarget = current.kind === 'conversation' ? sessionKey(current.machine, current.session || current.id) : '';
  const chats = new Map<string, ResourceRow>();
  for (const row of conversations) {
    if (row.kind !== 'conversation' || !row.machine || !row.id ||
      row.group && row.group !== hub || row.manager && row.manager !== manager) continue;
    const data = row.readData();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'deleted') || Wire.bool(data, 'muted')) continue;
    const target = sessionKey(row.machine, row.session || row.id);
    if (target !== currentTarget) chats.set(target, row);
  }
  const matches: AssistantQuestionEvidenceRow[] = [];
  for (const card of cards) {
    if (!card.contextView) continue;
    const row = chats.get(sessionKey(card.machine, card.session));
    if (row) matches.push({ row: row, card: card });
  }
  return matches;
}

function isBotHomeRow(row: ResourceRow): boolean {
  return Wire.bool(Wire.object(row.readData(), 'bot'), 'home');
}

export interface AgentAttentionBadgeTally {
  readonly count: number;
  readonly botHomes: number;
}

let projectNeedsYou: ((input: string) => string) | undefined;

export function bindAgentNeedsYouCore(hook: ((input: string) => string) | undefined): void {
  projectNeedsYou = hook;
}

// Bound synchronous bridge work to small snapshots. Never truncate a roster to fit the budget.
const MAX_BADGE_PROJECTION_RECORDS: number = 200;

// Keep card bodies, question evidence, session titles and transcripts out of the synchronous projection.
const NEEDS_YOU_FIELDS: string[] = ['state', 'status', 'state_since', 'updated_at', 'folded_under',
  'folded_under_machine_id', 'assistant', 'hidden_by_directory', 'session_hidden', 'archived', 'quiet', 'hidden_in_agents'];

function needsYouSession(row: ResourceRow): Record<string, Object> {
  const data = row.readData();
  const session: Record<string, Object> = { 'machine_id': row.machine, 'session_id': row.session || row.id };
  for (const key of NEEDS_YOU_FIELDS) {
    if (data[key] !== undefined) session[key] = data[key];
  }
  if (isBotHomeRow(row)) {
    const bot: Record<string, Object> = { 'home': true };
    session['bot'] = bot;
  }
  return session;
}

function needsYouCard(card: AgentAttentionCard): Record<string, Object> {
  const pending: Record<string, Object> = { 'id': card.id, 'machine_id': card.machine, 'session_id': card.session,
    'kind': card.kind, 'delegating': card.held };
  if (card.createdAt) pending['created_at'] = card.createdAt;
  if (card.mirrorOf) pending['mirror_of'] = card.mirrorOf;
  if (card.questionSourceUnavailable) pending['question_source_unavailable'] = true;
  if (card.answerDelivery) pending['answer_delivery'] = card.answerDelivery;
  return pending;
}

function coreBadge(sessions: ResourceRow[], cards: AgentAttentionCard[], quiet: Set<string>,
  muted: (row: ResourceRow, space: string) => boolean): AgentAttentionBadgeTally | undefined {
  const hook = projectNeedsYou;
  // Never replace a manager's view, even when only part of the roster carries it.
  if (!hook || sessions.length + cards.length + quiet.size > MAX_BADGE_PROJECTION_RECORDS ||
    sessions.some((row: ResourceRow): boolean => rowView(row) !== undefined)) return undefined;
  try {
    const mutedKeys = new Set<string>();
    for (const row of sessions) {
      if (muted(row, row.badgeFields().space)) mutedKeys.add(sessionKey(row.machine, row.session || row.id));
    }
    const interactions: Record<string, Object>[] = [];
    for (const card of cards) {
      if (card.hiddenByDirectory) continue;
      // The hub stamps the asker's mute, not the folded row's. Rust needs even a muted child's
      // card to distinguish a held request from a terminal wait on its unmuted parent.
      if (card.muted && card.session) mutedKeys.add(sessionKey(card.machine, card.session));
      interactions.push(needsYouCard(card));
    }
    const mutes: Record<string, Object> = { 'sessions': Array.from(mutedKeys), 'spaces': new Array<string>(), 'allowed': new Array<string>() };
    const input: Record<string, Object> = {
      'sessions': sessions.map(needsYouSession), 'quiet': Array.from(quiet), 'mutes': mutes, 'interactions': interactions
    };
    const result = Wire.parse(hook(JSON.stringify(input)));
    const count = Wire.number(result, 'badge', -1);
    const homes = Wire.has(result, 'bot_homes') ? Wire.number(result, 'bot_homes', -1) : 0;
    const rows = result['rows'], counted = result['badge_rows'];
    if (!Number.isSafeInteger(count) || count < 0 || count !== Wire.number(result, 'header', -1) ||
      !Number.isSafeInteger(homes) || homes < 0 || homes > count ||
      !Array.isArray(rows) || !Array.isArray(counted) || counted.length !== count || rows.length < count) {
      return undefined;
    }
    return { count: count, botHomes: homes };
  } catch (_) {
    // An incompatible library or rejected snapshot must not be treated as an authoritative zero.
    return undefined;
  }
}

/**
 * The Agents badge: the Needs you rows of one connected Hub and assistant, independent of active list filters. A
 * session counts when its view says so (`Session.view.counted`, else the core's fallback); a card no session stands
 * for is a row of its own, as AgentsNeedsYou.rows on iPhone (`spec/fixtures/needs-you`). A counted bot Home Chat is
 * reported in `botHomes` without changing `count`.
 */
export function waitingAgentBadgeTally(rows: ResourceRow[], todos: ResourceRow[], cards: AgentAttentionCard[],
  group: string, manager: string, muted: (row: ResourceRow, space: string) => boolean, authoritative: boolean): AgentAttentionBadgeTally {
  const quietTodos = new Set<string>();
  const quiet = new Set<string>();
  for (const todo of todos) {
    if (todo.group && todo.group !== group || todo.manager && todo.manager !== manager) continue;
    const data = todo.data();
    if (!Wire.bool(data, 'quiet')) continue;
    quietTodos.add(todo.id);
    for (const agent of Wire.rows(data, 'agents')) quiet.add(sessionKey(Wire.text(agent, 'machine_id'), Wire.text(agent, 'session_id')));
  }
  const sessions = rows.filter((row: ResourceRow): boolean =>
    row.kind === 'session' && (!row.group || row.group === group) && (!row.manager || row.manager === manager));
  for (const row of sessions) {
    if (quietTodos.has(row.badgeFields().quietTodo)) quiet.add(sessionKey(row.machine, row.session || row.id));
  }
  if (authoritative) {
    const projected = coreBadge(sessions, cards, quiet, muted);
    if (projected) return projected;
  }
  const known = authoritative ? cards.filter((card: AgentAttentionCard): boolean => !card.hidden && !!card.session)
    .map((card: AgentAttentionCard): AgentViewCard => {
      const view = new AgentViewCard();
      view.machine_id = card.machine; view.session_id = card.session; view.id = card.id; view.kind = card.kind;
      view.delegating = card.held;
      return view;
    }) : undefined;
  const views = agentViews(sessions, known, (row: ResourceRow): boolean => muted(row, row.badgeFields().space), quiet);
  let count = views.filter((view: AgentView): boolean => view.counted === true).length;
  let botHomes: number = 0;
  for (let i = 0; i < views.length; i++) {
    if (views[i].counted === true && isBotHomeRow(sessions[i])) botHomes++;
  }
  const sessionless = new Set<string>();
  for (const card of cards) {
    if (!card.session && !card.held && !card.hidden) sessionless.add(JSON.stringify([card.machine, card.id]));
  }
  count += sessionless.size;
  return { count: count, botHomes: botHomes };
}

export function waitingAgentBadge(rows: ResourceRow[], todos: ResourceRow[], cards: AgentAttentionCard[],
  group: string, manager: string, muted: (row: ResourceRow, space: string) => boolean, authoritative: boolean): number {
  return waitingAgentBadgeTally(rows, todos, cards, group, manager, muted, authoritative).count;
}
