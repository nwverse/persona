import { test, expect, type Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { MACHINE, MAIN_ID, MAIN_SESSION } from "./fixtures/mock-hub";

// A row that draws nothing takes no room in a long chat (#42288). What must not come with it: the text moving under a
// finger, and a card that is still loading giving its place up and taking it back.

const START = Date.parse("2026-11-15T08:00:00Z");
const TURNS = 60;
const at = (minutes: number) => new Date(START + minutes * 60_000).toISOString();
const items: Item[] = Array.from({ length: TURNS }, (_, i) => [
  { id: `u${i}#0`, seq: i * 2 + 1, role: "user", kind: "text", text: `Question ${i}`, ts: at(i * 10) } as Item,
  { id: `a${i}#0`, seq: i * 2 + 2, role: "assistant", kind: "text", text: `Answer ${i}\n\nA second paragraph gives the exchange some height.`, ts: at(i * 10 + 1) } as Item,
]).flat();

/** Sends a message to the open page, as the hub does. */
let push: (message: unknown) => void = () => {};

/** A chat with these cards of the feed, each after the exchange before its time. */
async function open(page: Page, feed: Record<string, unknown>[]) {
  await page.addInitScript(() => {
    localStorage.setItem("persona.token", "mock");
    localStorage.setItem("persona.language", "en");
  });
  await page.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(/^.*\/api\/v1/, "");
    let data: unknown = {};
    if (route.request().method() !== "GET") data = {};
    else if (path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`) data = { items, history: "h1", from_seq: 0, to_seq: items.at(-1)!.seq, has_more: false, total: TURNS, inputs: [] };
    else if (path === "/machines") data = { machines: [MACHINE] };
    else if (path === "/sessions") data = { sessions: [MAIN_SESSION], total: 1, has_more: false };
    else if (path === "/interactions") data = { interactions: [] };
    else if (path === "/assistant") data = { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [] };
    else if (path.endsWith("/feed")) data = { items: feed.map((item, i) => ({ id: `f${i}`, conversation: MAIN_ID, ...item })), plans: {}, task_cards: [] };
    else if (path === "/todos" || path === "/extensions" || path === "/managers") data = { todos: [], extensions: [], managers: [] };
    else if (path === `/sessions/${MACHINE.id}/${MAIN_ID}`) data = { session: MAIN_SESSION };
    else if (path === `/sessions/${MACHINE.id}/${MAIN_ID}/info`) data = MAIN_SESSION;
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(data) });
  });
  await page.routeWebSocket("**/api/v1/ws**", (ws) => {
    push = (message) => ws.send(JSON.stringify(message));
    ws.send(JSON.stringify({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [] }));
    ws.send(JSON.stringify({ type: "machines", machines: [MACHINE] }));
    ws.send(JSON.stringify({ type: "sessions", machine_id: MACHINE.id, sessions: [MAIN_SESSION] }));
    ws.onMessage((message) => { if (String(message).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
  });
  await page.goto(`/persona/${MAIN_ID}`);
  await page.locator("[data-chat-scroll] [data-virtual-transcript]").first().waitFor({ state: "attached" });
  await page.evaluate(() => document.fonts.ready);
}

const row = (page: Page, key: string) => page.locator(`[data-virtual-row][data-virtual-key="${key}"]`);
const top = (page: Page, text: string) => page.getByText(text, { exact: true }).evaluate((el) => el.getBoundingClientRect().top);

test.describe("on a phone", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 844 } });

  test("the text stays under a finger that holds it, and the empty row above closes after", async ({ page, browserName }) => {
    test.setTimeout(90_000);
    test.skip(browserName !== "chromium", "touches are sent through Chromium's own protocol");
    // a kind this client does not know draws nothing, and only its height tells
    await open(page, [{ kind: "a_kind_of_tomorrow", at: at(405) }]);
    const cdp = await page.context().newCDPSession(page);
    const touch = (type: string, y?: number) => cdp.send("Input.dispatchTouchEvent", { type: type as "touchStart", touchPoints: y === undefined ? [] : [{ x: 195, y }] });
    // Read up to a few exchanges below it, and stay until that holds: rows are drawn a moment after a scroll.
    const readTo = (turn: number, to: number) => page.evaluate(({ turn, to }) => {
      const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!, from = view.getBoundingClientRect().top;
      const drawn = [...view.querySelectorAll("[data-user-bubble]")].map((el) => ({ el, turn: Number(/Question (\d+)/.exec(el.textContent ?? "")?.[1]) }));
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -100, bubbles: true }));
      const bubble = drawn.find((one) => one.turn === turn)?.el;
      if (!bubble) { view.scrollTop += drawn.length && drawn.at(-1)!.turn < turn ? 250 : -250; return null; }
      const off = Math.round(bubble.getBoundingClientRect().top - from - to);
      view.scrollTop += off;
      return off;
    }, { turn, to });
    await expect(async () => {
      await expect.poll(() => readTo(45, 60), { intervals: [80], timeout: 15_000 }).toBe(0);
      await page.waitForTimeout(400);
      expect(await readTo(45, 60)).toBe(0);
    }).toPass({ timeout: 40_000 });
    await expect(row(page, "feed-f0")).toHaveCount(0);
    // then a slow drag that brings it in above the view
    await touch("touchStart", 200);
    let y = 200;
    for (; y < 800 && !(await row(page, "feed-f0").count()); y += 12) {
      await touch("touchMove", y);
      await page.waitForTimeout(30);
    }
    await expect(row(page, "feed-f0")).toHaveCount(1);
    await page.waitForTimeout(100);
    const line = await page.evaluate(() => [...document.querySelectorAll("[data-chat-scroll] [data-user-bubble]")]
      .find((el) => { const { top } = el.getBoundingClientRect(); return top > 150 && top < 700; })!.textContent!.match(/Question \d+/)![0]);
    const held = await top(page, line);
    const seen: number[] = [];
    for (let i = 0; i < 24; i++) {
      seen.push(await top(page, line));
      await page.waitForTimeout(80);
    }
    expect(Math.max(...seen.map((now) => Math.abs(now - held))), `held at ${held}, seen at ${seen.join(" ")}`).toBeLessThan(2);
    await touch("touchEnd");
    const closed = () => page.evaluate(() => {
      const [empty, next] = ["feed-f0", "u41#0"].map((key) => document.querySelector<HTMLElement>(`[data-virtual-key*="${key}"]`));
      return empty && next ? parseFloat(next.style.top) - parseFloat(empty.style.top) : undefined;
    });
    await expect.poll(closed).toBe(0);
    expect(Math.abs((await top(page, line)) - held)).toBeLessThan(2);
  });
});

test("a card whose code is still loading keeps its place", async ({ page }) => {
  let release = () => {};
  const loaded = new Promise<void>((done) => { release = done; });
  await page.route(/\/HandoffGroup[-.][^/]*$/, async (route) => { await loaded; await route.continue(); });
  await open(page, [{ kind: "task", ref: "todo_1", at: at(TURNS * 10 - 15), body: { title: "Check the itinerary" } }]);
  const card = row(page, "feed-f0");
  await expect(card).toHaveCount(1);
  const room = () => card.evaluate((el) => {
    const next = document.querySelector<HTMLElement>(`[data-virtual-index="${Number(el.dataset.virtualIndex) + 1}"]`)!;
    return Math.round(parseFloat(next.style.top) - parseFloat(el.style.top));
  });
  const kept = await room();
  expect(kept).toBeGreaterThan(40);
  expect(await card.evaluate((el) => el.getBoundingClientRect().height), "its code is held back").toBe(0);
  for (let i = 0; i < 25; i++) { // past the second after which an empty row closes
    expect(await room()).toBe(kept);
    await page.waitForTimeout(80);
  }
  release();
  await expect.poll(() => card.evaluate((el) => el.getBoundingClientRect().height)).toBeGreaterThan(20);
  await expect.poll(room).toBeGreaterThan(30);
});

test("rows that draw nothing are nowhere: no gap, no stop for the keyboard or a screen reader, nothing in what is copied", async ({ page }) => {
  test.setTimeout(60_000);
  // drafts that were not sent, three in a row; their cards are elsewhere
  const drafts = [1, 2, 3].map((n) => ({ kind: "message", ref: `draft_${n}`, at: at((TURNS - 3) * 10 + 1 + n), body: { text: "Not sent" } }));
  const look = () => page.evaluate((last) => {
    const rows = [...document.querySelectorAll<HTMLElement>("[data-virtual-row]")];
    const row = (words: string) => rows.find((el) => el.textContent?.includes(words))!;
    const [from, to] = [row(`Question ${last - 3}`), row(`Question ${last - 2}`)];
    getSelection()!.setBaseAndExtent(from, 0, to, to.childNodes.length);
    const copied = getSelection()!.toString();
    getSelection()!.removeAllRanges();
    const between = rows.slice(rows.indexOf(from) + 1, rows.indexOf(to));
    return { copied, gap: Math.round(to.getBoundingClientRect().top - from.getBoundingClientRect().bottom), empty: between.length,
      stops: between.filter((el) => el.childNodes.length > 0 || el.tabIndex >= 0 || el.hasAttribute("role")).length };
  }, TURNS);
  const spoken = () => page.locator("[data-virtual-transcript]").ariaSnapshot();
  await open(page, []);
  await expect(page.getByText(`Question ${TURNS - 1}`, { exact: true })).toBeVisible();
  // the buttons of a reply come a moment after it
  let without = { ...await look(), spoken: await spoken() };
  await expect(async () => {
    const before = without.spoken;
    await page.waitForTimeout(300);
    without = { ...await look(), spoken: await spoken() };
    expect(without.spoken).toBe(before);
  }).toPass();
  expect(without).toMatchObject({ gap: 14, empty: 0, copied: expect.stringContaining(`Question ${TURNS - 2}`) });
  await open(page, drafts);
  await expect(page.getByText(`Question ${TURNS - 1}`, { exact: true })).toBeVisible();
  await expect.poll(async () => (await look()).empty).toBe(3);
  await expect(async () => expect({ ...await look(), spoken: await spoken() }).toEqual({ ...without, empty: 3 })).toPass({ timeout: 10_000 });
});

for (const [what, first, then] of [
  ["is put with its plan", { kind: "task", ref: "todo_1", body: { title: "Check the itinerary" } }, undefined],
  ["is a draft that is sent", { kind: "message", ref: "todo_2", body: { text: "Hello" } }, { sent: "Hello", sent_at: at(56) }],
] as const) test(`the text stays when a card far above that nobody saw ${what}`, async ({ page }) => {
  await open(page, [{ ...first, at: at(55) }]);
  await expect(page.getByText(`Question ${TURNS - 1}`, { exact: true })).toBeVisible();
  const line = page.getByText("Question 40", { exact: true });
  await expect(async () => {
    await page.evaluate(() => {
      const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -100, bubbles: true }));
      view.scrollTop -= 300;
    });
    await page.waitForTimeout(60);
    await expect(line).toBeInViewport({ timeout: 100 });
  }).toPass({ intervals: [0], timeout: 20_000 });
  await page.waitForTimeout(1_300); // what is on screen has its height by then
  await expect(row(page, "feed-f0")).toHaveCount(0);
  const [held, tall] = [await top(page, "Question 40"), await page.evaluate(() => document.querySelector<HTMLElement>("[data-virtual-transcript]")!.style.height)];
  const card = { id: "f0", conversation: MAIN_ID, at: at(55), ...first };
  push(then ? { type: "assistant_feed", manager: "assistant", item: { ...card, body: { ...first.body, ...then } } }
    : { type: "task_plan", plan: { id: "p1", conversation: MAIN_ID, state: "started", updated_at: at(600), tasks: [{ title: "Check the itinerary", prompt: "", machine: MACHINE.id, cwd: "/w", todo_id: "todo_1" }] } });
  for (let i = 0; i < 12; i++) {
    await page.waitForTimeout(80);
    expect(Math.abs(await top(page, "Question 40") - held)).toBeLessThan(2);
  }
  expect(await page.evaluate(() => document.querySelector<HTMLElement>("[data-virtual-transcript]")!.style.height)).toBe(tall);
});
