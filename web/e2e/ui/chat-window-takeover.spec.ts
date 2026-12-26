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

/** The same chat with a step before answer 48, folded to a line. */
const STEP_IN_48 = items(TURNS).flatMap((item): Row[] => item.id !== "a48#0" ? [item]
  : [{ ...item, id: "t48#0", kind: "tool_use", text: "", tool_name: "Bash", tool_input: { command: "ls" } }, item]).map((item, index) => ({ ...item, seq: index + 1 }));

/** Brings a question 120 px under the view's top, paging up until it is there, and stays until it holds: rows come in
 *  plain and are drawn in full a moment later, and a jump the page has not heard of yet is then not kept. */
async function readUpTo(page: Page, turn: number) {
  await expect(async () => {
    await expect.poll(() => page.evaluate((question) => {
      const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      if (row) view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - 120;
      else view.scrollTop = Math.max(0, view.scrollTop - 500);
      return row ? Math.round(row.getBoundingClientRect().top - view.getBoundingClientRect().top) : null;
    }, `Question ${turn}:`), { intervals: [80], timeout: 20_000 }).toBe(120);
    await page.waitForTimeout(500);
    expect(Math.round(await place(page, turn))).toBe(120);
  }).toPass({ timeout: 30_000 });
}

/** Opens the chat and reads up to `READ`. The newest page is two turns, older ones ten. `warm`: another chat was a window
 *  before, so the window's code is there and takes over at once, with no rows drawn whole while it loads. */
async function openReading(openApp: OpenAppFn, warm = false, all = items(TURNS)) {
  const hub = { all, older: 0 }, other = items(TURNS, "other-");
  let send: ((message: Record<string, unknown>) => void) | undefined;
  const chat = `/persona/${MAIN_ID}`;
  const page = await openApp({
    path: warm ? `/s/${MACHINE.id}/${AGENT_ID}` : chat, viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      const query = new URLSearchParams(search), main = path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`;
      if (!main && path !== `/sessions/${MACHINE.id}/${AGENT_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const before = Number(query.get("before_seq") ?? Infinity), older = Number.isFinite(before);
      if (older) hub.older++;
      const range = (main ? hub.all : other).filter((item) => item.seq < before);
      const first = range.filter((item) => item.role === "user").at(older ? -10 : -2)?.seq ?? 1;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: main ? "one" : "other", from_seq: first - 1, to_seq: shown.at(-1)?.seq ?? 0, has_more: shown.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${TURNS}.`);
  await expect.poll(() => Boolean(send)).toBe(true);
  if (warm) {
    await readUpTo(page, 30);
    await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
    await page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); }, chat);
    await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
    await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${TURNS}.`);
  }
  await readUpTo(page, READ);
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
  /** One more message at the end, told by the socket. */
  const say = (role: Item["role"], text: string) => {
    const last = hub.all.at(-1)!, next: Row = { id: `said-${last.seq}#0`, seq: last.seq + 1, role, kind: "text", text, ts: new Date(Date.parse(last.ts) + 1000).toISOString() };
    hub.all = [...hub.all, next];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "one", from_seq: last.seq, to_seq: next.seq, items: [next] });
  };
  return { page, hub, say };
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
  const { page, hub } = await openReading(openApp, warm), before = await place(page, 42), asked = hub.older;
  const up = await page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop) - 200; // near the top, not at it
  await page.mouse.move(500, 300);
  await page.mouse.wheel(0, -up);
  await expect.poll(() => hub.older).toBeGreaterThan(asked);
  await takenOver(page);
  expect(Math.abs(await place(page, 42) - before - up)).toBeLessThanOrEqual(2);
});

for (const by of [-60, 60]) test(`a scroll of ${by} px the page has not heard of yet when the window takes over`, async ({ openApp }) => {
  const { page, hub } = await openReading(openApp, true), asked = hub.older;
  let go = () => {};
  const held = new Promise<void>((resolve) => { go = resolve; });
  await page.route(`**/sessions/${MACHINE.id}/${MAIN_ID}/items?**before_seq=**`, async (route) => { await held; await route.fallback(); });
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

// The chat keeps a search hit in place for 1.2 s, and what was just opened for 0.6 s.
for (const held of ["search hit", "fold just opened"]) test(`a row above grows while a ${held} is held, just before the window takes over`, async ({ openApp }) => {
  const { page, say } = await openReading(openApp, true, STEP_IN_48);
  if (held === "search hit") {
    await page.locator("header").getByRole("button", { name: /more/i }).last().click();
    await page.getByRole("menuitem", { name: "Search in chat" }).click();
    await page.locator("[data-chat-search] input").fill("Question 48:");
    await page.locator("[data-search-result]").filter({ hasText: "Question 48:" }).click();
    await expect(page.locator("[data-search-hit]")).toHaveCount(1);
  } else await readUpTo(page, 48);
  await page.addStyleTag({ content: '.grown [data-line="seg:u43#0"] > * { padding-top: 300px }' });
  const before = await place(page, 48), scrolled = () => page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop), was = await scrolled();
  await holdScrollEvents(page);
  if (held !== "search hit") await page.locator('[data-line="seg:u48#0"] button[aria-expanded]:not([aria-haspopup])').click();
  await page.evaluate(() => document.documentElement.classList.add("grown"));
  await expect.poll(async () => Math.round(await scrolled() - was)).toBe(300);
  for (const turn of [1, 2]) say("user", `Question ${TURNS + turn}: and this?`);
  await takenOver(page);
  expect(Math.abs(await place(page, 48) - before)).toBeLessThanOrEqual(2);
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
