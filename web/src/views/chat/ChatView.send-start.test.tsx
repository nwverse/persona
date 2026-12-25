// @vitest-environment jsdom
// Which transcript message is the copy of one sent here, when the hub cannot tie them (an older hub, words typed at the
// computer): never one the chat already held when it was sent. And a copy found by its words alone takes the sending
// bubble, not the send's outcome.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { FakeSocket, SyncHub } from "./sync/fake-hub";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));

const store = await import("../../lib/store");
const { noteClientCompatRefusal, resetClientCompatRefusal, setToken } = await import("../../lib/api");
const outbox = await import("../../lib/outbox");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { resetMessageFeedback } = await import("../../lib/message-send");
const { loadPages } = await import("../../lib/lazy-page");
await import("../../lib/outbox-receipts"); // loaded on demand by a receipt check
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const WORDS = "Continue";
const NOW = Date.parse("2026-01-02T03:05:00Z");
const line = (seq: number, role: "user" | "assistant", text: string, secondsAgo: number, id = `line-${seq}#0`): Item =>
  ({ id, seq, role, kind: "text", text, ts: new Date(NOW - secondsAgo * 1000).toISOString() });
/** The same words, typed at the computer a little before: no client_msg_id. */
const older = line(12, "user", WORDS, 20);
const chat = [line(10, "user", "Summarize the logs", 60), line(11, "assistant", "All checks are green.", 50), older, line(13, "assistant", "Done.", 10)];

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;
let stopRechecks: () => void;
let receipt: () => Response | Promise<Response>;
/** Holds the reads of older pages until it resolves. */
let olderPages: Promise<void> | undefined;
/** Holds every read of the chat until it resolves. */
let firstPage: Promise<void> | undefined;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const noOperation = () => json({ code: "not_found", error: "no such operation" }, 404);
const operation = (state: string, id: string, more: Record<string, unknown> = {}) =>
  json({ id, kind: "message", state, target: { path: `/api/v1/sessions/${MID}/${SID}/messages` }, created_at: new Date().toISOString(), ...more });

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) await act(async () => { await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17); });
}
async function settled(ms = 0) {
  await settle(ms);
  await act(async () => { await vi.dynamicImportSettled(); });
  await settle();
}

/** Opens the chat; `lines` is what the hub holds, `turns` how many turns its newest page carries, `first` what happens
 *  before the chat is on screen. */
async function open(lines: Item[] = chat, turns?: number, first?: () => Promise<void>) {
  hub = new SyncHub({
    name: "send_start", description: "", devices: ["a"], steps: [], end: {},
    chat: { machine_id: MID, session_id: SID },
    start: { hub: { history: "h1", lines, to_seq: lines.at(-1)?.seq ?? 0, interactions: [], session: { state: "idle" }, event_stream: "e1", event_seq: 0, page_turns: turns } },
  }, "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    if (/\/ops\//.test(String(input))) return receipt();
    if (/[?&]before_seq=/.test(String(input))) await olderPages;
    if (/\/items\?/.test(String(input))) await firstPage;
    return hub.fetch(input, init);
  });
  await act(async () => { store.connect(); });
  await settle();
  await first?.();
  await show();
}
async function show() {
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
  await settled(100);
}

/** The page starts again on what the browser kept. */
async function reload() {
  await act(async () => root.unmount());
  store.disconnect();
  store.reset();
  outbox.resetRestoredForTests();
  outbox.resetOutboxClaimsForTests();
  resetMessageFeedback();
  await act(async () => { store.connect(); });
  await settle();
  await show();
}

async function send(text = WORDS) {
  hub.expectSend("send", text);
  const box = host.querySelector<HTMLTextAreaElement>("[data-chat-dock] textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
    box.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click());
  await settle();
  expect(hub.inFlight("messages", "send")).toBe(true);
}
async function retry() {
  const button = [...host.querySelectorAll<HTMLButtonElement>('[data-outbox] [role="alert"] button')].find((b) => b.textContent === t("chat-outboxbubbles.retry"))!;
  await act(async () => button.click());
  await settle();
  expect(hub.inFlight("messages", "send")).toBe(true);
}
async function answer(status: number, body?: unknown) {
  await act(async () => hub.reply({ device: "a", write: "send", status, body }));
  await settled();
}
/** The hub writes `items` to the transcript and pushes them. */
async function write(...items: Item[]) {
  const from = Math.min(hub.truth.toSeq, ...items.map((it) => it.seq - 1));
  hub.apply({ append: items });
  await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items, history: hub.truth.history, from_seq: from, to_seq: hub.truth.toSeq }));
  await settled();
}

const sentId = () => [...hub.opsOf("send")][0];
/** The bubbles of this page's own, not of the transcript. */
const own = () => [...host.querySelectorAll<HTMLElement>("[data-user-bubble]:not([data-items])")].filter((el) => el.textContent?.includes(WORDS));
const drawn = (id: string) => host.querySelector(`[data-user-bubble][data-items="${id}"]`);
const kept = () => Object.keys(localStorage).filter((k) => k.startsWith("outbox-msg:"));
const copy = (seq = 14, id = `copy-${seq}#0`): Item => ({ id, seq, role: "user", kind: "text", text: WORDS, ts: new Date().toISOString() });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(NOW);
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  sessionStorage.clear();
  setToken("tok");
  receipt = noOperation;
  olderPages = firstPage = undefined;
  olderLate = false;
  stopRechecks = outbox.startOutboxRechecks();
  host = document.createElement("div");
  document.body.append(host);
});
afterEach(async () => {
  // a send left open would hold back the next case's: a chat's sends go in order
  if (hub.inFlight("messages", "send")) await answer(200);
  await act(async () => root?.unmount());
  host.remove();
  stopRechecks();
  store.disconnect();
  store.reset();
  outbox.resetRestoredForTests();
  outbox.resetOutboxClaimsForTests();
  resetMessageFeedback();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

describe("a delivered message's bubble goes with its untied copy, though the chat held the same words before", () => {
  it("when the copy is written after it", async () => {
    await open();
    await send();
    await answer(200);
    await write(copy());
    expect(drawn("copy-14#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("when the transcript was replaced since, with other ids and line numbers", async () => {
    await open();
    await send();
    await answer(200);
    const moved = chat.map((it, i) => ({ ...it, id: `moved-${i}#0`, seq: i + 1 }));
    hub.apply({ rewrite: { history: "h2", lines: [...moved, copy(5)], to_seq: 5 } });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [], history: "h2", from_seq: 5, to_seq: 5 }));
    await settled(500);
    expect(drawn("moved-2#0")).not.toBeNull();
    expect(drawn("copy-5#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("when it went on a Retry under the same id", async () => {
    await open();
    await send();
    const first = hub.opsOf("send");
    await act(async () => hub.reply({ device: "a", write: "send", status: 503, body: { error: "restarting" } }));
    for (let i = 0; i < 40 && !host.querySelector('[data-outbox] [role="alert"]'); i++) {
      await settle(4_000);
      if (hub.inFlight("messages", "send")) await act(async () => hub.reply({ device: "a", write: "send", status: 503, body: { error: "restarting" } }));
    }
    await retry();
    expect(hub.opsOf("send")).toEqual(first);
    await answer(200);
    await write({ ...copy(), ts: new Date().toISOString() });
    expect(drawn("copy-14#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("when a reload brought the bubble back", async () => {
    await open();
    await send();
    await answer(200);
    receipt = () => operation("done", sentId());
    await reload();
    await write(copy());
    expect(drawn("copy-14#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("when older messages, one with the same words, were loaded since", async () => {
    let release!: () => void;
    olderPages = new Promise((done) => { release = done; });
    const turn = (seq: number, words: string, secondsAgo: number) => [line(seq, "user", words, secondsAgo), line(seq + 1, "assistant", `Done with ${words}.`, secondsAgo - 1)];
    await open([...turn(6, "Summarize the logs", 60), ...turn(8, WORDS, 50), ...turn(10, "Check the tests", 30), ...turn(12, "Check the docs", 20)], 2);
    expect(drawn("line-10#0")).not.toBeNull();
    expect(drawn("line-8#0")).toBeNull();
    await send();
    await answer(200);
    await act(async () => release());
    await settled(500);
    expect(drawn("line-8#0")).not.toBeNull();
    await write(copy());
    expect(drawn("copy-14#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });
});

/** The bubble says it is not sure, with Check: neither gone nor a failure. */
const unsureShown = () => {
  expect(own()).toHaveLength(1);
  expect(host.querySelector('[data-outbox] [role="alert"]')).toBeNull();
  expect(buttons(host.querySelector("[data-outbox]"))).toContain(t("chat-outboxbubbles.check"));
  expect(buttons(host.querySelector("[data-outbox]"))).not.toContain(t("chat-outboxbubbles.resend"));
};

describe("when the answer was lost, the receipt decides and not the words", () => {
  // the hub's own answer, or the page's tries running out
  const unsure = () => answer(502, { error: "no answer in time", delivered: "unknown" });

  it.each([
    ["is as unsure as the answer", () => operation("unknown", sentId())],
    ["is not in yet", () => operation("pending", sentId())],
    ["cannot be read on this hub", () => new Response("404 page not found", { status: 404 })],
  ])("it shows Check when the receipt %s, and goes once it says delivered", async (_, said) => {
    await open();
    await send();
    await write(copy());
    receipt = said;
    await unsure();
    await settled(500);
    expect(own()).toHaveLength(said().status === 200 && (await said().json()).state === "pending" ? 0 : 1);
    await settled(40_000);
    unsureShown();
    receipt = () => operation("done", sentId(), { model_input: "unconfirmed" });
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settled(500);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("it shows Check when the line that took its bubble turns out to be another message's", async () => {
    await open();
    await send();
    const line = copy();
    await write(line);
    expect(own()).toHaveLength(0);
    await write({ ...line, client_msg_id: "somebody-else" });
    receipt = () => operation("unknown", sentId());
    await unsure();
    await settled(500);
    unsureShown();
  });

  it("it goes when its copy came first, to a page that had not caught up when it was sent", async () => {
    await sendWhileAway();
    await write(copy());
    receipt = () => operation("done", sentId(), { model_input: "unconfirmed" });
    await noAnswer();
    await settled(500);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("it goes when the chat was left and opened again while it was on its way", async () => {
    await open();
    await send();
    receipt = () => operation("pending", sentId());
    await act(async () => root.unmount());
    await show();
    await write(copy());
    receipt = () => operation("done", sentId(), { model_input: "unconfirmed" });
    await noAnswer();
    await settled(500);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("it goes when another page sent it, and its copy was in the chat's first page here", async () => {
    let went: Promise<boolean> | undefined;
    await open(chat, undefined, async () => {
      hub.expectSend("send", WORDS);
      await act(async () => { went = outbox.sendToSession(MID, SID, { text: WORDS }); });
      hub.apply({ append: [copy()] });
    });
    await answer(200);
    expect(await went).toBe(true);
    await settled(61_000);
    expect(drawn("copy-14#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("the page that sent it is not told that it failed, which would offer to send it again", async () => {
    await open();
    hub.expectSend("send", WORDS);
    let went: Promise<boolean> | undefined;
    await act(async () => { went = outbox.sendToSession(MID, SID, { text: WORDS }); });
    await write(copy());
    receipt = () => operation("done", sentId(), { model_input: "read" });
    await unsure();
    expect(await went).toBe(true);
    await settled(500);
    expect(own()).toHaveLength(0);
  });
});

const work = (seq = 14, text = "One more line."): Item => ({ id: `work-${seq}#0`, seq, role: "assistant", kind: "text", text, ts: new Date().toISOString() });
const alert = () => host.querySelector('[data-outbox] [role="alert"]');
const buttons = (within: Element | null) => [...within?.querySelectorAll("button") ?? []].map((b) => b.textContent);
const refused = { error: "refused", delivered: "none" };
/** Answers the send, and each try the page makes by itself after it, as a hub that is away. */
async function noAnswer() {
  for (let i = 0; i < 40 && hub.inFlight("messages", "send"); i++) {
    await act(async () => hub.reply({ device: "a", write: "send", status: 503, body: { error: "restarting" } }));
    await settle(4_000);
  }
}

describe("the same words the chat held when it was sent are never its copy", () => {
  it("at a transcript update while it is on its way, or after the hub took it", async () => {
    await open();
    await send();
    await write(work(14));
    expect(own()).toHaveLength(1);
    await answer(200);
    await write(work(15));
    expect(own()).toHaveLength(1);
    await write(copy(16));
    expect(own()).toHaveLength(0);
  });

  it("so a refusal after an update is a failure with Retry", async () => {
    await open();
    await send();
    await write(work());
    await answer(400, refused);
    expect(alert()?.textContent).toContain("refused");
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
  });

  it("nor when the transcript was replaced and they have another id", async () => {
    await open();
    await send();
    hub.apply({ rewrite: { history: "h2", lines: chat.map((it, i) => ({ ...it, id: `moved-${i}#0`, seq: i + 1 })), to_seq: 4 } });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [], history: "h2", from_seq: 4, to_seq: 4 }));
    await settled(500);
    expect(drawn("moved-2#0")).not.toBeNull();
    expect(own()).toHaveLength(1);
  });

  it("nor after a reload", async () => {
    await open();
    await send();
    await answer(200);
    await reload();
    receipt = () => operation("done", sentId());
    await write(work());
    expect(own()).toHaveLength(1);
  });

  it("nor on a Retry", async () => {
    await open();
    await send();
    await answer(400, refused);
    await retry();
    await write(work());
    expect(own()).toHaveLength(1);
  });
});

// from the composer, and from a failed bubble's Retry (lib/outbox.ts)
describe.each(["composer", "Retry"])("a copy found by its words alone takes the bubble, not the answer (%s)", (from) => {
  async function copiedOnTheWay(taken = copy()) {
    await open();
    await send();
    if (from === "Retry") {
      await answer(400, refused);
      await retry();
    }
    await write(taken);
    expect(own()).toHaveLength(0); // at once, before the answer
  }
  const sentId = () => [...hub.opsOf("send")].at(-1)!;

  it("goes for good once the hub took it", async () => {
    await copiedOnTheWay();
    expect(kept()).toHaveLength(from === "Retry" ? 0 : 1); // kept: a reload now would ask for its receipt
    await answer(200);
    expect(kept()).toEqual([]);
    await write(work(15));
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("comes back as a failure with Retry when the hub says it did not go in", async () => {
    await copiedOnTheWay();
    await answer(400, refused);
    expect(own()).toHaveLength(1);
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
  });

  it("asks for the receipt when the hub gave no answer, and fails with Retry when there is none", async () => {
    await copiedOnTheWay();
    let say!: (r: Response) => void;
    receipt = () => new Promise((done) => { say = done; });
    await noAnswer();
    expect(own()).toHaveLength(0); // its words are in the chat: nothing beside them while the hub is asked
    await act(async () => say(noOperation()));
    await settled();
    expect(alert()?.textContent).toContain(t("lib-outbox.delivery_not_recorded"));
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
    expect(buttons(alert())).not.toContain(t("chat-outboxbubbles.resend"));
    expect(hub.opsOf("send").size).toBe(from === "Retry" ? 2 : 1); // no try of its own under another id
  });

  it.each(["unconfirmed", "read"])("goes quietly when that receipt says it was delivered (%s)", async (model_input) => {
    await copiedOnTheWay({ ...copy(), ts: new Date(Date.now() - 30_000).toISOString() }); // a computer whose clock is behind
    receipt = () => operation("done", sentId(), { model_input });
    await noAnswer();
    await settled(500);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
    await write(work(15));
    expect(own()).toHaveLength(0);
  });

  it("keeps Check, and neither a failure nor Resend, while the receipt cannot be read", async () => {
    await copiedOnTheWay();
    receipt = () => json({ error: "bad gateway" }, 502);
    await noAnswer();
    await settled(500);
    expect(own()).toHaveLength(1);
    expect(alert()).toBeNull();
    expect(host.querySelector('[data-outbox] [role="status"]')?.textContent).toContain(t("lib-outbox.delivery_unknown"));
    const offered = buttons(host.querySelector("[data-outbox]"));
    expect(offered).toContain(t("chat-outboxbubbles.check"));
    expect(offered).not.toContain(t("chat-outboxbubbles.resend"));
    expect(offered).not.toContain(t("chat-outboxbubbles.retry"));
  });

  it("is settled if the hub ties that copy after all, whatever the answer", async () => {
    const taken = copy();
    await copiedOnTheWay(taken);
    await write({ ...taken, client_msg_id: "send" });
    await answer(400, refused);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("but a copy the hub tied to it settles it, whatever the answer", async () => {
    await open();
    await send();
    if (from === "Retry") {
      await answer(400, refused);
      await retry();
    }
    await write({ ...copy(), client_msg_id: "send" });
    expect(own()).toHaveLength(0);
    await answer(400, refused);
    expect(own()).toHaveLength(0);
    expect(alert()).toBeNull();
    expect(kept()).toEqual([]);
  });
});

async function sendWhileAway(text?: string) {
  await open([line(10, "user", "Summarize the logs", 60), line(11, "assistant", "All checks are green.", 50)]);
  await act(async () => hub.drop());
  await settle(5_000);
  await send(text);
  await act(async () => hub.open(hub.waiting[0], false));
}

/** Sends `text` before anything of the chat was read here, and then lets its first page in. */
async function sendBeforeFirstPage(text?: string) {
  const read = holdReads();
  await open(chat, undefined, async () => { hub.fromPage = () => {}; });
  expect(drawn(older.id)).toBeNull();
  await send(text);
  await read();
}
/** The older message comes only with the read after the chat was opened again. */
const hubHeldOlder = () => { olderLate = true; };
let olderLate = false;
/** Sends `text` right after the chat was opened again, on the copy of it the browser kept. */
async function sendOnOpeningAgain(text?: string) {
  if (olderLate) {
    await open(chat.slice(0, 2));
    hub.apply({ append: chat.slice(2) });
  } else await open();
  await act(async () => root.unmount());
  const read = holdReads();
  hub.fromPage = () => {};
  await show();
  await send(text);
  await read();
}
function holdReads() {
  let done!: () => void;
  firstPage = new Promise((ok) => { done = ok; });
  return async () => { await act(async () => done()); await settled(500); };
}
/** The Agent starts on the message: the chat's row says so before its line is here. */
async function works() {
  hub.apply({ session: { state: "working" } });
  await act(async () => hub.push({ type: "sessions", machine_id: MID, sessions: [hub.truth.row(hub.c.chat)] }));
  await settled();
}

describe.each([
  ["before the chat's first page was read here", sendBeforeFirstPage],
  ["while the link was down", sendWhileAway],
  ["right after the chat was opened again", sendOnOpeningAgain],
])("sent %s, and the answer was lost", (_, sent) => {
  const LONG = `${WORDS} with the list below.\n${"One more line of the list.\n".repeat(400)}The end.`;
  const cut = (): Item => ({ ...copy(), text: `${LONG.slice(0, 2_000)}\n…（已截断，共 10000 字节）`, full_size: 10_000 }); // i18n-ignore: the hub's own note where it cut a long text

  it.each([["its line", undefined, copy], ["its long line, cut for the page", LONG, cut]] as const)("goes when %s is there and the receipt says delivered", async (_line, text, line) => {
    await sent(text);
    await works();
    await write(line());
    receipt = () => operation("done", sentId(), { model_input: "unconfirmed" });
    await noAnswer();
    await settled(500);
    expect(drawn("copy-14#0")).not.toBeNull();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it("fails with Retry when its words are there and there is no receipt", async () => {
    await sent();
    await works();
    await write(copy());
    await noAnswer();
    await settled(500);
    expect(alert()?.textContent).toContain(t("lib-outbox.delivery_not_recorded"));
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
  });

  it("fails with Retry at once when its words are nowhere in the chat", async () => {
    await sent("Nobody wrote this before");
    receipt = () => operation("unknown", sentId());
    await noAnswer();
    expect(host.querySelector("[data-outbox]")?.textContent).toContain("Nobody wrote this before");
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
  });
});

describe("a message shown as unsure", () => {
  /** Everything said by the owner, in the order drawn: the transcript's by its line id, this page's own as "unsure". */
  const order = () => [...host.querySelectorAll("[data-user-bubble]")].map((el) => el.getAttribute("data-items") ?? "unsure");
  const said = (seq: number, client_msg_id?: string): Item => ({ id: `later-${seq}#0`, seq, role: "user", kind: "text", text: `Something else ${seq}`, ts: new Date().toISOString(), ...(client_msg_id ? { client_msg_id } : {}) });
  /** Sends the words again; the answer is lost and the receipt stays unsure. `seq`: its untied line. */
  async function sendUnsure(seq: number) {
    receipt = () => operation("unknown", sentId());
    await send();
    await write(copy(seq));
    await unanswered();
  }
  const unanswered = async () => { await answer(502, { error: "no answer in time", delivered: "unknown" }); await settled(500); };

  it("keeps the place it was sent at, below its line and above what came later, and so does the next one", async () => {
    await open();
    await sendUnsure(14);
    expect(order().slice(-2)).toEqual(["copy-14#0", "unsure"]);
    await settle(180_000);
    await write(work(15), said(16));
    expect(order().slice(-3)).toEqual(["copy-14#0", "unsure", "later-16#0"]);
    await settle(180_000);
    await sendUnsure(17);
    await settle(180_000);
    await write(work(18), said(19));
    expect(order().slice(-6)).toEqual(["copy-14#0", "unsure", "later-16#0", "copy-17#0", "unsure", "later-19#0"]);
  });

  it.each(["the box", "a failed bubble's Retry"])("does not pile up at the end with others sent seconds apart from %s, also after a reload", async (from) => {
    await open();
    for (const seq of [14, 15, 16]) {
      if (from === "the box") await sendUnsure(seq);
      else {
        receipt = () => operation("unknown", sentId());
        await send();
        await answer(400, refused);
        await retry();
        await write(copy(seq));
        await unanswered();
      }
      await settle(20_000);
    }
    await write(work(17), said(18));
    const placed = ["copy-14#0", "unsure", "copy-15#0", "unsure", "copy-16#0", "unsure", "later-18#0"];
    expect(order().slice(-7)).toEqual(placed);
    await reload();
    await settled(40_000);
    expect(order().slice(-placed.length)).toEqual(placed);
  });

  it.each(["here, the lines missed", "on another page"])("stands at the end when it failed, not up at older words that look like it (sent %s)", async (from) => {
    const missed = [line(12, "user", WORDS, 100), line(13, "user", "Run the tests", 40)];
    if (from === "on another page") {
      await open([...chat.slice(0, 2), ...missed]);
      hub.expectSend("send", WORDS);
      await act(async () => { void outbox.sendToSession(MID, SID, { text: WORDS }); });
      await settled();
      await answer(400, refused);
    } else {
      await open(chat.slice(0, 2));
      await act(async () => hub.drop());
      await settle(5_000);
      await send();
      await act(async () => hub.open(hub.waiting[0], false));
      await write(...missed);
      await noAnswer();
      await settled(500);
    }
    expect(buttons(host.querySelector('[data-outbox] [role="alert"]'))).toContain(t("chat-outboxbubbles.retry"));
    expect(order().slice(-3)).toEqual(["line-12#0", "line-13#0", "unsure"]);
  });

  it("is not hidden while the browser says it is offline, though the link works", async () => {
    await open();
    const says = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
    await send();
    await write(copy());
    await unanswered();
    const shown = own().length;
    says.mockRestore();
    expect(shown).toBe(1);
  });

  it("is not hidden once the hub says this page is too old, which asks nothing any more", async () => {
    await open();
    await send();
    await write(copy());
    noteClientCompatRefusal("app_too_old");
    await unanswered();
    const shown = own().length;
    resetClientCompatRefusal();
    expect(shown).toBe(1);
  });

  it("is not hidden while the link is down and nothing can be asked", async () => {
    await open();
    await send();
    await write(copy());
    receipt = () => new Promise(() => {});
    await unanswered();
    expect(own()).toHaveLength(0); // being asked
    await act(async () => hub.drop());
    await settle(5_000);
    expect(own()).toHaveLength(1);
    expect(host.querySelector("[data-outbox]")?.textContent).toContain(t("chat-outboxbubbles.confirming"));
  });

  it("can be deleted, and does not come back with a reload or its receipt", async () => {
    await open();
    await sendUnsure(14);
    const remove = [...host.querySelectorAll<HTMLButtonElement>("[data-outbox] button")].find((b) => b.textContent === t("chat-outboxbubbles.delete"))!;
    await act(async () => remove.click());
    await settled();
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settled(500);
    await reload();
    await write(work(15));
    await settled(500);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });

  it.each(["is answered", "is lost"])("is never seen, not for a moment, where the hub ties the line and the answer %s", async (end) => {
    const seen: string[] = [];
    const watch = new MutationObserver(() => { for (const el of host.querySelectorAll("[data-outbox]")) seen.push(el.textContent ?? ""); });
    watch.observe(host, { subtree: true, childList: true, characterData: true, attributes: true });
    receipt = () => operation("unknown", sentId());
    await open();
    await send();
    expect(own()).toHaveLength(1);
    await write({ ...copy(), client_msg_id: "send" });
    await works();
    if (end === "is answered") await answer(200);
    else await unanswered();
    await write(work(15));
    await settled(61_000);
    watch.disconnect();
    expect(seen).toEqual([]);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });
});

describe("a message that only looks like the lost one does not end it when the receipt is unsure too", () => {
  it.each([
    ["before the chat's first page was read here", sendBeforeFirstPage],
    ["right after the chat was opened again", sendOnOpeningAgain],
    ["while the link was down", async () => { await sendWhileAway(); await write(older); }],
  ])("the same words from before the send, which was made %s", async (_, sent) => {
    if (sent === sendOnOpeningAgain) hubHeldOlder();
    await sent();
    receipt = () => operation("unknown", sentId());
    await noAnswer();
    await settled(500);
    expect(drawn(older.id)).not.toBeNull();
    unsureShown();
  });

  it.each(["here, before the lines missed meanwhile were read", "on another page"])("the same words from before a send made %s", async (from) => {
    await open(chat.slice(0, 2));
    await act(async () => hub.drop());
    await settle(5_000);
    await act(async () => hub.open(hub.waiting.at(-1)!, false));
    if (from === "on another page") {
      hub.expectSend("send", WORDS);
      await act(async () => { void outbox.sendToSession(MID, SID, { text: WORDS }); });
      await settle();
    } else await send();
    await write(older);
    expect(own()).toHaveLength(0); // it takes the bubble, as it did
    receipt = () => operation("unknown", sentId());
    await noAnswer();
    await settled(500);
    unsureShown();
  });

  it.each(["taken by the hub just before", "waiting in the outbox"])("the copy of an equal send, %s", async (first) => {
    await open([line(10, "user", "Summarize the logs", 60), line(11, "assistant", "All checks are green.", 50)]);
    await send();
    receipt = () => operation("done", sentId(), { model_input: "unconfirmed" });
    await answer(200);
    if (first === "waiting in the outbox") await settled(61_000);
    await act(async () => hub.drop());
    await settle(5_000);
    await send();
    await act(async () => hub.open(hub.waiting.at(-1)!, false));
    await works();
    await write(copy(14)); // the first one's
    expect(own()).toHaveLength(1);
    receipt = () => operation("unknown", sentId());
    await noAnswer();
    await settled(500);
    expect(own()).toHaveLength(1);
    expect(kept()).toHaveLength(1);
  });
});

describe("sent while the page had not caught up with the chat, words count once the hub answered", () => {
  it("so an earlier message this page only now reads leaves the bubble and its failure", async () => {
    await sendWhileAway();
    await write(older); // typed at the computer before the send
    expect(drawn(older.id)).not.toBeNull();
    expect(own()).toHaveLength(1);
    await answer(400, refused);
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
  });

  it("nor hides a lost send: without a receipt it fails with Retry", async () => {
    await sendWhileAway();
    await write(older);
    await noAnswer();
    await settled(500);
    expect(alert()?.textContent).toContain(t("lib-outbox.delivery_not_recorded"));
    expect(buttons(alert())).toContain(t("chat-outboxbubbles.retry"));
  });

  it("and its own copy, here before the answer, takes the bubble with it", async () => {
    await sendWhileAway();
    await write(copy());
    expect(own()).toHaveLength(1);
    await answer(200);
    expect(own()).toHaveLength(0);
    expect(kept()).toEqual([]);
  });
});
