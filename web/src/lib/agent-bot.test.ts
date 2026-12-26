// @vitest-environment jsdom
// What a bot's row says and opens (#41197): the hub's states in the words every page uses, and the bot's own chat when
// the hub names it.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { agentRoute, agentRowOpen, botLine, botSourcesReady, isOmittedBotHome, listedBotHomeKeys, omitListedBotHomes, takeDraftAlong } from "./agent-bot";
import { personalAgentDraftKey, type AgentBot, type AgentSession, type AgentSourceStatus } from "./agents";
import type { Session } from "./types";
import { clearConversationDeletions, rememberConversationDeleted } from "./conversation-deleted";
import { storedPageDraft, storePageDraft } from "./drafts";
import { href } from "./router";

const bot = (over: Partial<AgentBot> = {}): AgentBot => ({ machineId: "studio", status: "idle", ...over });

describe("a bot's line", () => {
  afterEach(() => initI18n("zh-Hans"));

  it("is the question it asks, else the word for its state, else its newest words, else what it is for", async () => {
    await initI18n("en");
    const said = { previewText: "The nightly build is green.", bot: bot({ purpose: "Reviews pull requests" }) };
    expect(botLine({ ...said, bot: bot({ status: "needs_you", ask: "Merge the fix today?", needsYou: 1 }) })).toEqual({ state: "needs_you", text: "Merge the fix today?" });
    expect(botLine({ ...said, bot: bot({ status: "needs_you", needsYou: 2 }) })).toEqual({ state: "needs_you", text: "Needs you" });
    expect(botLine({ ...said, bot: bot({ status: "working" }) })).toEqual({ state: "working", text: "Working" });
    expect(botLine({ ...said, bot: bot({ status: "paused" }) })).toEqual({ state: "paused", text: "Paused" });
    expect(botLine({ ...said, bot: bot({ status: "unavailable" }) })).toEqual({ state: "unavailable", text: "Offline" });
    expect(botLine(said)).toEqual({ state: "idle", text: "The nightly build is green." });
    expect(botLine({ ...said, previewText: " " })).toEqual({ state: "idle", text: "Reviews pull requests" });
    expect(botLine({ bot: bot() })).toEqual({ state: "idle", text: "" });
  });

  it.each([
    ["zh-Hans", ["需要你", "进行中", "已暂停", "离线"]],
    ["ja", ["要対応", "作業中", "一時停止中", "オフライン"]],
  ] as const)("says the states in %s", async (language, words) => {
    await initI18n(language);
    expect(["needs_you", "working", "paused", "unavailable"].map((status) => botLine({ bot: bot({ status }) }).text)).toEqual(words);
  });

  it("works nothing out itself: a waiting count or a question changes no other state, and a state from a newer hub reads as at rest", async () => {
    await initI18n("en");
    expect(botLine({ bot: bot({ status: "working", needsYou: 3, ask: "Which branch?" }) })).toEqual({ state: "working", text: "Working" });
    expect(botLine({ previewText: "Done.", bot: bot({ status: "dreaming" }) })).toEqual({ state: "idle", text: "Done." });
  });
});

describe("the page a personal Agent's row opens", () => {
  it("is the bot's own chat on its computer, under its real address", () => {
    const to = agentRoute({ id: "bot_orca-1:endpoint", bot: bot({ sessionId: "6f1c/a b" }) });
    expect(to).toEqual({ name: "session", mid: "studio", sid: "6f1c/a b" });
    expect(href(to)).toBe("/s/studio/6f1c%2Fa%20b");
  });

  it("is its conversation page while no list has that chat, and for every other row", () => {
    for (const row of [{ id: "bot_orca-1:endpoint", bot: bot() }, { id: "bot_orca-1:endpoint", bot: bot({ machineId: "", sessionId: "6f1c" }) }, { id: "lark:a" }]) {
      expect(agentRoute(row)).toEqual({ name: "agents", id: row.id });
    }
  });

  it("lights the row for either address, and no row for a session of the same id on another computer", () => {
    const row = { id: "bot_orca-1:endpoint", bot: bot({ sessionId: "6f1c" }) };
    expect(agentRowOpen(row, "s:studio/6f1c")).toBe(true);
    expect(agentRowOpen(row, "a:bot_orca-1:endpoint")).toBe(true);
    expect(agentRowOpen(row, "s:laptop/6f1c")).toBe(false);
    expect(agentRowOpen({ id: "lark:a" }, "s:studio/6f1c")).toBe(false);
    expect(agentRowOpen({ id: "lark:a" }, "a:lark:a")).toBe(true);
  });
});

describe("words left on the conversation page", () => {
  const id = "bot_orca-1:endpoint";
  const chat = { name: "session", mid: "studio", sid: "6f1c" } as const;
  beforeEach(() => localStorage.clear());

  it("go along to the chat, once", () => {
    storePageDraft(personalAgentDraftKey(id), "Also check the changelog");
    takeDraftAlong(id, chat);
    expect(storedPageDraft("studio/6f1c")).toBe("Also check the changelog");
    expect(storedPageDraft(personalAgentDraftKey(id))).toBe("");
    takeDraftAlong(id, chat);
    expect(storedPageDraft("studio/6f1c")).toBe("Also check the changelog");
  });

  it("stay under what waits in the chat's own box, and where they are for a page that stays", () => {
    storePageDraft(personalAgentDraftKey(id), "Also check the changelog");
    takeDraftAlong(id, { name: "agents", id });
    expect(storedPageDraft(personalAgentDraftKey(id))).toBe("Also check the changelog");
    storePageDraft("studio/6f1c", "Ship it");
    takeDraftAlong(id, chat);
    expect(storedPageDraft("studio/6f1c")).toMatch(/^Ship it\n+Also check the changelog$/);
  });

  it("are not lost to a chat deleted here", () => {
    rememberConversationDeleted("studio", "6f1c");
    storePageDraft(personalAgentDraftKey(id), "Also check the changelog");
    takeDraftAlong(id, chat);
    expect(storedPageDraft(personalAgentDraftKey(id))).toBe("Also check the changelog");
    takeDraftAlong(id, { ...chat, sid: "7a20" });
    expect(storedPageDraft("studio/7a20")).toBe("Also check the changelog");
    clearConversationDeletions();
  });
});

describe("bot Home Chat omission rule (#42034)", () => {
  const readySource: AgentSourceStatus = {
    source: "bot_orca-1",
    enabled: true,
    accounts: [{ accountId: "orca-1", provider: "bot" }],
  };
  const botRow = (id: string, machineId: string, sessionId?: string): Pick<AgentSession, "id" | "bot"> => ({
    id,
    bot: { machineId, ...(sessionId ? { sessionId } : {}), status: "idle" },
  });
  const sess = (mid: string, sid: string, over: Partial<Session> = {}): Session => ({
    machine_id: mid,
    session_id: sid,
    title: sid,
    cwd: `/home/example/${sid}`,
    status: "idle",
    state: "idle",
    ...over,
  });

  it("requires enabled, configured sources with accounts", () => {
    expect(botSourcesReady(null)).toBe(false);
    expect(botSourcesReady([])).toBe(false);
    expect(botSourcesReady([{ ...readySource, enabled: false }])).toBe(false);
    expect(botSourcesReady([{ ...readySource, setup: "disabled" }])).toBe(false);
    expect(botSourcesReady([{ ...readySource, setup: "missing" }])).toBe(false);
    expect(botSourcesReady([{ ...readySource, setup: "no_accounts" }])).toBe(false);
    expect(botSourcesReady([{ ...readySource, accounts: [] }])).toBe(false);
    expect(botSourcesReady([readySource])).toBe(true);
    expect(botSourcesReady([{ source: "bot_orca-1", enabled: true }])).toBe(true);
  });

  it("lists no keys until loaded, when hidden in the layout, when sources are unready, or when rows are going/empty", () => {
    const rows = [botRow("b1", "studio", "chat-1")];
    expect(listedBotHomeKeys({ layoutShown: false, loaded: true, sources: [readySource], rows }).size).toBe(0);
    expect(listedBotHomeKeys({ layoutShown: true, loaded: false, sources: [readySource], rows }).size).toBe(0);
    expect(listedBotHomeKeys({ layoutShown: true, loaded: true, sources: [], rows }).size).toBe(0);
    expect(listedBotHomeKeys({ layoutShown: true, loaded: true, sources: [readySource], rows: [] }).size).toBe(0);
    expect(listedBotHomeKeys({ layoutShown: true, loaded: true, sources: [readySource], rows, going: new Set(["b1"]) }).size).toBe(0);
    expect(listedBotHomeKeys({ layoutShown: true, loaded: true, sources: [readySource], rows: [botRow("b1", "studio")] }).size).toBe(0);
  });

  it("omits only bot.home sessions matching an exact (machineId, sessionId) row in Bots, and preserves array identity otherwise", () => {
    const keys = listedBotHomeKeys({
      layoutShown: true,
      loaded: true,
      sources: [readySource],
      rows: [botRow("b1", "studio", "chat-1"), botRow("b2", "studio", "chat-2")],
      going: new Set(["b2"]),
    });
    const homeListed = sess("studio", "chat-1", { bot: { id: "bot_1", name: "Renamed bot", home: true } });
    const homeGoing = sess("studio", "chat-2", { bot: { id: "bot_2", name: "Going bot", home: true } });
    const homeOtherMachine = sess("laptop", "chat-1", { bot: { id: "bot_1", name: "Other pc", home: true } });
    const homeNewChat = sess("studio", "chat-new", { bot: { id: "bot_1", name: "New home", home: true } });
    const nonHomeBot = sess("studio", "chat-1", { bot: { id: "bot_1", name: "Side bot", home: false } });
    const olderServer = sess("studio", "chat-1");
    const plain = sess("studio", "work-1");

    expect(isOmittedBotHome(homeListed, keys)).toBe(true);
    expect(isOmittedBotHome(homeGoing, keys)).toBe(false);
    expect(isOmittedBotHome(homeOtherMachine, keys)).toBe(false);
    expect(isOmittedBotHome(homeNewChat, keys)).toBe(false);
    expect(isOmittedBotHome(nonHomeBot, keys)).toBe(false);
    expect(isOmittedBotHome(olderServer, keys)).toBe(false);
    expect(isOmittedBotHome(plain, keys)).toBe(false);

    const mixed = [homeListed, homeGoing, homeOtherMachine, homeNewChat, nonHomeBot, olderServer, plain];
    expect(omitListedBotHomes(mixed, keys)).toEqual([homeGoing, homeOtherMachine, homeNewChat, nonHomeBot, olderServer, plain]);

    const untouched = [olderServer, plain];
    expect(omitListedBotHomes(untouched, keys)).toBe(untouched);
    expect(omitListedBotHomes(mixed, new Set())).toBe(mixed);
  });

  it("property: every bot Home Chat appears in exactly one place (Bots or Agents) across random visibility states", () => {
    let seed = 0x42034;
    const next = () => {
      seed = (seed * 1664525 + 1013904223) >>> 0;
      return seed / 0x100000000;
    };
    const machines = ["studio", "macbook", "attic"];
    for (let trial = 0; trial < 80; trial++) {
      const layoutShown = next() > 0.25;
      const loaded = next() > 0.2;
      const sourcesOk = next() > 0.2;
      const sessions: Session[] = [];
      const rows: Pick<AgentSession, "id" | "bot">[] = [];
      const going = new Set<string>();
      const count = 1 + Math.floor(next() * 12);
      for (let i = 0; i < count; i++) {
        const mid = machines[Math.floor(next() * machines.length)]!;
        const sid = `s-${trial}-${i}`;
        const kind = Math.floor(next() * 3); // 0 plain, 1 bot non-home, 2 bot home
        const s = sess(mid, sid, kind === 0 ? {} : { bot: { id: `bot_${i}`, name: `Bot ${i}`, home: kind === 2 } });
        sessions.push(s);
        if (kind === 2 && next() > 0.35) {
          const id = `bot_${i}:endpoint`;
          rows.push(botRow(id, mid, next() > 0.15 ? sid : `${sid}-other`));
          if (next() < 0.2) going.add(id);
        }
      }
      const keys = listedBotHomeKeys({
        layoutShown,
        loaded,
        sources: sourcesOk ? [readySource] : [],
        rows,
        going,
      });
      const shownInBots = layoutShown && loaded && sourcesOk
        ? new Set(rows.filter((r) => !going.has(r.id) && r.bot?.machineId && r.bot?.sessionId).map((r) => `${r.bot!.machineId}/${r.bot!.sessionId}`))
        : new Set<string>();
      const kept = omitListedBotHomes(sessions, keys);
      const keptKeys = new Set(kept.map((s) => `${s.machine_id}/${s.session_id}`));
      for (const s of sessions) {
        const pair = `${s.machine_id}/${s.session_id}`;
        if (s.bot?.home) {
          // Never in both places, never dropped from both places.
          expect(keptKeys.has(pair)).toBe(!shownInBots.has(pair));
        } else {
          // Non-home and plain sessions always remain in Agents.
          expect(keptKeys.has(pair)).toBe(true);
        }
      }
    }
  });
});
