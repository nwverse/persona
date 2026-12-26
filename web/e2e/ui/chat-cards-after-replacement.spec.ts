import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, expect, test } from "./fixtures/mock-hub";

// The main chat is opened again after it went on. The newest page takes the place of the saved rows, and the older ones
// come back as the reader goes up. That is no rewind: the cards of the older turns have to come back with them.

type Row = Item & { ts: string };
const at = (index: number) => new Date(Date.parse(AT) + index * 30_000).toISOString();
const turns = (count: number) => Array.from({ length: count * 2 }, (_, index): Row => {
  const turn = (index >> 1) + 1, mine = index % 2 === 0;
  return { id: `${mine ? "u" : "a"}${turn}#0`, seq: index + turn + 1, role: mine ? "user" : "assistant", kind: "text", text: mine ? `Question ${turn}:` : `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(12)}`, ts: at(index) };
});
/** One card per turn, tied to its question. */
const cards = (count: number) => Array.from({ length: count }, (_, i) => ({ id: `c${i + 1}`, conversation: MAIN_ID, at: new Date(Date.parse(at(i * 2)) + 40_000).toISOString(), kind: "notice", body: { text: `Card ${i + 1}!` }, after_item_id: `u${i + 1}#0`, turn_id: `u${i + 1}#0`, causal_seq: i * 3 + 2, causal_epoch: 1 }));
/** The questions (Q) and cards (c) on the page after going up as far as it takes. */
const shown = (page: Page) => page.evaluate(async () => {
  const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
  for (let step = 0; step < 9; step++) {
    view.scrollTop += 400;
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
    view.scrollTop = 0;
    await new Promise((resolve) => setTimeout(resolve, 200));
  }
  return [...view.innerText.matchAll(/Question (\d+):|Card (\d+)!/g)].map((m) => m[1] ? `Q${m[1]}` : `c${m[2]}`).join(" ");
});
/** Takes the mark off the saved rows that they reach back to the start, as in a copy an older version saved. The newest
 *  page then takes their place instead of joining them. */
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
const all = (count: number) => Array.from({ length: count }, (_, i) => `Q${i + 1} c${i + 1}`).join(" ");

for (const more of [1, 3]) test(`the cards of older turns are there after the chat is opened again ${more} turns later`, async ({ page, openApp }) => {
  let rows = turns(8);
  await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1000, height: 760 },
    api: ({ path, search }) => {
      if (path.endsWith("/feed")) return { body: { items: cards(rows.length / 2), plans: {}, task_cards: [] } };
      const query = new URLSearchParams(search);
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const after = query.get("after_seq"), tail = rows.at(-1)!.seq;
      if (after) return { body: { items: rows.filter((row) => row.seq > Number(after)), history: "one", from_seq: Number(after), to_seq: tail, has_more: false } };
      const before = Number(query.get("before_seq") ?? Infinity), range = rows.filter((row) => row.seq < before);
      const first = range.filter((row) => row.role === "user").at(-2)?.seq ?? 1, part = range.filter((row) => row.seq >= first);
      return { body: { items: part, history: "one", to_seq: Number.isFinite(before) ? part.at(-1)?.seq ?? 0 : tail, has_more: part.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await expect.poll(() => shown(page), { timeout: 20_000 }).toBe(all(8));
  await page.waitForTimeout(3000); // the chat is saved
  const url = page.url();
  await page.goto("/app-icon-64.png"); // off the app, on its origin
  await page.evaluate(notWhole);
  rows = turns(8 + more);
  await page.goto(url);
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${8 + more}.`);
  await expect.poll(() => shown(page), { timeout: 15_000 }).toBe(all(8 + more));
});
