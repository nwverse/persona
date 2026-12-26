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
    test.skip(browserName !== "chromium", "touches are sent through Chromium's own protocol");
    // a kind this client does not know draws nothing, and only its height tells
    await open(page, [{ kind: "a_kind_of_tomorrow", at: at(405) }]);
    const cdp = await page.context().newCDPSession(page);
    const touch = (type: string, y?: number) => cdp.send("Input.dispatchTouchEvent", { type: type as "touchStart", touchPoints: y === undefined ? [] : [{ x: 195, y }] });
    // up to just below it, then a slow drag that brings it in above the view
    await page.locator("[data-chat-scroll]").evaluate((el) => { el.dispatchEvent(new WheelEvent("wheel", { deltaY: -100, bubbles: true })); });
    for (let i = 0; i < 80 && !(await page.getByText("Question 42", { exact: true }).count()); i++) {
      await page.locator("[data-chat-scroll]").evaluate((el) => { el.scrollTop -= 300; });
      await page.waitForTimeout(60);
    }
    await page.waitForTimeout(400);
    await touch("touchStart", 200);
    let y = 200;
    for (; y < 700 && !(await row(page, "feed-f0").count()); y += 12) {
      await touch("touchMove", y);
      await page.waitForTimeout(30);
    }
    await expect(row(page, "feed-f0")).toHaveCount(1);
    const line = "Question 42";
    await page.waitForTimeout(100);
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
