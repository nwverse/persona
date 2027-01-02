// Web replay of the shared Inbox offers fixtures (spec/fixtures/inbox-offers): every case pins what the hub offers
// and what Web's pure helpers draw from it, plus the fallback for managers that predate offers (N-1).
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../i18n";
import type { InboxItem } from "./inbox";
import { suggestionButtons, type InboxSuggestion } from "./inbox-events";
import {
  agentChoices,
  conversationChoices,
  conversationChoicesInMenu,
  handOffPresets,
  sessionTargetPath,
  startTarget,
  type AgentChoice,
} from "./inbox-handoff";
import type {
  InboxHandoffAgent,
  InboxHandoffConversation,
  InboxHandoffOffers,
  InboxHandoffPreset,
  InboxSuggestionAction,
} from "./inbox-offers-wire";
import { canDraft } from "./inbox-page";

interface ItemInput {
  channel: string;
  done: boolean;
  suggestion: string;
  handback: boolean;
  quarantined: boolean;
  policy_route: string;
}

interface ItemCase {
  name: string;
  input: ItemInput;
  expected: { offers: { can_reply: boolean; can_draft: boolean } };
}

interface SuggestionInput {
  kind: string;
  handback: boolean;
}

interface SuggestionCase {
  name: string;
  input: SuggestionInput;
  expected: { offers: { actions: InboxSuggestionAction[] } };
}

interface FixtureCapabilities {
  read?: boolean;
  send?: boolean;
  interrupt?: boolean;
  approve?: boolean;
  terminal?: boolean;
  attach?: boolean;
}

interface FixtureSession {
  machine_id: string;
  session_id: string;
  title?: string;
  cwd?: string;
  state?: string;
  status?: string;
  updated_at?: string;
  assistant?: boolean;
  archived?: boolean;
  source_kind?: string;
  capabilities?: FixtureCapabilities;
}

interface FixtureComputer {
  name: string;
  online: boolean;
  sessions: FixtureSession[];
}

interface HandoffInput {
  lang: string;
  all_conversations?: boolean;
  computers: FixtureComputer[];
}

interface HandoffExpected {
  presets: InboxHandoffPreset[];
  targets: InboxHandoffAgent[];
  more: number;
  conversations?: InboxHandoffConversation[];
  more_conversations?: number;
}

interface HandoffCase {
  name: string;
  input: HandoffInput;
  expected: { handoff: HandoffExpected };
}

function loadCases<T>(name: string): T[] {
  const path = fileURLToPath(new URL(`../../../spec/fixtures/inbox-offers/${name}`, import.meta.url));
  return (JSON.parse(readFileSync(path, "utf8")) as { version: number; cases: T[] }).cases;
}

const itemCases = loadCases<ItemCase>("items.json");
const suggestionCases = loadCases<SuggestionCase>("suggestions.json");
const handoffCases = loadCases<HandoffCase>("handoff.json");

const ITEM_CASE_NAMES = [
  "open_chat",
  "open_mail",
  "connector_that_takes_replies",
  "connector_that_takes_no_reply",
  "no_way_back",
  "done_keeps_reply_not_draft",
  "suggested_reply_waits",
  "reply_handed_back_is_no_suggested_reply",
  "other_suggestion_leaves_draft",
  "quarantined_from_ai",
  "policy_owner_draft",
  "policy_owner_only",
  "policy_bot",
  "policy_no_reply",
] as const;

const SUGGESTION_CASE_NAMES = [
  "reply",
  "agent",
  "handoff",
  "conclusion_is_only_read",
  "todo_edits_on_its_card",
  "unknown_kind_is_not_edited_blind",
  "handback_reply",
  "handback_conclusion",
] as const;

const HANDOFF_CASE_NAMES = [
  "presets_en",
  "presets_zh_hans",
  "presets_ja",
  "newest_three_agents_that_take_it",
  "same_instant_keeps_machine_then_session_order",
  "all_eligible_conversations_on_request",
] as const;

const baseItem = (): InboxItem => ({
  id: "fixture-item",
  source: "fixture",
  kind: "mention",
  account: "fixture",
  account_name: "Fixture",
  title: "Fixture item",
  preview: "",
  count: 1,
});

function fixtureItem(input: ItemInput, offers: ItemCase["expected"]["offers"]): InboxItem {
  const connector =
    input.channel === "connector"
      ? { thread: "fixture-thread", can_reply: true }
      : input.channel === "connector_closed"
        ? { thread: "fixture-thread", can_reply: false }
        : undefined;
  return { ...baseItem(), ...(connector ? { connector } : {}), can_reply: offers.can_reply, can_draft: offers.can_draft };
}

function legacyItem(input: ItemInput): InboxItem {
  const connector =
    input.channel === "connector"
      ? { thread: "fixture-thread", can_reply: true }
      : input.channel === "connector_closed"
        ? { thread: "fixture-thread", can_reply: false }
        : undefined;
  return { ...baseItem(), ...(connector ? { connector } : {}) };
}

function confirmLabel(input: SuggestionInput): string {
  if (input.handback) return t("lib-inbox-events.confirm");
  switch (input.kind) {
    case "reply":
      return t("lib-inbox-events.send");
    case "handoff":
      return t("lib-inbox-events.hand_off");
    case "agent":
      return t("lib-inbox-events.start");
    case "conclusion":
      return t("lib-inbox-events.got_it");
    case "todo":
      return t("lib-inbox-events.add_todo");
    default:
      return t("lib-inbox-events.confirm");
  }
}

function compareText(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function sessionTitleOf(session: FixtureSession): string {
  const title = (session.title ?? "").trim();
  if (title) return title;
  const dir = (session.cwd ?? "").replace(/\/+$/, "");
  if (!dir) return "";
  const parts = dir.split("/").filter(Boolean);
  return parts.length ? parts[parts.length - 1] : "";
}

function sessionMachineOf(computer: FixtureComputer, session: FixtureSession): string {
  return computer.name.trim() || session.machine_id;
}

function sessionIsLive(computer: FixtureComputer, session: FixtureSession): boolean {
  if (!computer.online) return false;
  if (session.state === "offline") return false;
  if ((session.state ?? "") === "" && session.status === "offline") return false;
  return true;
}

function sessionIsAgent(session: FixtureSession): boolean {
  if (session.archived) return false;
  if (session.capabilities !== undefined) {
    if (session.capabilities.send === false) return false;
  } else if (session.source_kind) {
    return false;
  }
  return !session.assistant;
}

function activeMs(session: FixtureSession): number {
  const ms = session.updated_at ? Date.parse(session.updated_at) : Number.NaN;
  return Number.isNaN(ms) ? Number.NEGATIVE_INFINITY : ms;
}

/** The client's own eligible Agents from the fixture's computers: live, taking messages, newest first, with the
 *  manager's tie-break of machine then session id. */
function ownAgents(computers: FixtureComputer[]): AgentChoice[] {
  const records = computers
    .flatMap((computer) => computer.sessions.map((session) => ({ computer, session })))
    .sort((a, b) => compareText(a.session.machine_id, b.session.machine_id) || compareText(a.session.session_id, b.session.session_id));
  return records
    .filter(({ computer, session }) => sessionIsLive(computer, session) && sessionIsAgent(session))
    .sort((a, b) => {
      const am = activeMs(a.session);
      const bm = activeMs(b.session);
      if (am === bm) return 0;
      return bm > am ? 1 : -1;
    })
    .map(({ computer, session }) => ({
      machine_id: session.machine_id,
      session_id: session.session_id,
      title: sessionTitleOf(session),
      machine: sessionMachineOf(computer, session),
    }));
}

function expectedAgentChoices(targets: InboxHandoffAgent[]): AgentChoice[] {
  return targets.map(({ machine_id, session_id, title, machine }) => ({ machine_id, session_id, title, machine }));
}

function expectedConversationChoices(conversations: InboxHandoffConversation[] | undefined) {
  return (conversations ?? []).map(({ machine_id, session_id, title }) => ({ machine_id, session_id, title }));
}

beforeEach(async () => {
  await initI18n("zh-Hans");
});

describe("shared fixture manifests", () => {
  it("items.json has exactly the pinned 14 cases in order", () => {
    expect(itemCases).toHaveLength(14);
    expect(itemCases.map((c) => c.name)).toEqual([...ITEM_CASE_NAMES]);
  });

  it("suggestions.json has exactly the pinned 8 cases in order", () => {
    expect(suggestionCases).toHaveLength(8);
    expect(suggestionCases.map((c) => c.name)).toEqual([...SUGGESTION_CASE_NAMES]);
  });

  it("handoff.json has exactly the pinned 6 cases in order", () => {
    expect(handoffCases).toHaveLength(6);
    expect(handoffCases.map((c) => c.name)).toEqual([...HANDOFF_CASE_NAMES]);
  });
});

describe("items.json: Web reply and draft offers", () => {
  it.each(itemCases)("$name", (c) => {
    const item = fixtureItem(c.input, c.expected.offers);
    // Web has no pure can_reply helper; the item carries the manager's can_reply verbatim for views to read.
    expect(item.can_reply).toBe(c.expected.offers.can_reply);
    expect(canDraft(item)).toBe(c.expected.offers.can_draft);
  });

  it("N-1 fallback when can_draft is omitted: non-connector drafts, connector follows connector.can_reply", () => {
    expect(canDraft({ ...baseItem() })).toBe(true);
    expect(canDraft({ ...baseItem(), connector: { thread: "fixture-thread", can_reply: true } })).toBe(true);
    expect(canDraft({ ...baseItem(), connector: { thread: "fixture-thread", can_reply: false } })).toBe(false);
    expect(canDraft({ ...baseItem(), can_reply: false })).toBe(true);
    expect(canDraft({ ...baseItem(), connector: { thread: "fixture-thread", can_reply: false }, can_reply: true })).toBe(false);
    for (const c of itemCases) {
      const expected = c.input.channel === "connector_closed" ? false : true;
      expect(canDraft(legacyItem(c.input)), c.name).toBe(expected);
    }
  });
});

describe("suggestions.json: Web suggestion card buttons", () => {
  it.each(suggestionCases)("$name", (c) => {
    const actions = c.expected.offers.actions;
    const suggestion: InboxSuggestion = {
      version: 1,
      kind: c.input.kind,
      handback: c.input.handback,
      text: "Fixture suggestion",
      actions,
    };
    const buttons = suggestionButtons(suggestion);
    expect(buttons.edit).toBe(actions.includes("edit"));
    expect(buttons.confirm).toBe(confirmLabel(c.input));
  });

  it("covers every confirm label used by the fixture kinds and handback", () => {
    const labels = new Set(suggestionCases.map((c) => confirmLabel(c.input)));
    expect(labels).toEqual(new Set([
      t("lib-inbox-events.confirm"),
      t("lib-inbox-events.send"),
      t("lib-inbox-events.hand_off"),
      t("lib-inbox-events.start"),
      t("lib-inbox-events.got_it"),
      t("lib-inbox-events.add_todo"),
    ]));
  });

  it("legacy omitted actions keep the client rule, including the documented unknown-kind difference", () => {
    const legacyEditByCase: Record<string, boolean> = {
      reply: true,
      agent: true,
      handoff: true,
      conclusion_is_only_read: false,
      todo_edits_on_its_card: false,
      unknown_kind_is_not_edited_blind: true,
      handback_reply: true,
      handback_conclusion: true,
    };
    for (const c of suggestionCases) {
      const legacy = suggestionButtons({ version: 1, kind: c.input.kind, handback: c.input.handback, text: "Fixture suggestion" });
      expect(legacy.edit, c.name).toBe(legacyEditByCase[c.name]);
      expect(legacy.confirm, c.name).toBe(confirmLabel(c.input));
    }
    // Documented legacy difference: the fixture's unknown kind "plan" declares no edit action, while the older-hub
    // fallback defaults unknown kinds to editable. inbox-events.test.ts intentionally pins that fallback ("keeps unknown
    // kinds generic even when they carry a target"), so inbox-events.ts stays unchanged and hub-declared actions win.
    const unknown = suggestionCases.find((c) => c.name === "unknown_kind_is_not_edited_blind")!;
    expect(unknown.expected.offers.actions.includes("edit")).toBe(false);
    expect(suggestionButtons({
      version: 1,
      kind: unknown.input.kind,
      handback: unknown.input.handback,
      text: "Fixture suggestion",
      actions: unknown.expected.offers.actions,
    }).edit).toBe(false);
    expect(suggestionButtons({
      version: 1,
      kind: unknown.input.kind,
      handback: unknown.input.handback,
      text: "Fixture suggestion",
    }).edit).toBe(true);
  });
});

describe("handoff.json: Web presets, destinations and starting target", () => {
  it.each(handoffCases)("$name", async (c) => {
    await initI18n(c.input.lang);
    const expected = c.expected.handoff;
    const offers: InboxHandoffOffers = expected;

    expect(handOffPresets(offers)).toEqual(expected.presets);
    const fallbackPresets = handOffPresets(undefined);
    expect(fallbackPresets.map((p) => p.id)).toEqual(["summarize", "background", "handle"]);
    if (c.input.lang === "zh-Hans") {
      // The Web client's existing zh-Hans legacy wording differs from the manager fixture's asks; pin the client's own
      // catalog strings here and keep the manager's localized presets on the hub-declared path above.
      expect(fallbackPresets.map((p) => p.title)).toEqual(expected.presets.map((p) => p.title));
      expect(fallbackPresets.map((p) => p.ask)).toEqual([
        t("lib-inbox-page.handoff_summarize"),
        t("lib-inbox-page.handoff_research"),
        t("lib-inbox-page.handoff_handle"),
      ]);
    } else {
      expect(fallbackPresets).toEqual(expected.presets);
    }

    const own = ownAgents(c.input.computers);
    const firstAgents = expectedAgentChoices(expected.targets);
    expect(own.slice(0, 3)).toEqual(firstAgents);
    const taken = new Set(firstAgents.map(sessionTargetPath));
    const remaining = own.filter((a) => !taken.has(sessionTargetPath(a)));
    expect(remaining).toHaveLength(expected.more);
    const choices = agentChoices(offers, own);
    expect(choices.first).toEqual(firstAgents);
    expect(choices.more).toEqual(expected.more > 0 ? remaining.slice(0, 12 - firstAgents.length) : []);
    expect(agentChoices(undefined, own)).toEqual({ first: own.slice(0, 3), more: own.slice(3, 12) });

    const expectedConversations = expectedConversationChoices(expected.conversations);
    const conversations = conversationChoices(offers);
    expect(conversations).toEqual(expectedConversations);
    if (expected.conversations === undefined) {
      expect(expected.more_conversations).toBeUndefined();
      expect(offers.more_conversations ?? 0).toBe(0);
    } else {
      expect(offers.more_conversations).toBe(expected.more_conversations ?? 0);
    }
    expect(conversationChoices(undefined)).toEqual([]);
    expect(conversationChoices({ presets: expected.presets, targets: [], more: 0 })).toEqual([]);

    expect(conversationChoicesInMenu(conversations, { kind: "main" })).toEqual(conversations.slice(0, 2));
    if (conversations.length > 0) {
      const firstConversation = conversations[0];
      expect(conversationChoicesInMenu(conversations, { kind: "conversation", ...firstConversation })).toEqual(conversations.slice(0, 2));
      if (conversations.length > 2) {
        const overflow = conversations[2];
        expect(conversationChoicesInMenu(conversations, { kind: "conversation", ...overflow })).toEqual([{ kind: "conversation", ...overflow }, firstConversation]);
      }
    }

    expect(startTarget(null, firstAgents, conversations)).toEqual({ target: { kind: "main" }, resolved: null });
    expect(startTarget("new", firstAgents, conversations).target).toEqual({ kind: "new" });
    if (firstAgents.length > 0) {
      const first = firstAgents[0];
      const started = startTarget(`agent:${first.machine_id}/${first.session_id}`, firstAgents, conversations);
      expect(started.target).toEqual({ kind: "agent", ...first });
      expect(started.resolved).toEqual({ target: `agent:${first.machine_id}/${first.session_id}`, lastTime: true, gone: false });
    } else {
      const gone = startTarget("agent:missing/session", firstAgents, conversations);
      expect(gone.target).toEqual({ kind: "main" });
      expect(gone.resolved).toEqual({ target: "main", lastTime: false, gone: true });
    }
    if (conversations.length > 0) {
      const first = conversations[0];
      const started = startTarget(`conversation:${first.machine_id}/${first.session_id}`, firstAgents, conversations);
      expect(started.target).toEqual({ kind: "conversation", ...first });
      expect(started.resolved).toEqual({ target: `conversation:${first.machine_id}/${first.session_id}`, lastTime: true, gone: false });
    } else {
      const gone = startTarget("conversation:missing/session", firstAgents, conversations);
      expect(gone.target).toEqual({ kind: "main" });
      expect(gone.resolved).toEqual({ target: "main", lastTime: false, gone: true });
    }
  });

  it("N-1 fallback when handoff is omitted: client presets, own Agents and no conversations", async () => {
    await initI18n("en");
    expect(handOffPresets(undefined).map((p) => p.id)).toEqual(["summarize", "background", "handle"]);
    const c = handoffCases.find((x) => x.name === "newest_three_agents_that_take_it")!;
    const agents = ownAgents(c.input.computers);
    expect(agentChoices(undefined, agents)).toEqual({ first: agents.slice(0, 3), more: agents.slice(3, 12) });
    expect(conversationChoices(undefined)).toEqual([]);
    expect(conversationChoicesInMenu([], { kind: "main" })).toEqual([]);
    const stored = `agent:${agents[0].machine_id}/${agents[0].session_id}`;
    const started = startTarget(stored, agents, []);
    expect(started.target).toEqual({ kind: "agent", ...agents[0] });
    expect(started.resolved).toEqual({ target: stored, lastTime: true, gone: false });
    const gone = startTarget("agent:missing/session", [], []);
    expect(gone.target).toEqual({ kind: "main" });
    expect(gone.resolved).toEqual({ target: "main", lastTime: false, gone: true });
  });
});
