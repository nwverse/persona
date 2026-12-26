import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_SESSION, expect, test } from "./fixtures/mock-hub";

// What became of a turn's cards is the hub's to say. The page only sees rows come and go: the newest page takes the place
// of the saved rows when a chat is opened again, and that is no rewind.

const SID = "direction-1", SESSION = { ...MAIN_SESSION, session_id: SID, title: "Trip" };
const at = (turn: number, second = 0) => new Date(Date.parse(AT) + turn * 60_000 + second * 1000).toISOString();
type Card = { id: string; conversation: string; at: string; kind: string; body: Record<string, unknown>; ref?: string; after_item_id?: string; turn_id?: string; causal_seq: number; causal_epoch: number };

/** A hub that counts its cards and keeps a fence at a clear, for a direction chat of `turns` turns. */
function hub(turns: number) {
  const state = { items: [] as Item[], cards: [] as Card[], history: "h1", epoch: 1, counter: 0, feedReads: [] as string[], posted: "", send: (_: Record<string, unknown>) => {},
    floor: undefined as { seq: number; at: string; counter: number } | undefined };
  const row = (turn: number, mine: boolean, extra: object = {}) => ({ id: `${mine ? "u" : "a"}${turn}#0`, seq: (state.items.at(-1)?.seq ?? 0) + 1, ts: at(turn, mine ? 0 : 40), role: mine ? "user" : "assistant", kind: "text",
    text: mine ? `Question ${turn}.` : `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(3)}`, ...extra } as Item);
  const card = (turn: number, kind: "task" | "notice"): Card => ({ id: `${kind}-${turn}`, conversation: SID, at: at(turn, kind === "task" ? 10 : 20), kind, causal_seq: ++state.counter, causal_epoch: state.epoch,
    ...(kind === "task" ? { ref: `todo_${turn}`, body: { title: `Task ${turn}!` } } : { body: { text: `Notice ${turn}!`, owner_item_id: `u${turn}#0` }, after_item_id: `u${turn}#0`, turn_id: `u${turn}#0` }) });
  const go = (turn: number) => { state.items.push(row(turn, true), row(turn, false)); state.cards.push(card(turn, "task"), card(turn, "notice")); };
  for (let turn = 1; turn <= turns; turn++) go(turn);
  const base = { machine_id: MACHINE.id, session_id: SID };
  const floors = () => (state.floor ? { clear_floor_at: state.floor.at, clear_floor_seq: state.floor.seq } : {});
  const api = ({ path, method, body, search }: { path: string; method: string; body: unknown; search: string }) => {
    const query = new URLSearchParams(search);
    if (path === "/assistant") return { body: { machine_id: MACHINE.id, main: MAIN_SESSION.session_id, leaders: [SID], conversations: [MAIN_SESSION, SESSION], tasks: [], memory: [] } };
    if (path === "/managers") return { body: { managers: [{ id: "m1", name: "Persona", online: true, feed_tail: true }], default: "m1" } };
    if (path === "/sessions") return { body: { sessions: [MAIN_SESSION, { ...SESSION, ...(state.floor ? { clear_floor_seq: state.floor.seq } : {}) }] } };
    if (path === `/sessions/${MACHINE.id}/${SID}`) return { body: { session: SESSION } };
    if (path.endsWith("/segments")) return { body: { enabled: true, epoch: state.epoch, direction_clear: true, switch: null } };
    if (path.endsWith("/clear") && method === "POST") {
      const last = state.items.at(-1)!;
      state.floor = { seq: last.seq, at: new Date(Date.parse(last.ts!) + 5000).toISOString(), counter: state.counter };
      state.epoch++; state.history = "h-cleared";
      return { body: { operation_id: (body as { operation_id: string }).operation_id, phase: "accepted", epoch: state.epoch, history: state.history, ...floors() } };
    }
    if (path.endsWith("/feed")) {
      if (!path.includes(SID)) return undefined;
      state.feedReads.push(search);
      const since = query.get("since"), { floor } = state, whole = query.has("tail");
      return { body: { items: state.cards.filter((one) => (!floor || one.causal_seq > floor.counter) && (!since || one.at > since)), plans: {}, task_cards: [], watermark: state.cards.at(-1)?.at ?? AT, ...(whole ? {} : { next_cursor: "" }), ...floors() } };
    }
    if (path.endsWith("/messages") && method === "POST") { state.posted = (body as { client_msg_id: string }).client_msg_id; return { body: { ok: true, delivered: "delivered" } }; }
    if (path !== `/sessions/${MACHINE.id}/${SID}/items`) return undefined;
    if (query.get("user_inputs")) return { body: { total: 0, inputs: [], history: state.history } };
    const after = query.get("after_seq"), low = state.floor?.seq ?? 0, tail = state.items.at(-1)!.seq, shown = state.items.filter((one) => one.seq > low);
    if (after) return { body: { items: shown.filter((one) => one.seq > Number(after)), history: state.history, from_seq: Number(after), to_seq: tail, has_more: false, ...floors() } };
    const range = shown.filter((one) => one.seq < Number(query.get("before_seq") ?? Infinity)), first = range.filter((one) => one.role === "user").at(-2)?.seq ?? 1;
    const part = range.filter((one) => one.seq >= first); // two turns a page
    return { body: { items: part, history: state.history, to_seq: query.has("before_seq") ? part.at(-1)?.seq ?? 0 : tail, has_more: part.length < range.length, ...floors() } };
  };
  const push = {
    rows(rows: Item[]) { const from = state.items.at(-1)!.seq; state.items.push(...rows); state.send({ type: "items", ...base, history: state.history, from_seq: from, to_seq: state.items.at(-1)!.seq, items: rows, ...floors() }); },
    card(one: Card) { state.cards.push(one); state.send({ type: "assistant_feed", manager: "assistant", item: one }); },
  };
  return { state, api, row, card, go, push, onSocketMessage: (_: Record<string, unknown>, send: (m: Record<string, unknown>) => void) => { state.send = send; } };
}

const chat = (page: Page) => page.locator("[data-chat-scroll]").first();
/** The questions, tasks and notices on the page, from top to bottom, after going up as far as it takes. */
const shown = (page: Page) => page.evaluate(async () => {
  const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
  for (let step = 0; step < 9; step++) {
    view.scrollTop += 400;
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
    view.scrollTop = 0;
    await new Promise((resolve) => setTimeout(resolve, 200));
  }
  return [...view.innerText.matchAll(/(Question|Task|Notice) (\d+)[.!]/g)].map(([, kind, turn]) => kind[0] + turn).join(" ");
});
/** Takes the mark off the saved rows that they reach back to the start, as in a copy an older version saved: the newest
 *  page then takes their place. */
const notWhole = () => new Promise<void>((resolve) => {
  for (const key of Object.keys(localStorage)) {
    if (!key.startsWith("persona.feedCache.") || !localStorage[key].includes('"whole"')) continue;
    const { whole: _, ...saved } = JSON.parse(localStorage[key]);
    localStorage[key] = JSON.stringify(saved);
  }
  const open = indexedDB.open("persona-feed-cache");
  open.onsuccess = () => {
    if (!open.result.objectStoreNames.contains("pages")) { open.result.close(); resolve(); return; }
    const change = open.result.transaction("pages", "readwrite"), pages = change.objectStore("pages"), read = pages.getAll();
    read.onsuccess = () => read.result.forEach(({ whole: _, ...saved }) => pages.put(saved));
    change.oncomplete = () => { open.result.close(); resolve(); };
  };
});

const open = (openApp: (options: object) => Promise<Page>, server: ReturnType<typeof hub>) => openApp({
  path: `/persona/${SID}`, viewport: { width: 1000, height: 2600 }, features: ["client_msg_id", "assistant_direction_clear"], api: server.api, onSocketMessage: server.onSocketMessage,
  todos: Array.from({ length: 10 }, (_, i) => ({ id: `todo_${i + 1}`, title: `Task ${i + 1}!`, manager: "assistant", origin: SID, created_at: AT, updated_at: AT, phase: "working", agents: [] })),
});
const without = (words: string, turns: number[], kinds = ["Q", "N"]) => turns.flatMap((turn) => kinds.map((kind) => kind + turn)).filter((one) => !words.split(" ").includes(one));
const upTo = (turns: number) => Array.from({ length: turns }, (_, i) => i + 1);

test("a chat opened again keeps its older notices, and shows its new cards after it is cleared", async ({ page, openApp }) => {
  test.setTimeout(90_000);
  const server = hub(8);
  await open(openApp, server);
  await expect(chat(page)).toContainText("Answer 8.");
  await expect.poll(async () => without(await shown(page), upTo(8)), { timeout: 20_000 }).toEqual([]);
  await page.waitForTimeout(3000); // the chat is saved
  const url = page.url();
  await page.goto("/app-icon-64.png"); // off the app, on its origin
  await page.evaluate(notWhole);
  server.go(9);
  await page.goto(url);
  await expect(chat(page)).toContainText("Answer 9.");
  await expect.poll(async () => without(await shown(page), upTo(9)), { timeout: 15_000 }).toEqual([]);

  // cleared in the same tab: the next turn's cards show at once, and nothing from before
  const editor = page.locator("[data-app-shell] > main textarea").first();
  const strip = page.getByRole("button", { name: "Reply to Persona" }); // what the composer is while older messages are read
  if (await strip.count()) await strip.first().click();
  await editor.fill("/clear");
  await expect(async () => { if (!server.state.floor) await editor.press("Enter"); await page.waitForTimeout(400); expect(server.state.floor).toBeTruthy(); }).toPass({ timeout: 15_000 });
  await expect(chat(page)).not.toContainText("Question 9.");
  await editor.fill("Question 10.");
  await editor.press("Enter");
  await expect.poll(() => server.state.posted).toBeTruthy();
  server.push.rows([server.row(10, true, { client_msg_id: server.state.posted })]);
  server.push.card(server.card(10, "task"));
  server.push.card(server.card(10, "notice"));
  await expect(chat(page)).toContainText("Task 10!");
  server.push.rows([server.row(10, false)]);
  server.state.send({ type: "stream_end", machine_id: MACHINE.id, session_id: SID });
  await expect(chat(page)).toContainText("Answer 10.");
  await expect.poll(() => shown(page)).toBe("Q10 N10 T10");
});

test("a turn that is taken back takes its cards with it, though the hub settles that later", async ({ page, openApp }) => {
  test.setTimeout(60_000);
  const server = hub(4);
  await open(openApp, server);
  const all = "Q1 N1 T1 Q2 N2 T2 Q3 N3 T3 Q4 N4 T4";
  await expect.poll(() => shown(page), { timeout: 20_000 }).toBe(all);
  // on another device: the rows go first, the cards a second later
  const { state } = server, reads = state.feedReads.length;
  state.items = state.items.slice(0, -2); state.history = "h1.r1";
  state.send({ type: "items", machine_id: MACHINE.id, session_id: SID, history: state.history, from_seq: 0, to_seq: state.items.at(-1)!.seq, items: [] });
  await expect(chat(page)).not.toContainText("Question 4.");
  await page.waitForTimeout(700);
  await expect(chat(page)).not.toContainText("Notice 4!"); // held, not moved below question 3
  await page.waitForTimeout(300);
  state.cards = state.cards.filter((one) => !one.id.endsWith("-4")); state.epoch++;
  await expect.poll(() => shown(page), { timeout: 10_000 }).toBe("Q1 N1 T1 Q2 N2 T2 Q3 N3 T3");
  await page.waitForTimeout(9000);
  expect(state.feedReads.length - reads).toBeLessThanOrEqual(3);
  server.push.rows([server.row(5, true), server.row(5, false)]);
  server.push.card(server.card(5, "task"));
  await expect.poll(() => shown(page)).toBe("Q1 N1 T1 Q2 N2 T2 Q3 N3 T3 Q5 T5");
});
