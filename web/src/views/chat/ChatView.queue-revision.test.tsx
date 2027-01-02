// @vitest-environment jsdom
// Send now on a Codex queue names the queue on the page (`expected_queue_revision`), and the node sends the head only
// while that is still its queue. A list summary names the queue that waits now but leaves its messages out, and the open
// chat reads its complete row on a pace of its own. Until that read the page shows the older messages, and a press on
// them must not carry the newer name: the node would send a message nobody here has seen (#53353).
// The store, its socket and the chat are the real ones. Only the hub and node are simulated, with the node's own rule.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { Session } from "../../lib/types";

await initI18n("en");

const confirmMock = vi.hoisted(() => vi.fn<() => Promise<boolean>>());
const toastMock = vi.hoisted(() => vi.fn<(msg: string, tone?: "ok" | "error") => void>());
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "main", view: "chat" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../../ui/confirm", () => ({ askConfirm: confirmMock }));
vi.mock("../../ui/atoms", async (importOriginal) => ({ ...await importOriginal<typeof import("../../ui/atoms")>(), toast: toastMock }));

const store = await import("../../lib/store");
const feed = await import("./useTranscript");
const { setToken } = await import("../../lib/api");
const { ChatView } = await import("../shell/chat/ChatView");
const { CLEAR_MAIN_FEATURE } = await import("../../lib/main-clear");
const { answerAsk, getAsk } = await import("../../lib/node-ask");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor(public url: string) { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}

type Waiting = { id: string; text: string };
const A = { id: "a", text: "Message A" };
const B = { id: "b", text: "Message B" };
let queue: Waiting[];
let sent: string[]; // the ids the node gave to the agent
let requests: Record<string, unknown>[]; // the bodies of Send now
let posted: string[]; // the messages and queue actions the page asked for, in order
let node: { names: boolean; unread: boolean; background: boolean; startsAtOnce: boolean; slow?: string };
let assistant: boolean; // the chat is Persona's own, not a Codex Agent's
let more: Partial<Session>; // what else the row says
let relays: string[]; // what waits from other chats: only the complete row lists it
let detail: "answers" | "held" | "fails"; // the open chat's read of its complete row
let held: (() => void)[];
let revision: number;
let later: number; // how far the clock has been moved on
let host: HTMLDivElement;
let root: Root;

const name = () => (node.names && queue.length ? `queue:${queue.map((q) => q.id).join(",")}` : undefined);
const row = (): Session => ({
  machine_id: "hub", session_id: "main", title: "Persona", cwd: "/demo", agent: "codex", assistant, status: "working", state: "working", updated_at: "2026-12-30T08:00:00Z", ...more,
  capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true, ...(name() && { queue_revision: name() }), ...(node.unread && { queue_unverified: true }) },
} as Session);
// The hub's two forms of a row (docs/protocol/protocol.md "Summary rows").
const complete = (): Session => ({
  ...row(), ...(queue.length + relays.length && { queued: [...queue.map((q) => q.text), ...relays] }), ...(relays.length && { queued_relayed: relays.length }),
});
const summary = (): Session => ({ ...row(), waiting: false, background_tasks_count: 0 });
const list = (sessions: Session[]) => Response.json({ sessions, remove: [], total: 1, has_more: false, revision: `r${revision}` });
const refuse = (body: Record<string, unknown>) => Response.json(body, { status: 409 });

async function hub(input: string | URL | Request, init?: RequestInit): Promise<Response> {
  const url = new URL(String(input), "http://demo");
  const body = () => JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
  const asked = /\/main\/((?:messages|queue).*)$/.exec(url.pathname)?.[1];
  if (init?.method === "POST" && asked) posted.push(asked);
  if (node.slow && url.pathname.endsWith(node.slow)) await new Promise<void>((resolve) => held.push(resolve));
  switch (url.pathname) {
    case "/api/v1/assistant":
      return Response.json({ machine_id: "hub", main: "main", conversations: assistant ? [summary()] : [], tasks: [], memory: [] });
    case "/api/v1/sessions":
      if (url.searchParams.has("counts")) return Response.json({ total: 1, machine: { hub: 1 }, project: {}, group: {}, state: {}, revision: `r${revision}` });
      if (!url.searchParams.has("session_id")) return list([summary()]);
      if (detail === "fails") return Response.json({ error: "unavailable" }, { status: 503 });
      if (detail === "held") await new Promise<void>((resolve) => held.push(resolve));
      return list([complete()]);
    case "/api/v1/sessions/hub/main/messages":
      if (!node.startsAtOnce) queue = [...queue, { id: "mine", text: String(body().text) }];
      return Response.json({ ok: true, queued: !node.startsAtOnce });
    case "/api/v1/sessions/hub/main/queue":
      requests.push(body());
      if (body().expected_queue_revision !== name()) return refuse({ code: "queue_changed", error: "The queue changed." });
      queue = (body().keep as number[]).map((i) => queue[i]!);
      return Response.json({ ok: true });
    case "/api/v1/sessions/hub/main/queue/send-now": {
      const { expected_queue_revision: expected, stop_background: stop } = body();
      requests.push(body());
      if (node.names && expected !== name()) return refuse({ code: "send_now_unrecognized", error: "The queued head cannot be identified safely.", reason: "codex_head_changed" });
      if (node.background && !stop) return refuse({ code: "agent_busy", error: "A background task is running.", reason: "background_tasks" });
      sent.push(queue[0]!.id);
      queue = queue.slice(1);
      return Response.json({ ok: true });
    }
  }
  return Response.json({});
}

const flush = async () => {
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 10; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
/** The hub says the row changed, later than the pause the list and the chat each keep between two reads. */
const hint = async () => {
  later += 2_000;
  await act(async () => { Socket.last.push({ type: "sessions_list", since: `r${revision}`, revision: `r${++revision}`, changed: [["hub", "main"]] }); });
  await flush();
};
/** The node's queue changes elsewhere: this page's list reads the summary, its open chat what `detail` says. */
const change = async (next: Waiting[], read: typeof detail = "held") => {
  queue = next;
  detail = read;
  await hint();
};
/** The chat can read its complete row again. */
const answer = async () => {
  detail = "answers";
  held.splice(0).forEach((go) => go());
  await hint();
};
const open = async () => {
  root = createRoot(host);
  store.connect();
  await act(async () => { Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] }); });
  await act(async () => root.render(<ChatView mid="hub" sid="main" assistant={assistant} />));
  await flush();
};
const page = () => [...host.querySelectorAll("[data-queue-row-body]")].map((el) => el.textContent);
const offered = () => host.querySelector<HTMLElement>("[data-send-now]:enabled");
const press = async (el: HTMLElement | null) => { await act(async () => { el!.click(); }); await flush(); };
const type = async (text: string) => {
  const box = host.querySelector<HTMLTextAreaElement>("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
    box.dispatchEvent(new InputEvent("input", { bubbles: true, data: text }));
  });
  await flush();
  return box;
};

const sendNowWith = async (box: HTMLElement) => {
  await act(async () => { box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true })); });
  await flush();
};

beforeEach(async () => {
  queue = [A];
  sent = [];
  requests = [];
  posted = [];
  assistant = true;
  more = {};
  relays = [];
  node = { names: true, unread: false, background: false, startsAtOnce: false };
  detail = "answers";
  held = [];
  revision = 1;
  later = 0;
  const now = Date.now;
  vi.spyOn(Date, "now").mockImplementation(() => now() + later);
  confirmMock.mockReset().mockResolvedValue(true);
  toastMock.mockReset();
  localStorage.clear();
  setToken("demo-token");
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", vi.fn(hub));
  vi.spyOn(feed, "useTranscript").mockReturnValue({ items: [], loading: false, error: "", hasMore: false, streaming: "", streamEnded: false } as unknown as ReturnType<typeof feed.useTranscript>);
  host = document.createElement("div");
  document.body.append(host);
  await open();
});
afterEach(async () => {
  await act(async () => root.unmount());
  await answer();
  host.remove();
  store.reset();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("a press on a queue that another device has replaced", () => {
  it.each([["another message", B], ["the same words", { id: "b", text: A.text }]])("sends nothing while the page shows the old one: %s", async (_, next) => {
    await change([next]);
    expect(page()).toEqual([A.text]);
    await act(async () => { offered()!.click(); offered()?.click(); });
    await flush();
    expect(requests).toEqual([{ expected_queue_revision: "queue:a" }]);
    expect(sent).toEqual([]);

    await answer();
    expect(toastMock.mock.calls.map(([, tone]) => tone)).toEqual(["error"]);
    expect(page()).toEqual([next.text]);
    await press(offered());
    expect(requests.slice(1)).toEqual([{ expected_queue_revision: "queue:b" }]);
    expect(sent).toEqual(["b"]);
  });

  it("never takes the newer name while the chat cannot be read, and goes on once it can", async () => {
    await change([B], "fails");
    await press(offered());
    await press(offered());
    expect(requests).toEqual([{ expected_queue_revision: "queue:a" }, { expected_queue_revision: "queue:a" }]);
    expect(page()).toEqual([A.text]);
    await answer();
    expect(page()).toEqual([B.text]);
    expect(sent).toEqual([]);
    await press(offered());
    expect(sent).toEqual(["b"]);
  });

  it("keeps the pressed name through the question about background work", async () => {
    node.background = true;
    confirmMock.mockImplementation(async () => { await change([B]); return true; });
    await act(async () => { offered()!.click(); });
    await vi.waitFor(() => expect(requests).toHaveLength(2));
    expect(requests).toEqual([{ expected_queue_revision: "queue:a" }, { expected_queue_revision: "queue:a", stop_background: true }]);
    expect(sent).toEqual([]);

    await answer();
    expect(page()).toEqual([B.text]);
    confirmMock.mockClear().mockResolvedValue(true);
    await change([A]);
    await press(offered());
    expect(requests.slice(2)).toEqual([{ expected_queue_revision: "queue:b" }]);
    expect(confirmMock).not.toHaveBeenCalled();
    expect(sent).toEqual([]);
  });

  it("names the shown queue from the box's Ctrl+Enter too", async () => {
    await change([B]);
    node.startsAtOnce = true; // the typed message does not join the queue, as on an older node
    const box = await type("Mine");
    await sendNowWith(box);
    expect(requests).toEqual([{ expected_queue_revision: "queue:a" }]);
    expect(sent).toEqual([]);
  });

  it("deletes no message of the same words", async () => {
    await change([{ id: "b", text: A.text }]);
    await press(host.querySelector<HTMLElement>("[data-queue-delete]"));
    expect(requests).toEqual([expect.objectContaining({ keep: [], expected_queue_revision: "queue:a" })]);
    expect(queue.map((q) => q.id)).toEqual(["b"]);
  });
});

describe("a name that came without its queue", () => {
  it.each([["the chat showed an empty queue", false], ["only an Agent's summary is known", true]])("does not send another device's message from your own row: %s", async (_, summaryOnly) => {
    await change([], "answers");
    if (summaryOnly) {
      await act(async () => root.unmount());
      store.reset();
      assistant = false;
      detail = "held";
      await open();
    }
    queue = [B];
    await type("Mine");
    await press(host.querySelector<HTMLElement>('[data-testid="composer-send"]'));
    await change(queue);
    expect(page()).toEqual(["Mine"]);
    expect(store.getSession("hub", "main")?.queued).toBeUndefined();
    if (offered()) await press(offered()); // it may also wait for the node to list the message (#52465)
    expect(requests.filter((body) => body.expected_queue_revision)).toEqual([]);
    expect(sent).toEqual([]);
    await answer();
    expect(page()).toEqual([B.text, "Mine"]);
  });

  it("names no queue from the box's Ctrl+Enter while the page shows none", async () => {
    more = { model: "gpt-5", model_pick: { launcher: "codex", model: "gpt-6" } }; // the next message cannot join this turn
    await change([], "answers");
    await change([B]);
    expect(page()).toEqual([]);
    node.startsAtOnce = true;
    const box = await type("Mine");
    await sendNowWith(box);
    expect(requests).toEqual([{}]);
    expect(sent).toEqual([]);
  });

  it("gives messages from other chats no name of a queue they are not in", async () => {
    relays = ["From another chat"];
    await change([], "answers");
    await type("Mine");
    await press(host.querySelector<HTMLElement>('[data-testid="composer-send"]'));
    await change([B]);
    expect(store.getSession("hub", "main")?.queued).toEqual(relays);
    expect(store.getSession("hub", "main")?.capabilities?.queue_revision).toBeUndefined();
    if (offered()) await press(offered());
    expect(sent).toEqual([]);
  });

  it("does not get in the way of deleting your own message before the chat has read it", async () => {
    await change([], "answers");
    await type("Mine");
    await press(host.querySelector<HTMLElement>('[data-testid="composer-send"]'));
    await change(queue, "fails");
    detail = "answers";
    await press(host.querySelector<HTMLElement>("[data-queue-delete]"));
    await vi.waitFor(() => expect(queue).toEqual([]));
  });

  it("shows what a refused take-back has just read, also when nothing waits any more", async () => {
    await type("Mine");
    await press(host.querySelector<HTMLElement>('[data-testid="composer-send"]'));
    await change([], "fails"); // the agent has both
    detail = "answers";
    expect(page()).toEqual([A.text, "Mine"]);
    await press([...host.querySelectorAll<HTMLElement>("[data-queue-delete]")].at(-1)!);
    await vi.waitFor(() => expect(toastMock).toHaveBeenCalledWith(expect.any(String), "error"));
    expect(page()).toEqual(["Mine"]);
    expect(requests).toEqual([]);
  });

  it("offers an unread queue again only under the name it is shown with", async () => {
    node.unread = true;
    await change([A], "answers");
    await answer();
    expect(page()).toEqual([A.text]);
    expect(offered()).toBeNull();
    node.unread = false;
    await change([B]);
    expect(offered()).toBeNull();
    await change([A]);
    expect(offered()).not.toBeNull();
    await press(offered());
    expect(sent).toEqual(["a"]);
  });

  it("stays out of a kept row when its summary is marked as seen or written back", async () => {
    const { assistant: _, ...agent } = { ...complete(), session_id: "agent", state: "idle", status: "idle" } as Session;
    queue = [B];
    const newer = { ...summary(), session_id: "agent", assistant: undefined, state: "unread", status: "idle", updated_at: "2026-12-30T08:01:00Z" } as Session;
    const kept = () => { const s = store.getSession("hub", "agent")!; return [s.queued, s.capabilities?.queue_revision]; };
    await act(async () => { store.applyCompleteSessions([agent]); store.markRowSeen(newer); });
    expect(store.getSession("hub", "agent")?.seen_at).toBeTruthy();
    expect(kept()).toEqual([[A.text], "queue:a"]);
    await act(async () => store.upsertSession(newer));
    expect(kept()).toEqual([[A.text], "queue:a"]);
    const older = { ...newer, queued: [A.text], capabilities: agent.capabilities }; // a row that brings its own queue keeps its own name
    expect(store.listedOver({ ...agent, queued: [B.text], capabilities: newer.capabilities }, older)).toMatchObject({ queued: [A.text], capabilities: { queue_revision: "queue:a" } });
  });
});

describe("Ctrl+Enter while messages wait", () => {
  it("sends the first one before the typed message, which would change the queue's name", async () => {
    await sendNowWith(await type("Mine"));
    expect(posted).toEqual(["queue/send-now", "messages"]);
    expect(requests).toEqual([{ expected_queue_revision: "queue:a" }]);
    expect(sent).toEqual(["a"]);
    expect(queue.map((q) => q.text)).toEqual(["Mine"]);
    expect(toastMock).not.toHaveBeenCalled();
  });

  it("sends nothing while a typed command still asks", async () => {
    await act(async () => { Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup", CLEAR_MAIN_FEATURE] }); });
    await sendNowWith(await type("/clear"));
    const question = getAsk();
    if (question?.kind !== "confirm") throw new Error("the page asks nothing");
    expect(posted).toEqual([]);
    await act(async () => { question.resolve(false); answerAsk(); });
    await flush();
    expect(posted).toEqual([]);
  });

  it("leaves the queue alone when the account changed while an earlier message was still going out", async () => {
    node.slow = "messages";
    await type("First");
    await press(host.querySelector<HTMLElement>('[data-testid="composer-send"]'));
    await sendNowWith(await type("Mine"));
    await act(async () => setToken("another-account"));
    held.splice(0).forEach((go) => go());
    await flush();
    expect(posted).toEqual(["messages"]);
  });

  it("keeps the typed message while the answer to Send now is out", async () => {
    node.slow = "queue/send-now";
    await sendNowWith(await type("Mine"));
    expect(posted).toEqual(["queue/send-now"]);
    expect(Object.keys(localStorage).some((key) => key.startsWith("outbox-msg:") && localStorage.getItem(key)!.includes("Mine"))).toBe(true);
    held.splice(0).forEach((go) => go());
    await flush();
    expect(posted).toEqual(["queue/send-now", "messages"]);
  });
});

it("asks a node that does not name its queue as before", async () => {
  node.names = false;
  await change([A], "answers");
  await answer();
  await press(offered());
  expect(requests).toEqual([{}]);
  expect(sent).toEqual(["a"]);
  await change([B], "answers");
  await answer();
  node.slow = "messages";
  await sendNowWith(await type("Mine"));
  expect(posted.slice(1)).toEqual(["messages"]);
  held.splice(0).forEach((go) => go());
  await flush();
  expect(posted.slice(1)).toEqual(["messages", "queue/send-now"]);
  expect(sent).toEqual(["a", "b"]);
});
