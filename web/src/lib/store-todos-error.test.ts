import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, errorText, HubTimeoutError, READ_TIMEOUT_MS } from "./api";
const recoveryFailure = vi.hoisted(() => ({ fail: false }));
vi.mock("./todos-recovery", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./todos-recovery")>();
  return {
    ...actual,
    noteTodosGap: (...args: Parameters<typeof actual.noteTodosGap>) => {
      if (recoveryFailure.fail) throw new Error("chunk load failed");
      return actual.noteTodosGap(...args);
    },
  };
});
import { getState, refresh, refreshTodos, reset } from "./store";
import { getRecoveryFlag, todosRecoveryKey } from "./recovery-state";
import { attachTodosRefresh, resetTodosRecovery } from "./todos-recovery";

const todo = { id: "todo-1", title: "Release checklist", created_at: "", updated_at: "", spaces: [] };
const failure = (status = 503) => Response.json({ error: "Temporarily unavailable" }, { status });
const failureText = (status = 503) => errorText(new ApiError(status, "Temporarily unavailable", {}));

function answerTodos(answer: () => Response | Promise<Response>) {
  vi.stubGlobal("fetch", vi.fn((url: string) => new URL(url, "http://hub").pathname.endsWith("/todos") ? answer() : Promise.resolve(Response.json({}))));
}

function deferredResponse() {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((done) => { resolve = done; });
  return { promise, resolve };
}

beforeEach(() => {
  reset();
  vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
});

afterEach(() => {
  reset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe.each([
  ["refresh", refresh],
  ["refreshTodos", refreshTodos],
] as const)("%s to-do read failures", (_name, load) => {
  it.each([500, 503])("records the explained HTTP %i failure and finishes loading", async (status) => {
    answerTodos(() => failure(status));
    await expect(load()).resolves.toBeUndefined();
    expect(getState()).toMatchObject({
      todos: [], todosLoaded: true, todosSupported: true, spacesSupported: true, todosError: failureText(status),
    });
  });

  it("records the existing read-timeout explanation", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new URL(url, "http://hub").pathname.endsWith("/todos")
      ? new Promise<Response>((_resolve, reject) => {
        init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
      })
      : Promise.resolve(Response.json({}))));
    const pending = load();
    await vi.advanceTimersByTimeAsync(READ_TIMEOUT_MS);
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosError: errorText(new HubTimeoutError()) });
  });

  it.each([{ todos: [] }, { todos: [todo] }])("clears the error when the next read succeeds with $todos", async ({ todos }) => {
    answerTodos(() => failure());
    await load();
    expect(getState().todosError).toBe(failureText());

    answerTodos(() => Response.json({ todos }));
    await load();
    expect(getState()).toMatchObject({ todos, todosLoaded: true, todosSupported: true, todosError: null });
  });

  it("preserves the last successful list when the next read fails", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await load();
    const previous = getState().todos;

    answerTodos(() => failure());
    await load();
    expect(getState().todos).toBe(previous);
    expect(getState().todosError).toBe(failureText());
  });

  it("keeps 404 compatibility handling and clears a previous read error", async () => {
    answerTodos(() => failure());
    await load();

    answerTodos(() => failure(404));
    await load();
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosSupported: false, spacesSupported: false, todosError: null });
  });

  it.each([404, 503])("ignores an older HTTP %i failure after a newer successful read", async (status) => {
    const old = deferredResponse();
    answerTodos(() => old.promise);
    const pending = load();

    answerTodos(() => Response.json({ todos: [] }));
    await refreshTodos();
    old.resolve(failure(status));
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosSupported: true, spacesSupported: true, todosError: null });
  });

  it("does not let an older success erase a newer read error", async () => {
    const old = deferredResponse();
    answerTodos(() => old.promise);
    const pending = load();

    answerTodos(() => failure());
    await refreshTodos();
    old.resolve(Response.json({ todos: [todo] }));
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosError: failureText() });
  });

  it.each([404, 503])("drops an HTTP %i failure belonging to the previous login", async (status) => {
    const old = deferredResponse();
    answerTodos(() => old.promise);
    const pending = load();
    reset();

    old.resolve(failure(status));
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: false, todosSupported: true, spacesSupported: true, todosError: null });
  });
});

it("clears an existing to-do read error on reset", async () => {
  answerTodos(() => failure());
  await refreshTodos();
  expect(getState().todosError).toBe(failureText());

  reset();
  expect(getState()).toMatchObject({ todos: [], todosLoaded: false, todosError: null });
});

it("shows the to-do failure without waiting for the initial sessions request", async () => {
  const sessions = deferredResponse();
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    if (url.endsWith("/sessions")) return sessions.promise;
    return Promise.resolve(new URL(url, "http://hub").pathname.endsWith("/todos") ? failure() : Response.json({}));
  }));
  const pending = refresh();
  try {
    await vi.waitFor(() => expect(getState().todosError).toBe(failureText()));
    expect(getState().todosLoaded).toBe(true);
    expect(getState().loaded).toBe(false);
  } finally {
    sessions.resolve(Response.json({ sessions: [] }));
    await pending;
  }
});

describe("restart gap keeps the last to-do list and recovers with backoff", () => {
  const gap = () => Response.json({ code: "tasks_contracts_unavailable", error: "unavailable" }, { status: 409 });

  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    reset();
    resetTodosRecovery();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("keeps the previous rows, shows recovering, and replaces them after the delayed retry succeeds", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();
    const previous = getState().todos;

    answerTodos(() => gap());
    await refreshTodos();
    await vi.advanceTimersByTimeAsync(0); // let the lazy recovery module's import resolve
    expect(getState()).toMatchObject({ todos: previous, todosError: null });
    expect(getRecoveryFlag(todosRecoveryKey)).toBe(true);

    answerTodos(() => Response.json({ todos: [{ ...todo, title: "updated after restart" }] }));
    await vi.advanceTimersByTimeAsync(30_000);
    expect(getRecoveryFlag(todosRecoveryKey)).toBe(false);
    expect(getState().todosError).toBeNull();
    expect(getState().todos[0]?.title).toBe("updated after restart");
  });

  it("stops auto-retrying after the cap and shows the error while keeping the rows", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();
    const previous = getState().todos;

    answerTodos(() => gap());
    await refreshTodos();
    await vi.advanceTimersByTimeAsync(0); // let the lazy recovery module's import resolve
    expect(getRecoveryFlag(todosRecoveryKey)).toBe(true);

    for (let i = 0; i < 10; i++) await vi.advanceTimersByTimeAsync(30_000);
    expect(getState().todos).toBe(previous);
    expect(getRecoveryFlag(todosRecoveryKey)).toBe(false);
    expect(getState().todosError).toBeTruthy();
  });

  it("has the retry module ready when the gap arrives after idle prefetch", async () => {
    // Simulate app-after-render prefetch: the module is loaded and its callback attached before any gap.
    const mod = await import("./todos-recovery");
    attachTodosRefresh(() => { void refreshTodos({ coalesce: true }); });
    void mod;
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();

    answerTodos(() => gap());
    await refreshTodos();
    await vi.advanceTimersByTimeAsync(0);
    expect(getRecoveryFlag(todosRecoveryKey)).toBe(true);
    // No first-time dynamic load is needed: the retry fires on the backoff timer.
    answerTodos(() => Response.json({ todos: [{ ...todo, title: "recovered" }] }));
    await vi.advanceTimersByTimeAsync(30_000);
    expect(getState().todos[0]?.title).toBe("recovered");
  });

  it("keeps the rows and shows the error when the recovery module cannot run", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();
    const previous = getState().todos;
    recoveryFailure.fail = true;
    try {
      answerTodos(() => gap());
      await refreshTodos();
      await vi.advanceTimersByTimeAsync(0);
      expect(getState().todos).toBe(previous);
      expect(getRecoveryFlag(todosRecoveryKey)).toBe(false);
      expect(getState().todosError).toBeTruthy();
    } finally {
      recoveryFailure.fail = false;
    }
  });

  it("does not auto-retry a first load that has no rows: the error state stays visible", async () => {
    answerTodos(() => gap());
    await refreshTodos();
    expect(getState()).toMatchObject({ todos: [] });
    expect(getRecoveryFlag(todosRecoveryKey)).toBe(false);
    expect(getState().todosError).toBeTruthy();
  });
});
