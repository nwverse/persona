// @vitest-environment jsdom
// A mid-turn interjection exists in two projections: its transcript bubble (with the delivered
// note) and Session.queued (the composer queue row). The page must show it in exactly one place
// while both arrive independently.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null, step: null, blocked: undefined, dialog: null, help() {}, confirm() {} }),
  ReadinessCard: () => null,
  ChatOnlyNote: () => null,
  FailureCard: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
  TaskDock: () => null,
  TaskQuestions: () => null,
}));

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const QUEUE_TEXT = "插话：结束时回复 done2";
const question: Item = { id: "u#0", seq: 10, role: "user", kind: "text", text: "Run a long foreground command.", ts: "2026-01-02T03:00:00Z" };
const thinking: Item = { id: "p#thinking", seq: 11, role: "assistant", kind: "thinking", text: "Working...", ts: "2026-01-02T03:00:01Z" };
const interject: Item = { id: "q#0", seq: 12, role: "user", kind: "text", text: QUEUE_TEXT, queued: true, ts: "2026-01-02T03:00:02Z" };

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
  host = document.createElement("div");
  document.body.appendChild(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  store.disconnect();
  store.reset();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
});

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => { await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17); });
  }
}

function makeCase(queued: string[]): SyncCase {
  return {
    name: "interject_dedupe",
    description: "",
    chat: { machine_id: MID, session_id: SID, assistant: true },
    devices: ["a"],
    start: {
      hub: {
        history: "h1",
        lines: [question, thinking, interject],
        to_seq: 12,
        interactions: [],
        session: { state: "working", queued },
        event_stream: "e1",
        event_seq: 0,
      },
    },
    steps: [],
    end: {},
  };
}

async function mount(queued: string[]) {
  hub = new SyncHub(makeCase(queued), "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => hub.fetch(input, undefined));
  store.connect();
  await settle();
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
  await settle(100);
  await act(async () => { await vi.dynamicImportSettled(); });
  await settle(50);
}

const queueRows = () => host.querySelectorAll("[data-queue-row]");
const currentSession = () => store.getSession(MID, SID)!;
async function pushQueue(queued: string[]) {
  const current = currentSession();
  await act(async () => {
    hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, queued }] });
  });
  await settle(50);
}

describe("interjection shown once across transcript and queue projections", () => {
  it("hides the queue row while the delivered bubble is visible, and keeps the bubble", async () => {
    await mount([QUEUE_TEXT]);
    // The transcript bubble and its delivered note are present.
    expect(host.textContent).toContain(QUEUE_TEXT);
    expect(host.textContent).toContain(t("chat-segmentview.queued"));
    // The same message must not also render as a composer queue row.
    expect(queueRows()).toHaveLength(0);
    // The queue header is gone too: the strip has no own rows to show.
    expect(host.querySelector("[data-queue-header]")).toBeNull();
  });

  it("keeps the newer identical queue row when only one of two sends is absorbed", async () => {
    await mount([QUEUE_TEXT, QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(1);
    expect(queueRows()[0].textContent).toContain(QUEUE_TEXT);
    // The delivered note belongs to the one absorbed bubble; the visible row keeps edit/delete/send-now.
    expect(queueRows()[0].querySelector("[data-queue-edit]")).not.toBeNull();
    expect(queueRows()[0].querySelector("[data-queue-delete]")).not.toBeNull();
    expect(queueRows()[0].querySelector("[data-send-now]")).not.toBeNull();
  });

  it("shows both once the transcript has both identical bubbles", async () => {
    // Two queued transcript items arrive; the store starts with both queue entries.
    const second: Item = { ...interject, id: "q2#0", seq: 13 };
    hub.truth.lines.push(second);
    hub.truth.toSeq = 13;
    await mount([QUEUE_TEXT, QUEUE_TEXT]);
    await act(async () => {
      hub.push({ type: "items", machine_id: MID, session_id: SID, items: [second], history: "h1", from_seq: 12, to_seq: 13 });
    });
    await settle(150);
    expect(queueRows()).toHaveLength(0);
    expect(host.textContent!.split(QUEUE_TEXT)).toHaveLength(3); // two bubbles + no queue row
  });

  it("restores the queue row when the transcript bubble loses its delivered state", async () => {
    await mount([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(0);
    // The turn ends: the bubble no longer shows the mid-turn note, so the queue projection owns the row again.
    await pushQueue([QUEUE_TEXT]);
    const current = currentSession();
    await act(async () => {
      hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, state: "idle", status: "idle" }] });
    });
    await settle(50);
    expect(queueRows()).toHaveLength(1);
  });

  it("does not claim a row when the queue clears before the bubble arrives", async () => {
    // Bubble-first ordering: at mount the queue is already empty; nothing to hide.
    await mount([]);
    expect(queueRows()).toHaveLength(0);
    expect(host.textContent).toContain(QUEUE_TEXT);
  });

  it("keeps unrelated queued rows visible next to the absorbed one", async () => {
    await mount([QUEUE_TEXT, "下一条任务"]);
    expect(queueRows()).toHaveLength(1);
    expect(queueRows()[0].textContent).toContain("下一条任务");
  });

  it("does not hide the second identical send after the first row leaves the queue", async () => {
    // First row and its transcript bubble arrive with ordering evidence.
    await mount([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(0);
    // The second identical send is enqueued while the first is still listed: it is visible.
    await pushQueue([QUEUE_TEXT, QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(1);
    // The hub takes the first (its bubble still carries the delivered note for the whole step);
    // only the genuinely waiting second row remains. The old bubble must not claim it.
    await pushQueue([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(1);
    expect(queueRows()[0].textContent).toContain(QUEUE_TEXT);
    expect(queueRows()[0].querySelector("[data-queue-edit]")).not.toBeNull();
    expect(queueRows()[0].querySelector("[data-queue-delete]")).not.toBeNull();
    expect(queueRows()[0].querySelector("[data-send-now]")).not.toBeNull();
    // A later session push repeats the same state and must not hide it either.
    await pushQueue([QUEUE_TEXT]);
    expect(queueRows()).toHaveLength(1);
  });
});
