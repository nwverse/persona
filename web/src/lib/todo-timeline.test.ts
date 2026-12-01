import { ApiError } from "./api";
import { beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn());
vi.mock("./api", async (original) => ({
  ...(await original<typeof import("./api")>()),
  api: (...args: unknown[]) => apiMock(...args),
}));

const { fetchTodoTimeline } = await import("./todo-timeline");

describe("fetchTodoTimeline", () => {
  beforeEach(() => apiMock.mockReset());

  it("reads the typed rounds oldest first and asks for the latest page", async () => {
    const rounds = [
      { id: "start", kind: "start", at: "2026-12-01T08:00:00Z", entries: [] },
      { id: "owner", kind: "owner", at: "2026-12-01T09:00:00Z", entries: [] },
    ];
    apiMock.mockResolvedValueOnce({ rounds, more: true });
    const signal = new AbortController().signal;

    await expect(fetchTodoTimeline("todo/a b", signal)).resolves.toEqual({ rounds });
    expect(apiMock).toHaveBeenCalledWith("/todos/todo%2Fa%20b/timeline", {
      query: { limit: "100" },
      signal,
    });
  });

  it.each([404, 501])("returns null without throwing for an older hub's %d", async (status) => {
    apiMock.mockRejectedValueOnce(new ApiError(status, "not supported", {}));
    await expect(fetchTodoTimeline("todo-1")).resolves.toBeNull();
  });

  it.each([403, 409, 500, 503])("keeps a real %d failure retryable by the caller", async (status) => {
    const error = new ApiError(status, "not now", {});
    apiMock.mockRejectedValueOnce(error);
    await expect(fetchTodoTimeline("todo-1")).rejects.toBe(error);
  });

  it("does not hide cancellation as an unsupported hub", async () => {
    const error = new DOMException("aborted", "AbortError");
    apiMock.mockRejectedValueOnce(error);
    await expect(fetchTodoTimeline("todo-1")).rejects.toBe(error);
  });

  it("follows more pages with the oldest round id until the full history is read", async () => {
    const first = {
      rounds: [
        { id: "round-1", kind: "start", at: "2026-12-01T08:00:00Z", entries: [] },
        { id: "round-2", kind: "owner", at: "2026-12-01T09:00:00Z", entries: [] },
      ],
      more: true,
    };
    const second = {
      rounds: [{ id: "round-3", kind: "background", at: "2026-12-01T10:00:00Z", entries: [] }],
    };
    apiMock.mockResolvedValueOnce(first).mockResolvedValueOnce(second);

    await expect(fetchTodoTimeline("todo-1")).resolves.toEqual({
      rounds: [...first.rounds, ...second.rounds],
    });
    expect(apiMock.mock.calls.map(([, init]) => (init as { query: Record<string, string> }).query)).toEqual([
      { limit: "100" },
      { limit: "100", before: "round-1" },
    ]);
  });

  it("restarts from the latest page when the server says the paging round is gone", async () => {
    apiMock
      .mockResolvedValueOnce({
        rounds: [{ id: "stale", kind: "owner", at: "2026-12-01T08:00:00Z", entries: [] }],
        more: true,
      })
      .mockRejectedValueOnce(new ApiError(409, "round not found", { code: "round_not_found" }))
      .mockResolvedValueOnce({
        rounds: [{ id: "fresh", kind: "owner", at: "2026-12-01T09:00:00Z", entries: [] }],
      });

    await expect(fetchTodoTimeline("todo-1")).resolves.toEqual({
      rounds: [{ id: "fresh", kind: "owner", at: "2026-12-01T09:00:00Z", entries: [] }],
    });
    expect(apiMock.mock.calls.map(([, init]) => (init as { query: Record<string, string> }).query)).toEqual([
      { limit: "100" },
      { limit: "100", before: "stale" },
      { limit: "100" },
    ]);
  });

  it("filters malformed nested rounds and entries instead of trusting them", async () => {
    apiMock.mockResolvedValueOnce({
      rounds: [
        { id: "good", kind: "start", at: "2026-12-01T08:00:00Z", entries: [] },
        { id: "missing-at", kind: "start", entries: [] },
        {
          id: "bad-entry",
          kind: "start",
          at: "2026-12-01T08:00:00Z",
          entries: [{ id: "entry", type: "report", at: "2026-12-01T08:01:00Z" }],
        },
        {
          id: "bad-header",
          kind: "start",
          at: "2026-12-01T08:00:00Z",
          header: { id: "header", type: "report" },
          entries: [],
        },
      ],
    });

    await expect(fetchTodoTimeline("todo-1")).resolves.toEqual({
      rounds: [{ id: "good", kind: "start", at: "2026-12-01T08:00:00Z", entries: [] }],
    });
  });

  it("treats a malformed success body as no activity", async () => {
    apiMock.mockResolvedValueOnce({ rounds: null, more: "yes" });
    await expect(fetchTodoTimeline("todo-1")).resolves.toEqual({ rounds: [] });
  });
});
