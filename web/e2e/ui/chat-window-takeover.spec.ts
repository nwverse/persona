import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AGENT_ID, AT, MACHINE, MAIN_ID, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// A chat's rows are drawn whole up to 23 of them and as a window from 24 on. Someone reading further up keeps their
// place when that changes. Safari's engine, on a computer that has it:
// PERSONA_UI_E2E_BROWSER=webkit npx playwright test e2e/ui/chat-window-takeover.spec.ts

type Row = Item & { ts: string };
const TURNS = 60, READ = 45; // the newest page and two older ones: turns 39 to 60, 22 rows

const items = (turns: number, chat = ""): Row[] => Array.from({ length: turns }, (_, index): Row[] => {
  const turn = index + 1, at = (second: number) => new Date(Date.parse(AT) + (turn * 60 + second) * 1000).toISOString();
  return [
    { id: `${chat}u${turn}#0`, seq: index * 2 + 1, ts: at(0), role: "user", kind: "text", text: `Question ${turn}: what does this step do?` },
    { id: `${chat}a${turn}#0`, seq: index * 2 + 2, ts: at(20), role: "assistant", kind: "text", text: `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(6)}` },
  ];
}).flat();

/** The same chat with steps before each answer, or before one of them, folded to a line. */
const withSteps = (count: number, only?: number) => items(TURNS).flatMap((item): Row[] => item.role === "user" || only && item.id !== `a${only}#0` ? [item]
  : [...Array.from({ length: count }, (_, n): Row => ({ ...item, id: `t${n}-${item.id}`, kind: "tool_use", text: "", tool_name: "Bash", tool_input: { command: `ls ${n}` } })), item])
  .map((item, index) => ({ ...item, seq: index + 1 }));

/** Brings a question `to` px under the view's top, paging up until it is there, and stays until it holds: rows come in
 *  plain and are drawn in full a moment later, and a jump the page has not heard of yet is then not kept. */
async function readUpTo(page: Page, turn: number, to = 120) {
  await expect(async () => {
    await expect.poll(() => page.evaluate(({ question, to }) => {
      const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      if (row) view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - to;
      else view.scrollTop = Math.max(0, view.scrollTop - 500);
      return row ? Math.round(row.getBoundingClientRect().top - view.getBoundingClientRect().top) : null;
    }, { question: `Question ${turn}:`, to }), { intervals: [80], timeout: 20_000 }).toBe(to);
    await page.waitForTimeout(500);
    expect(Math.round(await place(page, turn))).toBe(to);
  }).toPass({ timeout: 30_000 });
}

interface Opened { warm?: boolean; agent?: boolean; all?: Row[]; newest?: number; read?: number }
/** Opens the chat (the main one, or an Agent's) and reads up to `read`. The newest page is two turns, older ones ten.
 *  `warm`: another chat was a window before, so the window's code is there and takes over at once, with no rows drawn
 *  whole while it loads. */
async function openReading(openApp: OpenAppFn, { warm = false, agent = false, all = items(TURNS), newest = 2, read = READ }: Opened = {}) {
  const hub = { all, older: 0 }, other = items(TURNS, "other-"), id = agent ? AGENT_ID : MAIN_ID, itemsOf = (session: string) => `/sessions/${MACHINE.id}/${session}/items`;
  let send: ((message: Record<string, unknown>) => void) | undefined;
  const at = (session: string) => session === MAIN_ID ? `/persona/${MAIN_ID}` : `/s/${MACHINE.id}/${AGENT_ID}`;
  const page = await openApp({
    path: at(warm === agent ? MAIN_ID : AGENT_ID), viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      const query = new URLSearchParams(search), mine = path === itemsOf(id);
      if (!mine && path !== itemsOf(agent ? MAIN_ID : AGENT_ID) || query.get("user_inputs") === "1") return undefined;
      const before = Number(query.get("before_seq") ?? Infinity), older = Number.isFinite(before);
      if (older) hub.older++;
      const range = (mine ? hub.all : other).filter((item) => item.seq < before);
      const first = range.filter((item) => item.role === "user").at(older ? -10 : mine ? -newest : -2)?.seq ?? 1;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: mine ? "one" : "other", from_seq: first - 1, to_seq: shown.at(-1)?.seq ?? 0, has_more: shown.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${TURNS}.`);
  await expect.poll(() => Boolean(send)).toBe(true);
  if (warm) {
    await readUpTo(page, 30);
    await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
    await page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, at(id));
    await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
    await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${TURNS}.`);
  }
  /** Keeps older pages of this chat back until `go`; `asked` once the chat wants one. */
  const holdOlder = async () => {
    let go = () => {}, ask = () => {};
    const held = new Promise<void>((resolve) => { go = resolve; }), asked = new Promise<void>((resolve) => { ask = resolve; });
    await page.route(`**${itemsOf(id)}?**before_seq=**`, async (route) => { ask(); await held; await route.fallback(); });
    return { go, asked };
  };
  if (newest > 2) await page.waitForTimeout(500); // the page is drawn in full
  else await readUpTo(page, read);
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
  /** Two more questions at the end, told by the socket. */
  const ask = () => {
    for (const turn of [1, 2]) say("user", `Question ${TURNS + turn}: and this?`);
  };
  /** One more message at the end, told by the socket. */
  const say = (role: Item["role"], text: string) => {
    const last = hub.all.at(-1)!, next: Row = { id: `said-${last.seq}#0`, seq: last.seq + 1, role, kind: "text", text, ts: new Date(Date.parse(last.ts) + 1000).toISOString() };
    hub.all = [...hub.all, next];
    send!({ type: "items", machine_id: MACHINE.id, session_id: id, history: "one", from_seq: last.seq, to_seq: next.seq, items: [next] });
  };
  return { page, hub, say, ask, holdOlder };
}

/** How far the question being read is under the view's top. */
const place = (page: Page, turn = READ) => page.evaluate((question) => {
  const view = document.querySelector("[data-chat-scroll]")!;
  const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
  return row ? row.getBoundingClientRect().top - view.getBoundingClientRect().top : NaN;
}, `Question ${turn}:`);
/** Until the window is there the page does not hear of scrolls, as when both come within a frame. */
const holdScrollEvents = (page: Page) => page.evaluate(() => {
  addEventListener("scroll", (event) => { if (!document.querySelector("[data-virtual-transcript]")) event.stopImmediatePropagation(); }, true);
});
const takenOver = async (page: Page) => {
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
  await page.waitForTimeout(700); // the rows are measured
};

test("new questions at the end", async ({ openApp }) => {
  const { page, say } = await openReading(openApp), before = await place(page);
  for (const turn of [1, 2]) {
    say("user", `Question ${TURNS + turn}: and this?`);
    await page.waitForTimeout(100);
  }
  await takenOver(page);
  expect(Math.abs(await place(page) - before)).toBeLessThanOrEqual(2);
});

for (const warm of [false, true]) test(`an older page while reading up${warm ? ", with the window's code loaded before" : ""}`, async ({ openApp }) => {
  // 42 is in view at the end, the question read before is too far down by then to be drawn
  const { page, hub } = await openReading(openApp, { warm }), before = await place(page, 42), asked = hub.older;
  const up = await page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop) - 200; // near the top, not at it
  await page.mouse.move(500, 300);
  await page.mouse.wheel(0, -up);
  await expect.poll(() => hub.older).toBeGreaterThan(asked);
  await takenOver(page);
  expect(Math.abs(await place(page, 42) - before - up)).toBeLessThanOrEqual(2);
});

for (const by of [-60, 60]) test(`a scroll of ${by} px the page has not heard of yet when the window takes over`, async ({ openApp }) => {
  const { page, hub, holdOlder } = await openReading(openApp, { warm: true }), asked = hub.older, { go } = await holdOlder();
  await page.mouse.move(500, 300);
  await page.mouse.wheel(0, 200 - await page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop));
  await page.waitForTimeout(700); // near the top, with the older page on its way
  const before = await place(page, 42);
  await holdScrollEvents(page);
  await page.evaluate((px) => { document.querySelector("[data-chat-scroll]")!.scrollTop += px; }, by);
  go();
  await expect.poll(() => hub.older).toBeGreaterThan(asked);
  await takenOver(page);
  expect(Math.abs(await place(page, 42) - before + by)).toBeLessThanOrEqual(2);
});

// The chat scrolls by itself to keep something in place, and a window takes over before the browser tells of it.
const pick = async (page: Page, turn: number) => {
  await page.locator("header").getByRole("button", { name: /more/i }).last().click();
  await page.getByRole("menuitem", { name: "Search in chat" }).click();
  await page.locator("[data-chat-search] input").fill(`Question ${turn}:`);
  await page.locator("[data-search-result]").filter({ hasText: `Question ${turn}:` }).click();
  await expect(page.locator("[data-search-hit]")).toHaveCount(1); // kept in place for 1.2 s
};
const unanswered = (turn: number) => items(TURNS).filter((item) => item.id !== `a${turn}#0`).map((item, index) => ({ ...item, seq: index + 1 }));
const scrolledTo = (page: Page) => page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop);

for (const kept of ["search hit", "fold just opened", "question with no answer, in an Agent's chat,"]) test(`a row above grows while a ${kept} is kept in place`, async ({ openApp }) => {
  const agent = kept.includes("Agent"), { page, ask } = await openReading(openApp, { warm: true, agent, all: agent ? unanswered(48) : withSteps(1, 48) });
  if (kept === "search hit") await pick(page, 48);
  else await readUpTo(page, 48, agent ? -10 : 120);
  await page.addStyleTag({ content: '.grown [data-line="seg:u43#0"] > * { padding-top: 300px }' });
  const before = await place(page, 48), was = await scrolledTo(page);
  await holdScrollEvents(page);
  if (kept === "fold just opened") await page.locator('[data-line="seg:u48#0"] button[aria-expanded]:not([aria-haspopup])').click(); // kept for 0.6 s
  await page.evaluate(() => document.documentElement.classList.add("grown"));
  await expect.poll(async () => Math.round(await scrolledTo(page) - was)).toBe(300);
  ask();
  await takenOver(page);
  expect(Math.abs(await place(page, 48) - before)).toBeLessThanOrEqual(2);
});

for (const kept of ["search hit", "question with no answer, in an Agent's chat,"]) test(`an older page lands while a ${kept} is kept in place, and two messages bring the window`, async ({ openApp }) => {
  const agent = kept.includes("Agent"), { page, ask, holdOlder } = await openReading(openApp, { warm: true, agent, newest: 12, all: agent ? unanswered(50) : undefined });
  const older = await holdOlder();
  await readUpTo(page, 50, -10);
  await older.asked;
  if (!agent) await pick(page, 51);
  const before = await place(page, agent ? 50 : 51);
  await holdScrollEvents(page);
  older.go();
  await expect(page.locator("[data-user-bubble]")).toHaveCount(22);
  ask();
  await takenOver(page);
  expect(Math.abs(await place(page, agent ? 50 : 51) - before)).toBeLessThanOrEqual(2);
});

test("a link to a message in an older page, where the window takes over on the way", async ({ openApp }) => {
  const all = withSteps(14), page = await openApp({
    path: `/persona/${MAIN_ID}?at=${encodeURIComponent("u45#0")}`, viewport: { width: 1000, height: 760 }, reducedMotion: "no-preference",
    api: ({ path, search }) => {
      const query = new URLSearchParams(search);
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const range = all.filter((item) => item.seq < Number(query.get("before_seq") ?? Infinity)), first = range.filter((item) => item.role === "user").at(-15)?.seq ?? 1;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: "one", from_seq: first - 1, to_seq: shown.at(-1)!.seq, has_more: shown.length < range.length } };
    },
  });
  await takenOver(page);
  await expect(page.locator("[data-user-bubble]").filter({ hasText: "Question 45:" })).toBeInViewport();
});

// 56: less than an older page above the end, where a scroll is cut unless the window's new height counts at once.
for (const turn of [READ, 56]) test(`older pages one after another, for the search, with question ${turn} being read`, async ({ openApp }) => {
  const { page, hub } = await openReading(openApp);
  if (turn !== READ) await readUpTo(page, turn);
  const before = await place(page, turn);
  await page.locator("header").getByRole("button", { name: /more/i }).last().click();
  await page.getByRole("menuitem", { name: "Search in chat" }).click();
  await page.locator("[data-chat-search] input").fill("no such words");
  await expect(page.locator("[data-chat-search]")).toContainText("0 matches");
  await page.getByRole("button", { name: "Load earlier and keep searching" }).click();
  await expect.poll(() => hub.older, { timeout: 20_000 }).toBe(6);
  await takenOver(page);
  expect(Math.abs(await place(page, turn) - before)).toBeLessThanOrEqual(2);
});
