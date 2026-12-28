// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { conversationID, todoID } from "./ids-wire";
import {
  connect,
  getState,
  refreshTodos,
  reset,
} from "./store";
import { runtimeSessions } from "./runtime-list";
import { setTodoSeen } from "./todo-seen";
import {
  PERSONAL_TODOS_MODULE_FEATURE,
  TASK_CLOSE_GUARD_HEADER,
  TASK_CONTRACTS_FEATURE,
  TASK_OWNER_ROWS_HEADER,
  TASK_WORKSPACE_MODULE_FEATURE,
} from "./todo-domain-wire";
import type { TodoBoardProjection } from "./todo-board-wire";

class MockSocket {
  static OPEN = 1;
  static last: MockSocket;
  readyState = MockSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  onclose?: (event: { code: number; reason: string }) => void;
  constructor() {
    MockSocket.last = this;
  }
  send() {}
  close() {}
  push(msg: unknown) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
}

async function flushMicrotasks(rounds = 16) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function makeBoard(openIds: string[], needsYou: number): TodoBoardProjection {
  return {
    status_groups: [
      { key: "needs_you", total_count: needsYou, visible_count: needsYou, entries: [] },
      { key: "todo", total_count: openIds.length, visible_count: openIds.length, entries: openIds.map((id) => ({ todo_id: todoID(id) })) },
      { key: "done", total_count: 0, visible_count: 0, entries: [] },
    ],
    direction_groups: [{
      direction_id: conversationID(""),
      todo_ids: openIds.map((id) => todoID(id)),
      counts: { needs_you: needsYou, pending_review: 0, total: openIds.length, in_progress: 0, waiting: 0, done: 0 },
    }],
    sidebar_tree: openIds.map((id) => ({
      todo_id: todoID(id),
      section: "todo",
      item_type: "personal",
      folded_count: 0,
      active_count: 0,
      needs_you_count: 0,
    })),
    counts: {
      can_wait: 0,
      cancelled: 0,
      needs_you: needsYou,
      pending_review: 0,
      open_total: openIds.length,
      todo: openIds.length,
      in_progress: 0,
      waiting: 0,
      someday: 0,
      done: 0,
    },
  };
}

describe("lookUpTaskAgents terminal filtering, bounded backoff, and wakeups", () => {
  beforeEach(() => {
    reset();
    vi.stubGlobal("WebSocket", MockSocket);
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    reset();
  });

  it("filters out dismissed_at, start_error, and released_at task agents from /sessions lookups", async () => {
    const lookedUp: string[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const parsed = new URL(url, "http://hub");
      if (parsed.pathname === "/api/v1/todos") {
        return Promise.resolve(Response.json({
          todos: [{
            id: "td-1",
            title: "Task",
            created_at: "2026-12-28T00:00:00Z",
            updated_at: "2026-12-28T00:00:00Z",
            agents: [
              { machine_id: "m1", session_id: "ag-active", linked_at: "2026-12-28T00:00:00Z" },
              { machine_id: "m1", session_id: "ag-dismissed", linked_at: "2026-12-28T00:00:00Z", dismissed_at: "2026-12-28T00:01:00Z" },
              { machine_id: "m1", session_id: "ag-failed", linked_at: "2026-12-28T00:00:00Z", start_error: "boom" },
              { machine_id: "m1", session_id: "ag-released", linked_at: "2026-12-28T00:00:00Z", released_at: "2026-12-28T00:01:00Z" },
            ],
          }],
        }));
      }
      if (parsed.pathname === "/api/v1/sessions") {
        const sid = parsed.searchParams.get("session_id") ?? "";
        lookedUp.push(sid);
        return Promise.resolve(Response.json({
          sessions: [{ machine_id: "m1", session_id: sid, title: sid, status: "idle", state: "idle", cwd: "" }],
        }));
      }
      return Promise.resolve(Response.json({}));
    }));

    getState().features = ["sessions_list", "sessions_lookup"];
    await refreshTodos();
    await flushMicrotasks();

    expect(lookedUp).toEqual(["ag-active"]);
    expect(Object.keys(getState().taskRows)).toHaveLength(1);
  });

  it("backs off exponentially on empty responses, caps at 4 tries, cancels timers on reset, and wakes on linked_at change", async () => {
    vi.useFakeTimers();
    let sessionCalls = 0;
    let linkedAt = "2026-12-28T00:00:00Z";
    let returnRow = false;

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const parsed = new URL(url, "http://hub");
      if (parsed.pathname === "/api/v1/todos") {
        return Promise.resolve(Response.json({
          todos: [{
            id: "td-miss",
            title: "Missing Agent Task",
            created_at: "2026-12-28T00:00:00Z",
            updated_at: "2026-12-28T00:00:00Z",
            agents: [{ machine_id: "m1", session_id: "ag-ghost", linked_at: linkedAt }],
          }],
        }));
      }
      if (parsed.pathname === "/api/v1/sessions") {
        sessionCalls += 1;
        return Promise.resolve(Response.json({
          sessions: returnRow
            ? [{ machine_id: "m1", session_id: "ag-ghost", title: "Alive", status: "working", state: "working", cwd: "" }]
            : [],
        }));
      }
      return Promise.resolve(Response.json({}));
    }));

    getState().features = ["sessions_list", "sessions_lookup"];
    await refreshTodos();
    await flushMicrotasks();
    expect(sessionCalls).toBe(1);

    // Repeating refreshTodos inside the 2s backoff window makes zero extra /sessions requests.
    await refreshTodos();
    await flushMicrotasks();
    expect(sessionCalls).toBe(1);

    // Try 2 fires at +2s.
    await vi.advanceTimersByTimeAsync(1_999);
    expect(sessionCalls).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    await flushMicrotasks();
    expect(sessionCalls).toBe(2);

    // Try 3 fires at +5s.
    await vi.advanceTimersByTimeAsync(4_999);
    expect(sessionCalls).toBe(2);
    await vi.advanceTimersByTimeAsync(1);
    await flushMicrotasks();
    expect(sessionCalls).toBe(3);

    // Try 4 fires at +15s and then caps completely.
    await vi.advanceTimersByTimeAsync(14_999);
    expect(sessionCalls).toBe(3);
    await vi.advanceTimersByTimeAsync(1);
    await flushMicrotasks();
    expect(sessionCalls).toBe(4);

    // Even after 5 minutes and repeated todos refreshes, no more polling happens.
    await vi.advanceTimersByTimeAsync(300_000);
    await refreshTodos();
    await flushMicrotasks();
    expect(sessionCalls).toBe(4);

    // Re-linking the agent (new linked_at) immediately wakes lookup and populates taskRows.
    linkedAt = "2026-12-28T00:10:00Z";
    returnRow = true;
    await refreshTodos();
    await flushMicrotasks();
    expect(sessionCalls).toBe(5);
    expect(Object.values(getState().taskRows).map((r) => r.session_id)).toEqual(["ag-ghost"]);

    // Verify reset() cancels any pending backoff timer cleanly.
    reset();
    returnRow = false;
    sessionCalls = 0;
    getState().features = ["sessions_list", "sessions_lookup"];
    await refreshTodos();
    await flushMicrotasks();
    expect(sessionCalls).toBe(1);
    reset();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(sessionCalls).toBe(1);
  });

  it("populates taskRows immediately on WS runtime delta while an agent is in backoff and cancels pending retry", async () => {
    vi.useFakeTimers();
    let lookupCalls = 0;
    let deltaReady = false;

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const parsed = new URL(url, "http://hub");
      if (parsed.pathname === "/api/v1/todos") {
        return Promise.resolve(Response.json({
          todos: [{
            id: "td-ws",
            title: "New Spawned Agent",
            created_at: "2026-12-28T00:00:00Z",
            updated_at: "2026-12-28T00:00:00Z",
            agents: [{ machine_id: "m1", session_id: "ag-new", linked_at: "2026-12-28T00:00:00Z" }],
          }],
        }));
      }
      if (parsed.pathname === "/api/v1/sessions" && parsed.searchParams.get("session_id") === "ag-new") {
        lookupCalls += 1;
        return Promise.resolve(Response.json({ sessions: [] }));
      }
      if (parsed.pathname === "/api/v1/sessions" && parsed.searchParams.has("since")) {
        return Promise.resolve(Response.json({
          revision: "r2",
          sessions: deltaReady
            ? [{ machine_id: "m1", session_id: "ag-new", title: "Arrived via WS", status: "working", state: "working", cwd: "" }]
            : [],
          remove: [],
          has_more: false,
          total: deltaReady ? 1 : 0,
        }));
      }
      if (parsed.pathname === "/api/v1/sessions") {
        return Promise.resolve(Response.json({
          sessions: [],
          remove: [],
          has_more: false,
          revision: "r1",
          total: 0,
        }));
      }
      return Promise.resolve(Response.json({}));
    }));

    connect();
    MockSocket.last.push({
      type: "hello",
      server_version: "v1",
      event_stream: "stream-ws",
      event_seq: 1,
      features: ["sessions_list", "sessions_lookup"],
    });
    await runtimeSessions.load();
    await vi.advanceTimersByTimeAsync(2_100);
    await refreshTodos();
    await flushMicrotasks();
    const callsBeforeDelta = lookupCalls;
    expect(callsBeforeDelta).toBeGreaterThanOrEqual(1);
    expect(Object.keys(getState().taskRows)).toHaveLength(0);

    // Before the next backoff timer (5s) fires, WS sessions_list delta brings the row in immediately.
    deltaReady = true;
    MockSocket.last.push({ type: "sessions_list", revision: "r2" });
    await vi.advanceTimersByTimeAsync(2_100);
    await flushMicrotasks();
    expect(Object.values(getState().taskRows).map((r) => r.session_id)).toEqual(["ag-new"]);

    // Advancing past backoff fires ZERO redundant exact lookups because the miss entry was cleared.
    await vi.advanceTimersByTimeAsync(60_000);
    await flushMicrotasks();
    expect(lookupCalls).toBe(callsBeforeDelta);
  });

  it("wakes capped task agent lookups on machine online and non-resumed hello, but not resumed hello", async () => {
    vi.useFakeTimers();
    let sessionCalls = 0;
    let returnRow = false;

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const parsed = new URL(url, "http://hub");
      if (parsed.pathname === "/api/v1/todos") {
        return Promise.resolve(Response.json({
          todos: [{
            id: "td-wake",
            title: "Offline Machine Task",
            created_at: "2026-12-28T00:00:00Z",
            updated_at: "2026-12-28T00:00:00Z",
            agents: [{ machine_id: "m-box", session_id: "ag-1", linked_at: "2026-12-28T00:00:00Z" }],
          }],
        }));
      }
      if (parsed.pathname === "/api/v1/sessions" && parsed.searchParams.get("session_id") === "ag-1") {
        sessionCalls += 1;
        return Promise.resolve(Response.json({
          sessions: returnRow
            ? [{ machine_id: "m-box", session_id: "ag-1", title: "Back", status: "idle", state: "idle", cwd: "" }]
            : [],
        }));
      }
      return Promise.resolve(Response.json({ sessions: [], machines: [] }));
    }));

    connect();
    MockSocket.last.push({
      type: "hello",
      server_version: "v1",
      event_stream: "stream-1",
      event_seq: 1,
      features: ["sessions_list", "sessions_lookup"],
    });
    MockSocket.last.push({ type: "machines", machines: [{ id: "m-box", name: "Box", online: false }] });
    await flushMicrotasks();
    await refreshTodos();
    await flushMicrotasks();

    // Exhaust all 4 tries.
    await vi.advanceTimersByTimeAsync(2_000);
    await flushMicrotasks();
    await vi.advanceTimersByTimeAsync(5_000);
    await flushMicrotasks();
    await vi.advanceTimersByTimeAsync(15_000);
    await flushMicrotasks();
    expect(sessionCalls).toBe(4);

    // A resumed hello keeps the backoff cap and triggers zero lookups.
    MockSocket.last.push({
      type: "hello",
      server_version: "v1",
      event_stream: "stream-1",
      event_seq: 2,
      resumed: true,
      features: ["sessions_list", "sessions_lookup"],
    });
    await flushMicrotasks();
    expect(sessionCalls).toBe(4);

    // Machine transitioning from offline -> online wakes lookup immediately.
    returnRow = true;
    MockSocket.last.push({ type: "machines", machines: [{ id: "m-box", name: "Box", online: true }] });
    await vi.advanceTimersByTimeAsync(0);
    await flushMicrotasks();
    expect(sessionCalls).toBe(5);
    expect(Object.values(getState().taskRows).map((r) => r.session_id)).toEqual(["ag-1"]);
  });
});

describe("readTodosByDomains conditional If-None-Match and 304 handling", () => {
  beforeEach(() => {
    reset();
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    reset();
  });

  it("sends If-None-Match on active/closed /tasks and /modules/task-workspace/board, handles 304 cleanly, preserves optimistic seen_at, and invalidates on opts.invalidate and new ETag", async () => {
    let activeTag = 'W/"act-1"';
    let closedTag = 'W/"cls-1"';
    let boardTag = 'W/"brd-1"';
    let activeTitle = "Task One";
    let boardNeedsYou = 1;
    const seenIfNoneMatch: Record<string, Array<string | null>> = { active: [], closed: [], board: [] };

    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const parsed = new URL(url, "http://hub");
      const headers = new Headers(init?.headers);
      const inm = headers.get("If-None-Match");

      if (parsed.pathname === "/api/v1/tasks" && parsed.searchParams.get("filter") === "active") {
        seenIfNoneMatch.active.push(inm);
        if (inm === activeTag) {
          return Promise.resolve(new Response(null, { status: 304, headers: { ETag: activeTag, "X-Persona-Tasks-Revision": "rev-1" } }));
        }
        return Promise.resolve(Response.json({
          tasks: [{ id: "t-1", manager: "assistant", title: activeTitle, phase: "todo", created_at: "2026-12-28T00:00:00Z", updated_at: "2026-12-28T00:00:00Z" }],
          cards: [],
          counts: { open: 1, closed: 1 },
        }, {
          headers: {
            ETag: activeTag,
            "X-Persona-Tasks-Revision": "rev-1",
            [TASK_OWNER_ROWS_HEADER]: "1",
            [TASK_CLOSE_GUARD_HEADER]: "1",
          },
        }));
      }
      if (parsed.pathname === "/api/v1/tasks" && parsed.searchParams.get("filter") === "closed") {
        seenIfNoneMatch.closed.push(inm);
        if (inm === closedTag) {
          return Promise.resolve(new Response(null, { status: 304, headers: { ETag: closedTag } }));
        }
        return Promise.resolve(Response.json({
          tasks: [{ id: "t-closed", manager: "assistant", title: "Done Task", phase: "done", created_at: "2026-12-27T00:00:00Z", updated_at: "2026-12-27T00:00:00Z", done_at: "2026-12-27T01:00:00Z" }],
          next_cursor: "cur-1",
          counts: { open: 1, closed: 1 },
        }, {
          headers: {
            ETag: closedTag,
            [TASK_CLOSE_GUARD_HEADER]: "1",
          },
        }));
      }
      if (parsed.pathname === "/api/v1/modules/personal-todos/items") {
        return Promise.resolve(Response.json({ items: [] }));
      }
      if (parsed.pathname === "/api/v1/modules/task-workspace/board") {
        seenIfNoneMatch.board.push(inm);
        if (inm === boardTag) {
          return Promise.resolve(new Response(null, { status: 304, headers: { ETag: boardTag } }));
        }
        return Promise.resolve(Response.json(makeBoard(["t-1"], boardNeedsYou), {
          headers: { ETag: boardTag },
        }));
      }
      if (parsed.pathname === "/api/v1/tasks/t-1/seen" || parsed.pathname === "/api/v1/todos/t-1/seen") {
        return new Promise<Response>(() => {});
      }
      return Promise.resolve(Response.json({}));
    }));

    getState().features = [TASK_CONTRACTS_FEATURE, PERSONAL_TODOS_MODULE_FEATURE, TASK_WORKSPACE_MODULE_FEATURE];

    // 1. Initial unconditional read seeds caches.
    await refreshTodos();
    expect(seenIfNoneMatch.active).toEqual([null]);
    expect(seenIfNoneMatch.closed).toEqual([null]);
    expect(seenIfNoneMatch.board).toEqual([null]);
    expect(getState().todos.map((t) => t.id)).toEqual(["t-1", "t-closed"]);
    expect(getState().todoBoard?.counts.needs_you).toBe(1);
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "cur-1", has_more: true });

    // Apply an optimistic seen_at update before a 304 refresh.
    void setTodoSeen("t-1", true);
    const optimisticSeen = getState().todos.find((t) => t.id === "t-1")?.seen_at;
    expect(typeof optimisticSeen).toBe("string");

    // 2. Second read sends If-None-Match on all 3 routes; all return 304 without wiping state or optimistic mark.
    await refreshTodos();
    expect(seenIfNoneMatch.active).toEqual([null, activeTag]);
    expect(seenIfNoneMatch.closed).toEqual([null, closedTag]);
    expect(seenIfNoneMatch.board).toEqual([null, boardTag]);
    expect(getState().todos.map((t) => t.id)).toEqual(["t-1", "t-closed"]);
    expect(getState().todos.find((t) => t.id === "t-1")?.seen_at).toBe(optimisticSeen);
    expect(getState().todoBoard?.counts.needs_you).toBe(1);
    expect(getState().closedCursors.assistant).toEqual({ next_cursor: "cur-1", has_more: true });

    // 3. Server mutates active + board (new ETags) -> 200 immediately replaces state, next read sends new ETags.
    activeTag = 'W/"act-2"';
    boardTag = 'W/"brd-2"';
    activeTitle = "Task One Renamed";
    boardNeedsYou = 2;
    await refreshTodos();
    expect(getState().todos.find((t) => t.id === "t-1")?.title).toBe("Task One Renamed");
    expect(getState().todoBoard?.counts.needs_you).toBe(2);

    await refreshTodos();
    expect(seenIfNoneMatch.active.at(-1)).toBe('W/"act-2"');
    expect(seenIfNoneMatch.board.at(-1)).toBe('W/"brd-2"');

    // 4. opts.invalidate clears domain validators and sends unconditional GETs.
    await refreshTodos({ invalidate: true });
    expect(seenIfNoneMatch.active.at(-1)).toBeNull();
    expect(seenIfNoneMatch.closed.at(-1)).toBeNull();
    expect(seenIfNoneMatch.board.at(-1)).toBeNull();
  });

  it("does not cache page-0 active ETag when active /tasks spans multiple pages", async () => {
    const activeInm: Array<string | null> = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      const parsed = new URL(url, "http://hub");
      const inm = new Headers(init?.headers).get("If-None-Match");
      if (parsed.pathname === "/api/v1/tasks" && parsed.searchParams.get("filter") === "active") {
        const cursor = parsed.searchParams.get("cursor");
        if (!cursor) {
          activeInm.push(inm);
          return Promise.resolve(Response.json({
            tasks: [{ id: "t-p0", manager: "assistant", title: "Page 0", phase: "todo", created_at: "", updated_at: "" }],
            next_cursor: "p1",
            counts: { open: 2, closed: 0 },
          }, { headers: { ETag: 'W/"p0"', [TASK_OWNER_ROWS_HEADER]: "1", [TASK_CLOSE_GUARD_HEADER]: "1" } }));
        }
        return Promise.resolve(Response.json({
          tasks: [{ id: "t-p1", manager: "assistant", title: "Page 1", phase: "todo", created_at: "", updated_at: "" }],
          counts: { open: 2, closed: 0 },
        }, { headers: { [TASK_OWNER_ROWS_HEADER]: "1", [TASK_CLOSE_GUARD_HEADER]: "1" } }));
      }
      if (parsed.pathname === "/api/v1/tasks" && parsed.searchParams.get("filter") === "closed") {
        return Promise.resolve(Response.json({ tasks: [], counts: { open: 2, closed: 0 } }, { headers: { [TASK_CLOSE_GUARD_HEADER]: "1" } }));
      }
      return Promise.resolve(Response.json({ items: [] }));
    }));

    getState().features = [TASK_CONTRACTS_FEATURE];
    await refreshTodos();
    await refreshTodos();
    expect(activeInm).toEqual([null, null]);
    expect(getState().todos.map((t) => t.id)).toEqual(["t-p0", "t-p1"]);
  });
});
