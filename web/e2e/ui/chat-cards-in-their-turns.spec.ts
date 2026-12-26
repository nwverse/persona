import type { Item } from "../../src/lib/types";
import type { Todo } from "../../src/lib/todos";
import { AT, MACHINE, MAIN_ID, MAIN_SESSION, expect, test } from "./fixtures/mock-hub";

// A task or plan card stays in the turn it was made in. A hub that counts its cards (#42129) gives each new one a number
// and no row to belong after; the page once put those after the newest message, and hid them while a turn went on.

const at = (minute: number, second = 0) => new Date(Date.parse(AT) + (minute * 60 + second) * 1000).toISOString();
const ask = (n: number): Item => ({ id: `u${n}#0`, seq: 5000 + n * 2, role: "user", kind: "text", text: `Question ${n}`, ts: at(n) } as Item);
const answer = (n: number): Item => ({ id: `a${n}#0`, seq: 5001 + n * 2, role: "assistant", kind: "text", text: `Answer ${n}.`, ts: at(n, 20) } as Item);

for (const [hub, counts] of [["a hub that counts its cards", true], ["an older hub", false]] as const) test(`task and plan cards stay in their turns, from ${hub}`, async ({ openApp, page }) => {
  const count = (n: number) => (counts ? { causal_seq: n, causal_epoch: 1 } : {});
  const plan = { id: "plan_2", conversation: MAIN_ID, state: "open", created_at: at(2, 10), updated_at: at(2, 10), tasks: [{ title: "Plan 2!", prompt: "", machine: MACHINE.id, cwd: "/demo/project" }] };
  const cards = [
    { id: "task1", conversation: MAIN_ID, at: at(1, 10), kind: "task", ref: "todo_1", body: { title: "Task 1!" }, ...count(1) },
    { id: "plan2", conversation: MAIN_ID, at: at(2, 10), kind: "plan", ref: "plan_2", ...count(2) },
    { id: "task3", conversation: MAIN_ID, at: at(3, 10), kind: "task", ref: "todo_3", body: { title: "Task 3!" }, ...count(3) },
  ];
  const todo = (n: number) => ({ id: `todo_${n}`, title: `Task ${n}!`, manager: "assistant", origin: MAIN_ID, created_at: at(n), updated_at: at(n), phase: "working", agents: [] }) as unknown as Todo;
  let items = [1, 2, 3, 4].flatMap((n) => [ask(n), answer(n)]);
  let push!: (message: Record<string, unknown>) => void;
  await openApp({
    path: `/persona/${MAIN_ID}`, todos: [todo(1), todo(3)], viewport: { width: 1100, height: 1500 },
    onSocketMessage: (_message, send) => { push = send; },
    api: ({ path, search }) => {
      if (path.endsWith("/feed")) return { body: { items: new URLSearchParams(search).has("since") ? [] : cards, plans: { plan_2: plan }, task_cards: [] } };
      if (path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` && !new URLSearchParams(search).has("user_inputs")) return { body: { items, history: "one", to_seq: items.at(-1)!.seq, has_more: false } };
      return undefined;
    },
  });
  const chat = page.locator("[data-chat-scroll]");
  const order = async () => [...(await chat.innerText()).matchAll(/Question \d|Task \d!|Plan \d!/g)].map(([words]) => words[0].toLowerCase() + words.match(/\d/)![0]).filter((one, i, all) => one !== all[i - 1]).join(" ");
  const send = (row: Item) => {
    const from = items.at(-1)!.seq;
    items = [...items, row];
    push({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "one", from_seq: from, to_seq: row.seq, items: [row] });
  };
  const state = (now: string) => push({ type: "sessions", machine_id: MACHINE.id, sessions: [{ ...MAIN_SESSION, state: now, status: now }] });
  const shot = async (name: string) => { if (process.env.PERSONA_UI_E2E_SHOTS) await page.screenshot({ path: `${process.env.PERSONA_UI_E2E_SHOTS}/${counts ? "counted" : "older"}-${name}.png` }); };

  await expect.poll(order, { message: "opened" }).toBe("q1 t1 q2 p2 q3 t3 q4");
  await shot("opened");
  state("working");
  send(ask(5));
  push({ type: "delta", machine_id: MACHINE.id, session_id: MAIN_ID, text: "Let me see." });
  await expect(chat).toContainText("Let me see.");
  expect(await order(), "while the next turn goes on").toBe("q1 t1 q2 p2 q3 t3 q4 q5");
  await shot("answering");
  send(answer(5));
  push({ type: "stream_end", machine_id: MACHINE.id, session_id: MAIN_ID });
  state("idle");
  await expect(chat).toContainText("Answer 5.");
  await page.waitForTimeout(500);
  expect(await order(), "when it is done").toBe("q1 t1 q2 p2 q3 t3 q4 q5");
  await shot("answered");
});
