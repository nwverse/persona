// @vitest-environment jsdom
// lib/feed.ts feedItemDrawn says which feed items draw nothing in the chat. It has to agree with what FeedLineView draws: a
// card it does not know of would have no place until it is measured, and a day it is alone on no day line.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import type { FeedItem, TaskPlan } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";

const feed = vi.hoisted(() => ({ plans: {} as Record<string, unknown>, later: {} as Record<string, boolean> }));
vi.mock("../../lib/feed", async (orig) => {
  const real = await orig<typeof import("../../lib/feed")>();
  return { ...real, useFeed: (select: (s: never) => unknown) => select({ ...real.getFeedState(), ...feed } as never) };
});
vi.mock("../../ui/AssistantCard", async (orig) => ({ ...(await orig<typeof import("../../ui/AssistantCard")>()), LiveCard: () => <div>live</div> }));
vi.mock("./MessageDraft", () => ({ default: () => <div>message</div> }));
vi.mock("./HandoffCard", async (orig) => ({ ...(await orig<typeof import("./HandoffCard")>()), HandoffCard: () => <div>suggestion</div> }));

import { displayLines, feedItemDrawn } from "../../lib/feed";
import type { ChatLine } from "../../lib/turns";
import { FeedLineView } from "./Tasks";

beforeAll(() => loadPages(), 60_000);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement, root: Root;
beforeEach(() => {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const at = new Date().toISOString();
const item = (kind: string, body: Record<string, unknown> = {}, ref: string | undefined = "r1"): FeedItem => ({ id: `i-${kind}`, conversation: "c1", kind, ref, at, body }) as FeedItem;
const plan = (state: string, todo?: string, conversation = "c1"): TaskPlan => ({ id: "p1", conversation, state, tasks: [{ title: "Check the build", prompt: "", machine: "box", cwd: "/w", todo_id: todo }] }) as TaskPlan;

it.each<[string, boolean, FeedItem, { plans?: Record<string, TaskPlan>; later?: Record<string, boolean> }?]>([
  ["a receipt", false, item("receipt")],
  ["a review", false, item("review")],
  ["an Agent's report", false, item("report")],
  ["a plan in the store", true, item("plan", {}, "p1"), { plans: { p1: plan("open") } }],
  ["a plan the item carries", true, item("plan", { plan: plan("started", "t1") }, "p1")],
  ["a plan nobody has", false, item("plan", {}, "p1")],
  ["a task of its own", true, item("task", {}, "t1")],
  ["a task a plan lists", false, item("task", {}, "t1"), { plans: { p1: plan("started", "t1") } }],
  ["a task another conversation's plan lists", true, item("task", {}, "t1"), { plans: { p1: plan("started", "t1", "c2") } }],
  ["a task handed over, listed by a plan", true, item("task", { reason: "handover" }, "t1"), { plans: { p1: plan("started", "t1") } }],
  ["a draft", false, item("message", { text: "Hello" })],
  ["a sent message", true, item("message", { text: "Hello", sent_at: at, sent: "Hello" })],
  ["a message handled elsewhere", true, item("message", { text: "Hello", filed_at: at })],
  ["a sent message put off", false, item("message", { text: "Hello", sent_at: at }), { later: { "i-message": true } }],
  ["a notice", true, item("notice", { text: "The computer is back." })],
  ["a notice without words", false, item("notice", { text: " " })],
  ["a live card", true, item("view")],
  ["a live card without an id", false, item("view", {}, "")],
  ["a suggestion", true, item("inbox_suggestion")],
  ["a suggestion without an id", false, item("inbox_suggestion", {}, "")],
])("%s: drawn %s", async (_name, drawn, it, state = {}) => {
  feed.plans = state.plans ?? {};
  feed.later = state.later ?? {};
  await act(async () => root.render(<FeedLineView item={it} simplified />));
  await act(async () => { await new Promise((done) => setTimeout(done, 50)); }); // what loads with its first card
  await vi.waitFor(async () => {
    await act(async () => { await Promise.resolve(); });
    expect(host.childNodes.length > 0, host.innerHTML.slice(0, 200)).toBe(drawn);
  });
  expect(feedItemDrawn(it, state.plans, state.later)).toBe(drawn);
});

it("names a day only over a line that draws something", () => {
  const draft = (id: string, at: string): FeedItem => ({ id, conversation: "c", kind: "message", ref: id, at }); // not sent: its card is elsewhere
  const notice = (id: string, at: string): FeedItem => ({ id, conversation: "c", kind: "notice", at, body: { text: "Good morning" } });
  const days = (items: FeedItem[], drawn?: object, lines: ChatLine[] = []) => displayLines(lines, items, undefined, { drawn }).map((l) => (l.kind === "day" ? l.id.slice(4) : l.id));
  const feedOf = [draft("r1", "2026-12-01T08:00:00Z"), draft("r2", "2026-12-02T08:00:00Z"), notice("w", "2026-12-02T09:00:00Z"), draft("r3", "2026-12-03T08:00:00Z")];
  expect(days(feedOf, {}).filter((id) => id.startsWith("2026"))).toEqual(["2026-12-02"]);
  expect(days(feedOf, {}).indexOf("2026-12-02")).toBe(days(feedOf, {}).findIndex((id) => id.includes("w")) - 1);
  expect(days(feedOf).filter((id) => id.startsWith("2026"))).toHaveLength(3); // nobody said what is drawn
});
