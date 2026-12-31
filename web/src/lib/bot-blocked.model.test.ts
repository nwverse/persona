// @vitest-environment jsdom
// The states of a bot kept to Orca and of its chats (docs/web/web.md "Bots kept to Orca"), against a plain model of what the hub
// has told: random orders of a block and its end, rows, chats, cards, refusals, old copies and reloads, with the bot of the same
// id on another computer. Each bot has a question that waits in its side chat, and what that asks is shown to nobody meanwhile. A failure prints its seed and the shortest order that shows it.
import { afterAll, beforeEach, expect, it, vi } from "vitest";
import { minimizeCounterexample, runMbt, type MbtModel } from "../test/mbt-engine";
import type { AgentSession } from "./agents";
import { setToken } from "./api";
import { resetBotBlockedForTests } from "./bot-blocked";
import { again, botNews, shut } from "./bot-shut";
import { changeInteraction, interactionByID } from "./store";
import type { Interaction, Session } from "./types";

const hub = vi.hoisted(() => ({ read: () => {} }));
vi.mock("./store", async (original) => ({ ...(await original<object>()), refresh: () => hub.read() }));

// the same bot id twice: the one on m1 was found, the one on m2 registered by hand, so its row says nothing of it when open
const MIDS = ["m1", "m2"] as const, CHATS = ["home", "side"] as const;
type Mid = (typeof MIDS)[number];
type Does = "card again" | "rule" | "row" | "row without an id" | "row read late" | "chats" | "card" | "refusal" | "reload";
interface Action { does: Does; mid: Mid }
/** What a page may go by, for one computer. `of`: this page has seen whose chat it is. `by`: that was known of the shut one. */
interface Chat { shut: boolean; waits: boolean; listed: boolean; of: boolean; by: boolean }
/** `words`: the page has what the question asks. `guess`: something else than the hub's own copy of it took them away. */
interface Told { ruled: boolean; blocked: boolean; row: boolean; words: boolean; guess: boolean; chats: Record<string, Chat> }
type State = Record<Mid, Told>;
type Seen = { shut: string[]; again: string[]; words: string[] };

const ROW = { m1: "bot_found:endpoint", m2: "bot_hand:endpoint" };
const row = (mid: Mid, blocked: boolean, id = true) => ({
  id: ROW[mid], title: "Helper",
  ...((blocked || mid === "m1") && { bot: { machineId: mid, status: "idle", ...(id && { botId: "b1" }), ...(blocked ? { blocked } : { sessionId: "home" }) } }),
}) as AgentSession;
const chat = (mid: Mid, sid: string) => ({ machine_id: mid, session_id: sid, bot: { id: "b1", name: "Helper" } }) as Session;
const each = (told: Told, change: (sid: string, c: Chat) => Partial<Chat>): Told => ({ ...told, chats: Object.fromEntries(Object.entries(told.chats).map(([sid, c]) => [sid, { ...c, ...change(sid, c) }])) });
const OPEN = { shut: false, waits: false, listed: false, by: false }, SHUT = { shut: true, waits: false, listed: false };
/** A hub that has the rule lists no chat of the bot and refuses it; one that does not refuses nothing. */
const can = (told: Told, does: Does) => (["card", "refusal", "row without an id"].includes(does) ? told.ruled : !["chats", "card again"].includes(does) || !told.ruled);

/** The rules, as the document has them. */
function rules(state: State, action: Action): State {
  const next = { ...states(state, action) };
  if (action.does === "rule" || !can(state[action.mid], action.does)) return next;
  // what was taken away without the hub's word on the question is read once nothing says any more that it is blocked
  let read = false;
  for (const mid of MIDS) {
    const told = next[mid];
    if (!told.guess || (!told.words && (told.blocked || told.chats.side!.shut))) continue;
    read ||= !told.words;
    next[mid] = { ...told, guess: false };
  }
  if (read) for (const mid of MIDS) next[mid] = { ...next[mid], words: !next[mid].ruled }; // all that wait
  return next;
}
function states(state: State, { does, mid }: Action): State {
  const was = state[mid], now = (told: Told): State => ({ ...state, [mid]: told });
  if (!can(was, does)) return state;
  switch (does) {
    case "rule": return now({ ...was, ruled: !was.ruled });
    case "row without an id": return now({ ...was, row: true }); // whose it is, nobody knows
    case "row read late": return state;
    case "row":
      if (was.ruled) return now({ ...each(was, (_, c) => ({ waits: false, ...(!was.blocked && c.of && { ...SHUT, by: true }) })), blocked: true, row: true, words: false, guess: was.guess || was.words });
      return now({ ...each(was, (sid, c) => (mid === "m1" && sid === "home" ? { ...OPEN, of: true } : !was.blocked || !c.shut || !c.by ? {} : c.listed ? OPEN : { waits: true })), blocked: false, row: false });
    case "chats": return now(each(was, () => (was.blocked ? { ...SHUT, listed: true, of: true, by: true } : { ...OPEN, of: true })));
    case "card": return now({ ...each(was, (sid) => (sid === "side" ? { ...SHUT, by: true } : {})), words: false });
    case "card again": return now({ ...was, words: true });
    case "refusal": return now(each(was, (sid, c) => (sid === "home" ? { ...SHUT, by: c.by || c.of } : {})));
    case "reload": return Object.fromEntries(MIDS.map((m) => [m, { ...each(state[m], () => ({ listed: false, of: false })), words: !state[m].ruled, guess: false }])) as unknown as State;
  }
}

const rows = new Map<Mid, AgentSession>(); // the copy a list still holds
const card = (mid: Mid, blocked: boolean) => ({ id: `i-${mid}`, machine_id: mid, session_id: "side", kind: "question", session_title: "Login page", questions: [{ question: "Roll back?", options: [] }], bot: { id: "b1", name: "Helper", ...(blocked && { blocked }) } }) as unknown as Interaction;
/** An older hub: it says that the bot is blocked, and what the question asks all the same. */
const push = (mid: Mid, blocked: boolean) => { botNews({ cards: [card(mid, blocked)] }); changeInteraction(`i-${mid}`, card(mid, blocked)); };
let truth: Record<Mid, boolean> = { m1: false, m2: false };
function tell({ does, mid }: Action, told: Told) {
  const { ruled } = told;
  if (!can(told, does)) return;
  if (does === "row" || does === "row without an id") {
    rows.set(mid, row(mid, ruled, does === "row"));
    botNews({ rows: [rows.get(mid)!] });
  } else if (does === "row read late") botNews({ rows: rows.has(mid) ? [rows.get(mid)!] : [] });
  else if (does === "chats") botNews({ chats: CHATS.map((sid) => chat(mid, sid)) });
  else if (does === "card" || does === "card again") push(mid, ruled);
  else if (does === "refusal") botNews({ refused: `/sessions/${mid}/home/items` });
  else if (does === "reload") { rows.clear(); resetBotBlockedForTests(); hub.read(); }
}
const page = (): Seen => ({ shut: [...shut.keys()].sort(), again: [...again].sort(), words: MIDS.filter((mid) => JSON.stringify(interactionByID(`i-${mid}`)).match(/Roll back|Login page/)) });
const expected = (state: State): Seen => ({
  shut: MIDS.flatMap((mid) => [...(state[mid].row ? [ROW[mid]] : []), ...CHATS.filter((sid) => state[mid].chats[sid]!.shut).map((sid) => `${mid}/${sid}`)]).sort(),
  again: MIDS.flatMap((mid) => CHATS.filter((sid) => state[mid].chats[sid]!.waits).map((sid) => `${mid}/${sid}`)).sort(),
  words: MIDS.filter((mid) => state[mid].words),
});

const hits: Record<string, number> = {};
const model: MbtModel<State, Action, Seen> = {
  name: "bot kept to Orca",
  initial: () => {
    localStorage.clear();
    rows.clear();
    resetBotBlockedForTests();
    truth = { m1: false, m2: false };
    hub.read = () => { for (const mid of MIDS) changeInteraction(`i-${mid}`, card(mid, truth[mid])); };
    hub.read();
    const told = (): Told => ({ ruled: false, blocked: false, row: false, words: true, guess: false, chats: Object.fromEntries(CHATS.map((sid) => [sid, { ...OPEN, of: false }])) });
    return { m1: told(), m2: told() };
  },
  actions: (state) => MIDS.flatMap((mid) => (["rule", "row", "row", "row read late", "reload", "chats", "chats", "card", "card again", "refusal", "row without an id"] as const).filter((does) => can(state[mid], does)).map((does) => ({ does, mid }))),
  step: (state, action) => {
    if (action.does === "rule") truth = { ...truth, [action.mid]: !truth[action.mid] };
    tell(action, state[action.mid]);
    return { state: rules(state, action), observed: page() };
  },
  reference: (state, action) => expected(rules(state, action)),
  invariants: ({ stateBefore, stateAfter, action: { does, mid }, observed, expected: want, trace }) => {
    const before = trace.at(-2)?.observed ?? { shut: [], again: [], words: [...MIDS] }, wrong: string[] = [];
    const opened = before.shut.filter((k) => !observed.shut.includes(k)), closed = observed.shut.filter((k) => !before.shut.includes(k)), ours = (k: string) => k === ROW[mid] || k.startsWith(`${mid}/`);
    for (const [name, on] of [["opened", opened.length], ["closed", closed.length], ["waits", observed.again.length], ["by hand", mid === "m2" && opened.includes(ROW.m2)], ["words gone", before.words.length > observed.words.length], ["words back by a read", does !== "card again" && does !== "reload" && before.words.length < observed.words.length], ["ends unseen", does === "row" && !stateBefore[mid].ruled && before.again.length < observed.again.length]] as const) if (on) hits[name] = (hits[name] ?? 0) + 1;
    if (JSON.stringify(observed) !== JSON.stringify(want)) wrong.push(`page has ${JSON.stringify(observed)}, the rules say ${JSON.stringify(want)}`);
    if (stateBefore[mid].ruled && ["row", "card"].includes(does) && observed.words.includes(mid)) wrong.push("what the question asks is shown though the page was told");
    if (![...opened, ...closed].every(ours)) wrong.push("the bot of the same id on the other computer changed");
    if (opened.length && (stateBefore[mid].ruled || !["row", "chats"].includes(does))) wrong.push("opened without a word that it is open");
    if (closed.length && (!stateBefore[mid].ruled && !stateBefore[mid].blocked)) wrong.push("closed without a word that it is blocked");
    if (!observed.again.every((k) => observed.shut.includes(k) && !stateAfter[k.split("/")[0] as Mid].blocked)) wrong.push("waits for a chat that is open, or of a bot that is blocked");
    return wrong;
  },
};

beforeEach(() => setToken("t1"));
afterAll(() => localStorage.clear());

it("goes by what the hub said last, in any order", () => {
  for (let seed = 1; seed <= 1200; seed++) {
    const result = runMbt(model, seed, { steps: 40 });
    if (!result.ok) {
      const least = minimizeCounterexample(model, result.steps.map((s) => s.action));
      expect.fail(`seed ${seed}: ${result.violation?.message}\n${least.minimized.map((a) => `${a.does} ${a.mid}`).join(", ")}`);
    }
    // whatever came before: once the rule is gone, the row and then the chats open everything
    const last = result.steps.at(-1)!.stateAfter;
    truth = { m1: false, m2: false };
    for (const mid of MIDS) {
      tell({ does: "row", mid }, { ...last[mid], ruled: false });
      for (const sid of CHATS) if (last[mid].blocked && last[mid].chats[sid]!.by && shut.has(`${mid}/${sid}`)) expect(again.has(`${mid}/${sid}`), `seed ${seed}: ${mid}/${sid} is closed and nobody asks for it`).toBe(true);
      tell({ does: "chats", mid }, { ...last[mid], ruled: false });
      if (last[mid].guess && !last[mid].words) expect(page().words, `seed ${seed}: nobody reads the question of ${mid}`).toContain(mid);
      tell({ does: "card again", mid }, { ...last[mid], ruled: false });
    }
    expect(page(), `seed ${seed}`).toEqual({ shut: [], again: [], words: ["m1", "m2"] });
  }
  for (const [name, least] of Object.entries({ opened: 1000, closed: 1000, waits: 1000, "by hand": 200, "ends unseen": 200, "words gone": 1000, "words back by a read": 25 })) expect(hits[name] ?? 0, name).toBeGreaterThan(least);
});
