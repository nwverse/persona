import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, MAIN_SESSION, PNG_1X1, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// While Persona works and the chat follows its end, older messages are released by whole exchanges far above the view:
// nothing on the screen comes and goes. Safari's engine, on a computer that has it:
// PERSONA_UI_E2E_BROWSER=webkit npx playwright test e2e/ui/chat-follow-window.spec.ts

type Row = Item & { ts: string };
const iso = (second: number) => new Date(Date.parse(AT) + second * 1000).toISOString();

/** One exchange from `at` on: the message (`picture`: with one before its words, as the hub sends them), its steps (a
 *  call and its result a second), the answer. */
const exchange = (turn: number, at: number, steps: number, { wake = false, answer = true, picture = false } = {}): Row[] => [
  ...(picture ? [{ id: `u${turn}#0`, seq: 0, ts: iso(at), role: "user", kind: "image", image: { mime: "image/png", data: PNG_1X1.toString("base64") } } as Row] : []),
  { id: `u${turn}#${picture ? 1 : 0}`, seq: 0, ts: iso(at), role: "user", kind: "text", text: wake ? "Check the tasks." : `Question ${turn}: please look.`, ...(wake && { wake }) },
  ...Array.from({ length: steps }, (_, step): Row[] => [
    { id: `c${turn}-${step}#0`, seq: 0, ts: iso(at + 1 + step), role: "assistant", kind: "tool_use", tool_use_id: `t${turn}-${step}`, tool_name: "Bash", tool_input: { command: `echo ${turn}.${step}` } },
    { id: `r${turn}-${step}#0`, seq: 0, ts: iso(at + 1 + step), role: "user", kind: "tool_result", tool_use_id: `t${turn}-${step}`, text: `out ${turn}.${step}` },
  ]).flat(),
  ...(answer ? [{ id: `a${turn}#0`, seq: 0, ts: iso(at + steps + 5), role: "assistant", kind: "text", text: `Answer ${turn}. ${"It says what was found in a few plain sentences. ".repeat(4)}` } as Row] : []),
];
/** The rows with their line numbers after `from`: the blocks of one message are one line. */
const numbered = (rows: Row[], from: number) => {
  let seq = from, entry = "";
  return rows.map((row) => { const own = row.id.split("#")[0]!; if (own !== entry) seq++; entry = own; return { ...row, seq }; });
};
/** The card of a task handed out at `at`, drawn after the exchange it was handed out in. */
const card = (id: string, at: number) => {
  const plan = { id, conversation: MAIN_ID, state: "started", created_at: iso(at), tasks: [{ title: `Task ${id}`, prompt: "x", machine: MACHINE.id, cwd: "/demo" }] };
  return { id: `feed-${id}`, conversation: MAIN_ID, at: iso(at), kind: "plan", ref: id, body: { plan } };
};

async function openWorking(openApp: OpenAppFn, start: Row[], cards: ReturnType<typeof card>[], height = 640) {
  const hub = { all: numbered(start, 0), older: 0 };
  const session = { ...MAIN_SESSION, state: "working", status: "working" };
  let send: ((message: Record<string, unknown>) => void) | undefined;
  const page = await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1100, height },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      if (path.endsWith("/feed")) return { body: { items: cards, plans: {}, task_cards: [] } };
      if (path === "/sessions") return { body: { sessions: [session] } };
      if (path === `/sessions/${MACHINE.id}/${MAIN_ID}`) return { body: { session } };
      const query = new URLSearchParams(search);
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items` || query.get("user_inputs") === "1") return undefined;
      const before = Number(query.get("before_seq") ?? Infinity);
      if (Number.isFinite(before)) hub.older++;
      const range = hub.all.filter((item) => item.seq < before);
      const first = range.filter((item) => item.role === "user" && item.kind === "text" && !item.wake).at(-2)?.seq ?? 1;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: "one", from_seq: first - 1, to_seq: shown.at(-1)?.seq ?? 0, has_more: shown.length < range.length } };
    },
  });
  await expect.poll(() => Boolean(send)).toBe(true);
  await expect(page.locator("[data-user-bubble]").last()).toContainText(start.findLast((row) => row.role === "user" && row.kind === "text")!.text!);
  send!({ type: "session", session });
  await page.waitForTimeout(1000); // a short page has filled the view
  const push = (rows: Row[]) => {
    const from = hub.all.at(-1)!.seq, next = numbered(rows, from);
    hub.all = [...hub.all, ...next];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "one", from_seq: from, to_seq: hub.all.at(-1)!.seq, items: next });
  };
  return { page, hub, push };
}
const rowIds = (page: Page) => page.evaluate(() => [...document.querySelectorAll("[data-chat-scroll] [data-line], [data-chat-scroll] [data-handoff-cards]")].map((row) => row.getAttribute("data-line") ?? "card"));

test("a card and its exchange stay while the answer under them goes on", async ({ openApp }) => {
  // The task is handed out near the end of a long exchange, two scheduled checks follow, then the answer being written.
  const start = [...[1, 2, 3, 4, 5, 6].flatMap((turn) => exchange(turn, turn * 200, 2)), ...exchange(7, 1984, 40), ...exchange(8, 2300, 12, { wake: true }), ...exchange(9, 2400, 8, { wake: true }), ...exchange(10, 2600, 34, { answer: false })];
  const { page, hub, push } = await openWorking(openApp, start, [card("one", 2020)]);
  await expect(page.locator("[data-handoff-cards]")).toHaveCount(1);
  const before = await rowIds(page), older = hub.older;
  await page.evaluate(() => {
    const changes: string[] = ((window as unknown as { changes: string[] }).changes = []);
    const rows = () => [...document.querySelectorAll("[data-chat-scroll] [data-line], [data-chat-scroll] [data-handoff-cards]")].map((row) => row.getAttribute("data-line") ?? "card").join(" ");
    let last = rows();
    new MutationObserver(() => { const now = rows(); if (now !== last) changes.push(last = now); }).observe(document.querySelector("[data-chat-scroll]")!, { childList: true, subtree: true });
  });
  for (let step = 34; step < 50; step++) {
    push(exchange(10, 2600, step + 1, { answer: false }).slice(-2));
    await page.waitForTimeout(150);
  }
  expect(await page.evaluate(() => (window as unknown as { changes: string[] }).changes)).toEqual([]);
  expect([await rowIds(page), hub.older]).toEqual([before, older]);
});

for (const picture of [false, true]) test(`a chat that grows lets old exchanges go with their cards, and loads none of them again${picture ? ", with a picture in each message" : ""}`, async ({ openApp }) => {
  const turns = 24, at = (turn: number) => turn * 200;
  const { page, hub, push } = await openWorking(openApp, [1, 2, 3].flatMap((turn) => exchange(turn, at(turn), 6, { picture })), Array.from({ length: turns }, (_, index) => card(`${index + 1}`, at(index + 1) + 4)));
  const older = hub.older;
  for (let turn = 4; turn <= turns; turn++) {
    push(exchange(turn, at(turn), 6, { picture }));
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turn}.` })).toBeInViewport();
    await page.waitForTimeout(100);
    const shown = await rowIds(page);
    expect(shown.filter((id) => id === "card").length).toBe(shown.filter((id) => id !== "card").length);
  }
  // From 24 rows on only those near the view are drawn: all 24 exchanges and their cards would be 48.
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
  expect((await rowIds(page)).filter((id) => id !== "card").length).toBeLessThan(12);
  expect(hub.older).toBe(older);
});

for (const height of [900, 3000]) { // drawn whole, and as a window of rows
  test(`${height} px: progress words that get long and short again take nothing away above them`, async ({ openApp }) => {
    // Exchanges of many steps folded to a line: few of them are enough items, and little height.
    const turns = height > 1000 ? 30 : 16, at = (turn: number) => turn * 200;
    const { page, hub, push } = await openWorking(openApp, [1, 2, 3].flatMap((turn) => exchange(turn, at(turn), 15)), Array.from({ length: turns }, (_, index) => card(`${index + 1}`, at(index + 1) + 4)), height);
    for (let turn = 4; turn <= turns; turn++) push(exchange(turn, at(turn), 15));
    push(exchange(turns + 1, at(turns + 1), 1, { answer: false }));
    await expect(page.locator("[data-user-bubble]").last()).toContainText(`Question ${turns + 1}:`);
    await page.waitForTimeout(500);
    if (height > 1000) await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
    const before = await rowIds(page), older = hub.older;
    let step = 1;
    const goOn = async (words?: string) => {
      const [call, result] = exchange(turns + 1, at(turns + 1), ++step, { answer: false }).slice(-2);
      push([...(words ? [{ id: `note-${step}#0`, seq: 0, ts: call!.ts, role: "assistant", kind: "text", text: words } as Row] : []), call!, result!]);
      if (words) await expect(page.locator("[data-chat-scroll]")).toContainText(words.slice(0, 12));
      await page.waitForTimeout(250);
    };
    for (let round = 1; round <= 4; round++) {
      await goOn(Array.from({ length: height / 15 }, (_, line) => `Long note ${round}, line ${line + 1}.`).join("\n\n"));
      if (round % 2) await goOn(); // more steps under the long words, or the short ones at once
      await goOn(`Short note ${round}.`);
      expect([hub.older, await rowIds(page)]).toEqual([older, before]);
    }
  });
}
