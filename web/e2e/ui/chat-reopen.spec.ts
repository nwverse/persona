import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// The main chat is opened again after it went on elsewhere. It starts from what this browser saved: the last turns at
// once, the older ones a moment later. The hub answers with the newest two turns. Whatever comes in first, no turn in
// between may be left out.

type Row = Item & { ts: string };
/** Turns of two messages. Each starts with a line of the record that is no message, as real ones do. */
const turns = (count: number) => Array.from({ length: count * 2 }, (_, index): Row => {
  const turn = (index >> 1) + 1, mine = index % 2 === 0;
  return { id: `${mine ? "u" : "a"}${turn}#0`, seq: index + turn + 1, role: mine ? "user" : "assistant", kind: "text", text: mine ? `Question ${turn}:` : `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(40)}`, ts: new Date(Date.parse(AT) + index * 30_000).toISOString() };
});

/** Opens a chat of eight turns, reads up to its start, and leaves it. */
async function openAndLeave(page: Page, openApp: OpenAppFn) {
  const hub = { all: turns(8) };
  let send: ((message: Record<string, unknown>) => void) | undefined;
  await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      const query = new URLSearchParams(search);
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const after = query.get("after_seq"), tail = hub.all.at(-1)!.seq;
      if (after) return { body: { items: hub.all.filter((item) => item.seq > Number(after)), history: "one", from_seq: Number(after), to_seq: tail, has_more: false } };
      const before = Number(query.get("before_seq") ?? Infinity), range = hub.all.filter((item) => item.seq < before);
      const first = range.filter((item) => item.role === "user").at(-2)?.seq ?? 1, shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: "one", from_seq: first - 1, to_seq: Number.isFinite(before) ? shown.at(-1)?.seq ?? 0 : tail, has_more: shown.length < range.length } };
    },
  });
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 8.");
  await expect.poll(async () => (await shown(page))[0]).toBe(1);
  await page.waitForTimeout(3000); // the chat is saved
  const url = page.url();
  await page.goto("about:blank");
  return { hub, back: () => page.goto(url), say: (row: Row) => {
    const last = hub.all.at(-1)!;
    hub.all = [...hub.all, row];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "one", from_seq: last.seq, to_seq: row.seq, items: [row] });
  } };
}

/** The turns on the page, after going up as far as it takes. */
const shown = (page: Page) => page.evaluate(async () => {
  const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
  for (let step = 0; step < 6; step++) {
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
    view.scrollTop = 0;
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
  return [...view.querySelectorAll("[data-user-bubble]")].map((bubble) => Number(/Question (\d+)/.exec(bubble.textContent ?? "")?.[1]));
});
const all = (count: number) => Array.from({ length: count }, (_, index) => index + 1);

for (const more of [2, 3, 6]) test(`${more} turns later every turn is there`, async ({ page, openApp }) => {
  const { hub, back } = await openAndLeave(page, openApp);
  hub.all = turns(8 + more);
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${8 + more}.`);
  await expect.poll(() => shown(page)).toEqual(all(8 + more));
});

test("what is saved after coming back has every turn as well", async ({ page, openApp }) => {
  const { hub, back, say } = await openAndLeave(page, openApp);
  hub.all = turns(14);
  await back();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 14.");
  await shown(page);
  say(turns(15).at(-2)!);
  await expect(page.locator("[data-chat-scroll]")).toContainText("Question 15:");
  await page.waitForTimeout(6000); // the chat is saved
  await page.reload();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Question 15:");
  await expect.poll(() => shown(page)).toEqual(all(15));
});
