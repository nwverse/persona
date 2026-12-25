// @vitest-environment jsdom
// What a message sent from here shows once its send has an outcome, whatever else the chat holds (#41269). The answer
// and the hub's receipt decide; the same words in the chat, in a line the hub did not tie to it, only stand in for its
// bubble while it is on its way, and settle it once the hub says it went in.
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
const { setToken } = await import("../../lib/api");
const outbox = await import("../../lib/outbox");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { resetMessageFeedback } = await import("../../lib/message-send");
const { chooseManager } = await import("../../lib/manager-choice");
const { loadPages } = await import("../../lib/lazy-page");
await import("../../lib/outbox-receipts"); // loaded on demand by a receipt check
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1", SID = "s1", WORDS = "Continue";
const NOW = Date.parse("2026-01-02T03:05:00Z");
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const line = (seq: number, role: "user" | "assistant", text: string, secondsAgo = 0, more: Partial<Item> = {}): Item =>
  ({ id: `line-${seq}#0`, seq, role, kind: "text", text, ts: new Date(Date.now() - secondsAgo * 1000).toISOString(), ...more });

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;
let stopRechecks: () => void;
let receipt: (id: string) => Response | Promise<Response>;
let asked: string[];
let firstPage: Promise<void> | undefined;
let seq: number;

async function settled(ms = 0) {
  const tick = async (first: number) => { for (let i = 0; i < 4; i++) await act(async () => { await vi.advanceTimersByTimeAsync(i ? 17 : first); }); };
  await tick(ms);
  await act(async () => { await vi.dynamicImportSettled(); });
  await tick(0);
}
async function show() {
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
  await settled(100);
}
async function open(older = false) {
  const lines = [line(10, "user", "Summarize the logs", 60), line(11, "assistant", "All checks are green.", 50),
    ...(older ? [line(12, "user", WORDS, 20), line(13, "assistant", "Done.", 10)] : [])];
  hub = new SyncHub({
    name: "send_outcome", description: "", devices: ["a"], steps: [], end: {}, chat: { machine_id: MID, session_id: SID },
    start: { hub: { history: "h1", lines, to_seq: lines.at(-1)!.seq, interactions: [], session: { state: "idle" }, event_stream: "e1", event_seq: 0 } },
  }, "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const op = /\/ops\/([^/?]+)/.exec(String(input));
    if (op) { asked.push(op[1]); return receipt(op[1]); }
    if (/\/items\?/.test(String(input))) await firstPage;
    return hub.fetch(input, init);
  });
  await act(async () => { store.connect(); });
  await settled();
  await show();
}
/** The page starts again on what the browser kept. */
async function reload() {
  await act(async () => root.unmount());
  store.disconnect();
  store.reset();
  outbox.resetRestoredForTests();
  resetMessageFeedback();
  await act(async () => { store.connect(); });
  await settled();
  await show();
  await settled(1_000);
}
const onItsWay = () => hub.inFlight("messages", "send");
async function send() {
  hub.expectSend("send", WORDS);
  const box = host.querySelector<HTMLTextAreaElement>("[data-chat-dock] textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, WORDS);
    box.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click());
  await settled();
  expect(onItsWay()).toBe(true);
}
let went: Promise<boolean> | undefined;
async function sendFromAnotherPage() {
  hub.expectSend("send", WORDS);
  await act(async () => { went = outbox.sendToSession(MID, SID, { text: WORDS }); });
  await settled();
}
const button = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("[data-outbox] button")].find((b) => b.textContent === label)!;
async function press(label: string) {
  await act(async () => button(label).click());
  await settled();
}
async function write(item: Item) {
  hub.apply({ append: [item] });
  await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [item], history: hub.truth.history, from_seq: item.seq - 1, to_seq: hub.truth.toSeq }));
  await settled();
}
const words = (more: Partial<Item> = {}) => write(line(seq++, "user", WORDS, 0, more));
const sentId = () => [...hub.opsOf("send")].at(-1)!;

const ANSWERS = {
  taken: { status: 200 },
  refused: { status: 400, body: { error: "refused", delivered: "none" } },
  unsure: { status: 502, body: { error: "no answer in time", delivered: "unknown" } },
  held: { status: 409, body: { error: "held", delivered: "unknown", code: "peer_held" } },
  "waits for ultracode": { status: 409, body: { error: "ultracode queued", delivered: "none", code: "ultracode_pending" } },
  dropped: { cut: true },
  down: { status: 503, body: { error: "restarting" } },
};
type Answer = keyof typeof ANSWERS;
/** Answers the send, and the tries the page makes by itself after no answer. */
async function answer(how: Answer) {
  for (let i = 0; i < 40 && onItsWay(); i++) {
    await act(async () => hub.reply({ device: "a", write: "send", ...ANSWERS[how] }));
    await settled(onItsWay() || how === "dropped" || how === "down" ? 4_000 : 0);
  }
  await settled(500);
}
const operation = (id: string, state: string, more: Record<string, unknown> = {}) =>
  json({ id, kind: "message", state, target: { path: `/api/v1/sessions/${MID}/${SID}/messages` }, created_at: new Date().toISOString(), ...more });
const RECEIPTS = {
  "went in": (id: string) => operation(id, "done"),
  read: (id: string) => operation(id, "unknown", { model_input: "read" }),
  "no such send": () => json({ code: "not_found", error: "no such operation" }, 404),
  "not sure": (id: string) => operation(id, "unknown", { terminal: true }), // as the hub marks one it will not change
  "cannot be read": () => json({ error: "bad gateway" }, 500),
};
type Receipt = keyof typeof RECEIPTS;

/** The bubbles of this page's own sends with these words, by what they say and offer. */
const LOST = "Not sent, Retry", UNSURE = "not sure, Check", HELD = "waits for approval, Check", WAITS = "delivered, Check";
function shown(): string[] {
  return [...host.querySelectorAll<HTMLElement>("[data-user-bubble]:not([data-items])")].filter((el) => el.textContent?.includes(WORDS)).map((el) => {
    const row = el.closest("[data-outbox]")?.querySelector('[role="alert"], [role="status"]');
    if (!row) return "sending";
    const offers = [...row.querySelectorAll("button")].map((b) => b.textContent);
    const says = row.getAttribute("role") === "alert" ? "Not sent" : row.textContent!.includes(t("lib-outbox.held_on_computer")) ? "waits for approval"
      : row.textContent!.includes(t("lib-outbox.delivery_unknown")) ? "not sure" : "delivered";
    return [says, ...["retry", "check"].filter((k) => offers.includes(t(`chat-outboxbubbles.${k as "retry" | "check"}`))).map((k) => k === "retry" ? "Retry" : "Check")].join(", ");
  });
}
const reason = () => host.querySelector('[data-outbox] [role="alert"]')?.textContent;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(NOW);
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  sessionStorage.clear();
  setToken("tok");
  receipt = RECEIPTS["no such send"];
  asked = [];
  firstPage = went = undefined;
  seq = 14;
  stopRechecks = outbox.startOutboxRechecks();
  host = document.createElement("div");
  document.body.append(host);
});
afterEach(async () => {
  if (onItsWay()) await answer("taken"); // a chat's sends go in order: one left open would hold back the next case's
  await act(async () => root.unmount());
  host.remove();
  stopRechecks();
  chooseManager(null);
  store.disconnect();
  store.reset();
  outbox.resetRestoredForTests();
  resetMessageFeedback();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

/** Where the chat has the same words, in a line the hub did not tie: nowhere, from just before the send, written while
 *  it was on its way, or only after its answer. */
type Where = "nowhere" | "before" | "during" | "after";
const PLACES: Where[] = ["nowhere", "before", "during", "after"];

describe("the answer and the receipt say what a sent message shows, not the same words in the chat", () => {
  const table: [Answer, Receipt, Partial<Record<Where, string>> | string][] = [
    ["refused", "no such send", LOST],
    ["unsure", "no such send", LOST],
    ["unsure", "not sure", UNSURE],
    ["unsure", "cannot be read", UNSURE],
    ["held", "not sure", HELD],
    ["dropped", "no such send", LOST],
    ["dropped", "cannot be read", LOST],
    ["down", "not sure", LOST],
    // it went in: the words can be its own, so its bubble goes with them, and without them it waits for its line
    ["unsure", "went in", { nowhere: WAITS, during: "", after: "" }],
    ["dropped", "went in", { nowhere: WAITS, during: "", after: "" }],
    ["taken", "went in", { nowhere: WAITS, during: "", after: "" }],
    ["unsure", "read", ""],
    ["down", "read", ""],
  ];
  const rows = table.flatMap(([a, r, want]) => PLACES.flatMap((w) => {
    const says = typeof want === "string" ? want : want[w];
    return says === undefined ? [] : [[a, r, w, says] as const];
  }));
  it.each(rows)("%s, receipt: %s, the same words: %s → %s", async (how, said, where, want) => {
    await open(where === "before");
    await send();
    receipt = RECEIPTS[said];
    if (where === "during") await words();
    else await write(line(seq++, "assistant", "One more line."));
    await answer(how);
    if (where === "after") await words();
    await settled(75_000);
    expect(shown()).toEqual(want ? [want] : []);
    await reload();
    expect(shown()).toEqual(want ? [want] : []);
  });
});

it("holds for any mix of when it was sent, its answer, its receipt and the words around it", async () => {
  let state = 41_269; // a fixed seed: the same mixes every run
  const pick = <T,>(of: readonly T[]) => of[(state = (state * 1_103_515_245 + 12_345) % 2_147_483_648) % of.length];
  for (let i = 0; i < 40; i++) {
    const how = pick((Object.keys(ANSWERS) as Answer[]).filter((a) => a !== "waits for ultracode")), said = pick(Object.keys(RECEIPTS) as Receipt[]), where = pick(PLACES);
    const when = pick(["caught up", "first page not read", "from another page", "by Retry", "an equal one before it"] as const);
    const mix = `${i}: ${when}, ${how}, receipt: ${said}, the same words: ${where}`;
    let arrive: (() => void) | undefined;
    if (when === "first page not read") firstPage = new Promise((ok) => { arrive = ok; });
    receipt = RECEIPTS["no such send"];
    await open(where === "before");
    if (when === "from another page") await sendFromAnotherPage();
    else await send();
    if (when === "by Retry") { await answer("refused"); await press(t("chat-outboxbubbles.retry")); }
    if (when === "an equal one before it") { await answer("taken"); await send(); await words(); }
    receipt = RECEIPTS[said];
    if (arrive) { firstPage = undefined; await act(async () => arrive!()); await settled(500); }
    if (where === "during") await words();
    await answer(how);
    if (where === "after") await words();
    const wentIn = how !== "refused" && (how === "taken" || said === "went in" || said === "read");
    const says = shown();
    if (wentIn) expect(says.every((s) => s === "sending" || s === WAITS), `${mix} → ${says}`).toBe(true);
    else expect(says, mix).toEqual([how === "held" ? HELD : how === "unsure" && said !== "no such send" ? UNSURE : LOST]);
    // a fresh browser for the next mix
    await act(async () => root.unmount());
    store.disconnect(); store.reset(); outbox.resetRestoredForTests(); resetMessageFeedback(); resetStalePullsForTests(); localStorage.clear(); sessionStorage.clear(); setToken("tok"); seq = 14;
  }
  await open();
}, 60_000);

describe("words found while a message was on its way", () => {
  it("give its line back when the hub says whose it is", async () => {
    await open();
    await send();
    await words();
    expect(shown()).toEqual([]);
    await write(line(14, "user", WORDS, 0, { client_msg_id: "somebody-else" }));
    receipt = RECEIPTS["not sure"];
    await answer("unsure");
    expect(shown()).toEqual([UNSURE]);
    await words({ client_msg_id: sentId() });
    expect(shown()).toEqual([]);
  });

  it("keep it in this browser until its answer, so a reload in between asks for its receipt", async () => {
    await open();
    await sendFromAnotherPage();
    await words();
    expect(shown()).toEqual([]);
    receipt = RECEIPTS["no such send"];
    await reload();
    expect(shown()).toEqual([LOST]);
  });

  it("stay its words through a Retry under the same id, which the hub answers without a new line", async () => {
    await open();
    await send();
    await words();
    receipt = RECEIPTS["not sure"];
    await answer("dropped");
    expect(shown()).toEqual([LOST]);
    await press(t("chat-outboxbubbles.retry"));
    await answer("taken");
    await settled(75_000);
    expect(shown()).toEqual([]);
  });

  it.each([["went in", true], ["not sure", true], ["no such send", false]] as const)("have the page that sent it told it failed only when the hub says so (receipt: %s)", async (said, ok) => {
    await open();
    await sendFromAnotherPage();
    await words();
    receipt = RECEIPTS[said];
    await answer("unsure");
    expect(await went).toBe(ok);
  });
});

describe("who keeps a message's id, a line or a page", () => {
  it("a Retry by its id sends nothing once its receipt said it went in", async () => {
    await open();
    let id = "";
    hub.expectSend("send", WORDS);
    await act(async () => { const kept = outbox.queueToSession(MID, SID, { text: WORDS }); id = kept.id; went = kept.sent; });
    receipt = () => Promise.reject(new TypeError("Failed to fetch"));
    await answer("dropped");
    expect(await went).toBe(false);
    receipt = RECEIPTS.read;
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    expect(shown()).toEqual([]);
    const again = outbox.retryOutboxEntry(MID, SID, id);
    expect(again.id).toBe(id);
    expect(await again.sent).toBe(true);
    expect(onItsWay()).toBe(false);
    expect(hub.opsOf("send").size).toBe(1);
  });

  it("the older of two equal sends has the line, though the newer one is kept elsewhere and refused", async () => {
    await open();
    await send();
    await answer("taken");
    await settled(1_000);
    await sendFromAnotherPage();
    await words(); // the composer's
    expect(shown()).toEqual(["sending"]);
    await answer("refused");
    await settled(75_000);
    expect(shown()).toEqual([LOST]);
  });

  it("a refused send gives back the line it stood behind, to the equal one it answers", async () => {
    await open();
    await sendFromAnotherPage();
    await words(); // typed at the computer, or the next one's
    await answer("refused");
    expect(shown()).toEqual([LOST]);
    await send();
    await answer("taken");
    await write(line(seq++, "assistant", "On it."));
    expect(shown()).toEqual([LOST]);
  });

  it.each(["the composer", "another page"])("a send from %s shows how it ended though another assistant was chosen meanwhile", async (from) => {
    await open();
    if (from === "the composer") await send();
    else await sendFromAnotherPage();
    await words();
    expect(shown()).toEqual([]);
    await act(async () => chooseManager("other"));
    await settled();
    await answer("refused");
    expect(shown()).toEqual([LOST]);
  });

  it.each([["before", true], ["after", false]] as const)("nor is one left sending whose untied line comes %s the answer nobody here heard", async (_, early) => {
    await open();
    await send();
    await act(async () => chooseManager("other"));
    await settled();
    receipt = RECEIPTS["went in"];
    if (early) await words();
    await answer("taken");
    if (!early) await words();
    await settled(1_000);
    expect(shown()).toEqual([]);
  });

  it("one of the account that was signed in before goes from the chat, and is not kept as the new one's", async () => {
    await open();
    await send();
    await act(async () => setToken("another"));
    await settled();
    await words();
    await answer("refused");
    expect(shown()).toEqual([]);
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
  });

  it("one settles in both views of its chat", async () => {
    await open();
    await send();
    await answer("taken");
    const side = document.createElement("div");
    document.body.append(side);
    const second = createRoot(side);
    await act(async () => second.render(<ChatView mid={MID} sid={SID} />));
    await settled(100);
    await write(line(seq++, "assistant", "On it."));
    await words();
    await settled(75_000);
    const left = [...document.querySelectorAll("[data-user-bubble]:not([data-items])")].filter((el) => el.textContent?.includes(WORDS));
    await act(async () => second.unmount());
    side.remove();
    expect(left).toHaveLength(0);
  });

  it("a cancelled one takes no line of the equal ones after it", async () => {
    await open();
    await send();
    receipt = (id) => operation(id, "done", { model_input: "cancelled" });
    await answer("unsure");
    receipt = RECEIPTS["went in"];
    for (let i = 0; i < 2; i++) { await send(); await answer("taken"); await words(); }
    await settled(75_000);
    expect(host.querySelectorAll("[data-outbox]")).toHaveLength(1);
    expect(host.querySelector("[data-outbox]")!.textContent).toContain(t("lib-outbox.cancelled"));
  });

  it("nothing is left of one the hub took while its chat was closed", async () => {
    await open();
    await send();
    await words();
    await act(async () => root.unmount());
    await answer("taken");
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
    expect(Object.keys(localStorage).filter((k) => k.startsWith("outbox-msg:"))).toEqual([]);
    await show();
    expect(shown()).toEqual([]);
  });

  it("one held back for an ultracode change is still there while it waits", async () => {
    await open();
    await send();
    await words();
    await answer("waits for ultracode");
    expect(shown()).toEqual(["sending"]);
    await words();
    expect(shown()).toEqual(["sending"]);
  });

  it("a line signed Persona settles one held for approval only on Check, and only when the hub could no longer tie it", async () => {
    await open();
    await send();
    receipt = RECEIPTS["not sure"];
    await answer("held");
    await words({ from: "Persona" }); // within the two hours: the hub would have tied its own
    await press(t("chat-outboxbubbles.check"));
    expect(shown()).toEqual([HELD]);
    await settled(3 * 3_600_000);
    await words({ from: "Persona" });
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settled(500);
    expect(shown()).toEqual([HELD]);
    await press(t("chat-outboxbubbles.check"));
    expect(shown()).toEqual([]);
  });
});

// the four ways the version of 2026-12-25 was worse than what it replaced
describe("the same words in the chat take nothing from what a failed send says", () => {
  it("one held on the computer still says it waits for approval there", async () => {
    await open();
    await send();
    await words();
    receipt = RECEIPTS["not sure"];
    await answer("held");
    expect(shown()).toEqual([HELD]);
  });

  it.each([["no such send"], ["not sure"]] as const)("the second of two equal ones shows its failure at once, with Retry (receipt: %s)", async (said) => {
    await open();
    await send();
    await answer("taken");
    await send();
    await words(); // the first one's
    expect(shown()).toEqual(["sending"]);
    let say!: () => void;
    receipt = (id) => new Promise((done) => { say = () => done(RECEIPTS[said](id)); });
    await answer("dropped");
    expect(shown()).toEqual([LOST]); // while the receipt is on its way
    await act(async () => say());
    await settled();
    expect(shown()).toEqual([LOST]);
  });

  it("one in doubt stays below what was there before it when the computer's clock is ahead", async () => {
    await open();
    await write(line(seq++, "user", "Run the tests", -90));
    await write(line(seq++, "assistant", "They pass.", -90));
    await send();
    await words({ ts: new Date(Date.now() + 90_000).toISOString() });
    receipt = RECEIPTS["not sure"];
    await answer("unsure");
    const order = [...host.querySelectorAll("[data-user-bubble]")].map((el) => el.getAttribute("data-items") ?? "unsure");
    expect(order).toEqual(["line-10#0", "line-14#0", "line-16#0", "unsure"]);
  });
});

describe("a send the hub never answered", () => {
  it("says it could not connect, with Retry and nothing turning, until the hub says it has no such send", async () => {
    await open();
    await send();
    receipt = () => Promise.reject(new TypeError("Failed to fetch"));
    await answer("dropped");
    await settled(60_000);
    expect(shown()).toEqual([LOST]);
    expect(reason()).toContain(t("lib-api.cant_reach_hub"));
    expect(host.querySelector('[data-outbox] [aria-busy="true"]')).toBeNull();
    receipt = RECEIPTS["no such send"];
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    expect(shown()).toEqual([LOST]);
    expect(reason()).toContain(t("lib-outbox.delivery_not_recorded"));
  });

  it("is asked about once the hub answers, not again on every return to the page, and again after another try", async () => {
    await open();
    await send();
    receipt = RECEIPTS["not sure"];
    await answer("dropped");
    expect(asked).toHaveLength(1);
    for (let i = 0; i < 3; i++) { await act(async () => window.dispatchEvent(new Event("focus"))); await settled(500); }
    expect(asked).toHaveLength(1);
    await press(t("chat-outboxbubbles.retry"));
    await answer("dropped");
    expect(asked).toHaveLength(2);
  });

  it("is asked about less and less often while its receipt cannot be read, and at once when the link is back", async () => {
    await open();
    await send();
    receipt = () => Promise.reject(new TypeError("Failed to fetch"));
    await answer("dropped");
    const focus = async () => { await act(async () => window.dispatchEvent(new Event("focus"))); await settled(500); };
    await focus();
    expect(asked).toHaveLength(1); // five seconds' pause after the first, then ten
    await settled(5_000);
    for (let i = 0; i < 6; i++) await focus();
    expect(asked).toHaveLength(2);
    receipt = RECEIPTS["went in"];
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    expect(asked).toHaveLength(3);
    expect(shown()).toEqual([WAITS]);
  });

  it("is asked again while the hub still carries it out", async () => {
    await open();
    await send();
    receipt = (id) => operation(id, "pending");
    await answer("dropped");
    expect(shown()).toEqual([LOST]);
    receipt = RECEIPTS.read;
    await settled(5_000);
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settled(500);
    expect(shown()).toEqual([]);
  });

  it("does not wait for the ones before it that the hub still carries out", async () => {
    await open();
    const [slow, slower, lost] = [crypto.randomUUID(), crypto.randomUUID(), crypto.randomUUID()];
    receipt = (id) => id === lost ? RECEIPTS["no such send"]() : operation(id, "pending");
    [slow, slower, lost].forEach((id, i) => localStorage.setItem(`outbox-msg:${MID}/${SID}/${id}`, JSON.stringify({ id, text: `${WORDS} ${i}`, at: Date.now() + i, images: 0 })));
    await reload();
    expect(shown().filter((s) => s === LOST)).toHaveLength(1);
  });

  it("does not keep a Check waiting behind the page's own reads", async () => {
    await open();
    await send();
    receipt = RECEIPTS["cannot be read"];
    await answer("unsure");
    expect(shown()).toEqual([UNSURE]);
    const mine = sentId();
    const held: (() => void)[] = [];
    receipt = (id) => id === mine ? RECEIPTS.read(id) : new Promise((done) => held.push(() => done(RECEIPTS["not sure"](id))));
    await act(async () => {
      for (let i = 0; i < 3; i++) outbox.keepFailed(MID, SID, { id: crypto.randomUUID(), text: `Another ${i}`, images: [], at: Date.now() + i }, new TypeError("Failed to fetch"));
    });
    await settled(500);
    expect(held).toHaveLength(2);
    await press(t("chat-outboxbubbles.check"));
    expect(shown()).toEqual([]);
    for (let i = 0; i < 3; i++) { await act(async () => held[i]?.()); await settled(100); }
  });

  it("waits its turn when many are, two receipts at a time", async () => {
    await open();
    const answers: (() => void)[] = [];
    receipt = (id) => new Promise((done) => answers.push(() => done(RECEIPTS["not sure"](id))));
    await act(async () => {
      for (let i = 0; i < 6; i++) {
        outbox.keepFailed(MID, SID, { id: crypto.randomUUID(), text: `${WORDS} ${i}`, images: [], at: Date.now() + i }, new TypeError("Failed to fetch"));
      }
    });
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    for (let done = 0; done < 6; done++) {
      expect(asked).toHaveLength(Math.min(6, done + 2));
      await act(async () => answers[done]());
      await settled(500);
    }
    expect(new Set(asked).size).toBe(6);
    expect(asked).toHaveLength(6);
  });
});
