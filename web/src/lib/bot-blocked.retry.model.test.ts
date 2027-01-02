// @vitest-environment jsdom
// "Try again" of a bot's row (docs/web/web.md "Bots kept to Orca", #52035) against a plain model, in random orders of blocks, their
// silent ends, tries, reloads and answers that are late or come the wrong way round. An answer counts unless something newer was said of that bot
// after it was asked for, two tries share one read while it counts, and the bot of the same id on the other computer has no part in it.
// A failure prints its seed and the shortest order that shows it.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { runMbtAsync, runSequenceAsync, type AsyncMbtModel } from "../test/mbt-engine";
import type { AgentSession } from "./agents";
import { setToken } from "./api";
import { checkChat, checkRow, resetBotBlockedForTests } from "./bot-blocked";
import { again, botNews, bots, shut } from "./bot-shut";

const MIDS = ["m1", "m2"] as const;
type Mid = (typeof MIDS)[number];
const BLOCKS = ["its row", "a twin's row", "a refusal"] as const;
const DOES = [...BLOCKS, "the end", "an open row", "a new page", "try", "try", "try", "first answer", "first answer", "last answer"] as const;
interface Action { does: (typeof DOES)[number]; mid: Mid }
/** `marked`: the hub's word now. `kept`: what the page must show. `reads`: those that are out, with what the hub had and whether they count. */
interface Bot { marked: boolean; kept: boolean; sent: number; reads: { marked: boolean; counts: boolean }[] }
type State = Record<Mid, Bot>;
type Seen = Record<Mid, { kept: boolean; sent: number }>;

const ID = { m1: "bot_one:endpoint", m2: "bot_two:endpoint" };
const row = (mid: Mid, blocked: boolean, id = ID[mid]) => ({ id, title: "Helper", bot: { machineId: mid, botId: "b1", status: "idle", ...(blocked && { blocked }) } }) as AgentSession;
const settle = async () => { for (let i = 0; i < 3; i++) await new Promise((r) => setImmediate(r)); };
const START: Bot = { marked: true, kept: true, sent: 0, reads: [] };

let out: { mid: Mid; answer: (blocked: boolean) => void }[], sent: Record<Mid, number>;
const hits: Record<string, number> = {};
const count = (name: string, on: unknown) => { if (on) hits[name] = (hits[name] ?? 0) + 1; };
const voidAll = (bot: Bot): Bot => ({ ...bot, reads: bot.reads.map((read) => ({ ...read, counts: false })) });

function next(state: State, { does, mid }: Action): State {
  const bot = state[mid], set = (to: Bot) => ({ ...state, [mid]: to });
  if (does === "the end") return set({ ...bot, marked: false });
  if (does === "an open row") return set({ ...voidAll(bot), marked: false, kept: false });
  if (does === "a new page") return { m1: voidAll(state.m1), m2: voidAll(state.m2) };
  if (does === "try") return bot.reads.some((read) => read.counts) ? state : set({ ...bot, sent: bot.sent + 1, reads: [...bot.reads, { marked: bot.marked, counts: true }] });
  if (does === "first answer" || does === "last answer") {
    const at = does === "first answer" ? 0 : bot.reads.length - 1, read = bot.reads[at];
    count("an answer that is void", !read.counts && !read.marked && bot.kept);
    count("an answer that opens", read.counts && !read.marked && bot.kept);
    return set({ ...bot, kept: read.counts ? read.marked : bot.kept, reads: bot.reads.filter((_, i) => i !== at) });
  }
  count("a block while a read is out", bot.reads.some((read) => read.counts));
  return set({ ...voidAll(bot), marked: true, kept: true });
}
async function tell({ does, mid }: Action, state: State) {
  if (does === "its row") botNews({ rows: [row(mid, true)] });
  else if (does === "a twin's row") botNews({ rows: [row(mid, true, `bot_twin_${mid}:endpoint`)] });
  else if (does === "a refusal") botNews({ refused: `/agents/sessions/${encodeURIComponent(ID[mid])}/messages` });
  else if (does === "an open row") botNews({ rows: [row(mid, false)] });
  else if (does === "a new page") {
    resetBotBlockedForTests();
    botNews({ rows: MIDS.map((m) => row(m, state[m].kept)) }); // its list
  }
  else if (does === "try") void checkRow(ID[mid]);
  else if (does !== "the end") {
    const mine = out.filter((read) => read.mid === mid), at = does === "first answer" ? 0 : mine.length - 1;
    out = out.filter((read) => read !== mine[at]);
    mine[at].answer(state[mid].reads[at].marked);
  }
  await settle();
}
const seen = (state: State): Seen => Object.fromEntries(MIDS.map((mid) => [mid, { kept: state[mid].kept, sent: state[mid].sent }])) as Seen;
const model: AsyncMbtModel<State, Action, Seen> = {
  name: "Try again of a bot kept to Orca",
  initial: async () => {
    localStorage.clear();
    resetBotBlockedForTests();
    [out, sent] = [[], { m1: 0, m2: 0 }];
    botNews({ rows: MIDS.map((mid) => row(mid, true)) });
    return { m1: START, m2: START };
  },
  actions: (state) => MIDS.flatMap((mid) => DOES.map((does) => ({ does, mid }))).filter(({ does, mid }) => !does.endsWith("answer") || state[mid].reads.length > 0),
  step: async (state, action) => {
    await tell(action, state);
    return { state: next(state, action), observed: Object.fromEntries(MIDS.map((mid) => [mid, { kept: shut.has(ID[mid]) || bots.has(`${mid}/b1`), sent: sent[mid] }])) as Seen };
  },
  invariants: ({ stateAfter, observed }) => (JSON.stringify(observed) === JSON.stringify(seen(stateAfter)) ? [] : [`the page has ${JSON.stringify(observed)}, not ${JSON.stringify(seen(stateAfter))}`]),
};

beforeEach(() => {
  setToken("t1");
  // an answer comes here also where the page has let go of the read: it can be past the network by then
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const id = decodeURIComponent(new URL(url, "http://hub").pathname.split("/agents/sessions/")[1]), mid = id === ID.m1 ? "m1" : "m2";
    sent[mid]++;
    return new Promise<Response>((yes) => { out.push({ mid, answer: (blocked) => yes(Response.json({ session: row(mid, blocked) })) }); });
  }));
});
afterEach(() => { resetBotBlockedForTests(); vi.unstubAllGlobals(); });

it("goes by the answer that was asked for last, and by none from before a newer word on that bot", async () => {
  for (let seed = 1; seed <= 300; seed++) {
    const run = await runMbtAsync(model, seed, { steps: 30 });
    if (run.ok) continue;
    let least = run.steps.map((s) => s.action);
    for (let i = 0; i < least.length;) {
      const without = least.filter((_, at) => at !== i);
      // an order that lost the try of an answer is none
      const bad = await runSequenceAsync(model, without).then((r) => !r.ok, () => false);
      if (bad) least = without; else i++;
    }
    expect.fail(`seed ${seed}: ${run.violation?.message}\n${least.map((a) => `${a.does} ${a.mid}`).join(", ")}`);
  }
  for (const [name, least] of Object.entries({ "an answer that is void": 100, "an answer that opens": 50, "a block while a read is out": 200 })) expect(hits[name] ?? 0, name).toBeGreaterThan(least);
}, 60_000);

// The same where only the answer says whose the row or the chat is: each try is of a new one that a refusal closed, the chats wait as after a
// reload, and another row of the bot tells of its blocks and their ends. An open answer is late once the bot was blocked after it was asked
// for, one that says blocked once the bot was opened after that and still is.
it("goes by no answer that is older than the last word on the bot which it is the first to name", async () => {
  interface Late { chat: boolean; id: string; marked: boolean; blocked: boolean; opened: boolean; told: Promise<boolean>; answer: () => void }
  const key = "m1/b1", seen: Record<string, number> = {};
  for (let seed = 1; seed <= 300; seed++) {
    let n = seed, kept = false, marked = false, made = 0, reads: Late[] = [], answer = (_: Response) => {};
    const pick = (of: number) => (n = (n * 48271) % 2147483647) % of;
    const block = () => { kept = true; for (const read of reads) read.blocked = true; };
    const open = () => { if (kept) for (const read of reads) read.opened = true; kept = false; };
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((yes) => { answer = yes; })));
    localStorage.clear();
    setToken(`t${seed}`);
    resetBotBlockedForTests();
    const order: string[] = [];
    for (let i = 0; i < 30; i++) {
      const does = pick(8);
      if (does < 2) {
        marked = does === 0;
        order.push(marked ? "block" : "open");
        botNews({ rows: [row("m1", marked, "bot_twin:endpoint")] });
        if (marked) block(); else open();
      } else if (does === 2) {
        marked = !marked; // and nobody is told
        order.push(`the hub has it ${marked ? "blocked" : "open"}`);
      } else if (does < 5) {
        const chat = does === 3, id = `${chat ? "chat" : "row"}_${++made}`;
        order.push(`try ${id}`);
        botNews({ refused: chat ? `/sessions/m1/${id}/items` : `/agents/sessions/${id}/messages` });
        if (chat) again.add(`m1/${id}`);
        const told = chat ? checkChat("m1", id) : checkRow(id), bot = { id: "b1", name: "Helper", ...(marked && { blocked: true }) }, now = marked;
        await settle(); // it is sent by then
        const yes = answer;
        const body = chat ? { sessions: [{ machine_id: "m1", session_id: id, title: "Login page", cwd: "/w", bot }], total: 1, remove: [], has_more: false, revision: "s1" } : { session: row("m1", now, id) };
        reads.push({ chat, id, marked: now, blocked: false, opened: false, told, answer: () => yes(Response.json(body)) });
      } else if (reads.length) {
        const [read] = reads.splice(pick(reads.length), 1), { chat, id } = read, what = chat ? `m1/${id}` : id, late = read.marked ? read.opened && !kept : read.blocked;
        order.push(`${read.marked ? "blocked" : "open"} answer for ${id}`);
        const name = `${late ? "late" : "good"} ${read.marked ? "blocked" : "open"} ${chat ? "chat" : "row"}`;
        seen[name] = (seen[name] ?? 0) + 1;
        read.answer();
        const counted = await read.told;
        if (!late && !chat) { if (read.marked) block(); else open(); }
        const on = `seed ${seed}, ${name}: ${order.join(", ")}`;
        // a late answer still says whose the chat is: it is closed with its bot where that is blocked
        expect(counted, on).toBe(!late || (chat && kept));
        expect([shut.get(what), again.has(what)], on).toEqual(late && !(chat && kept) ? ["!", chat] : late || read.marked ? [chat ? `!${key}` : key, false] : [chat && kept ? key : undefined, false]);
      }
      expect(bots.has(key), `seed ${seed}: ${order.join(", ")}`).toBe(kept);
    }
  }
  for (const name of ["late", "good"].flatMap((a) => ["blocked", "open"].flatMap((b) => ["chat", "row"].map((c) => `${a} ${b} ${c}`)))) expect(seen[name] ?? 0, name).toBeGreaterThan(50);
}, 60_000);
