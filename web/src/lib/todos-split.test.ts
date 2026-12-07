// Where a To-dos address goes once To-dos has split into Personal To-dos and Tasks (#24893): the old links (Overview,
// chats, notifications, the Inbox's events, reminders) keep working.
import { afterEach, describe, expect, it, vi } from "vitest";
vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
import { api, ApiError } from "./api";
import { todosSplitTarget } from "./todos-split";

const answer = vi.mocked(api);
const missing = () => new ApiError(404, "not found", { code: "not_found" });

afterEach(() => vi.resetAllMocks());

describe("todosSplitTarget", () => {
  it("opens one of Personal To-dos' items on its page there", async () => {
    answer.mockResolvedValueOnce({ item: { id: "todo_1", title: "Pay rent" } });
    expect(await todosSplitTarget({ name: "todos", id: "todo_1" })).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["items", "todo_1"] });
    expect(answer).toHaveBeenCalledWith("/modules/personal-todos/items/todo_1", expect.objectContaining({ headers: undefined }));
  });

  it("opens any other to-do on Tasks, a task with a personal schedule too", async () => {
    answer.mockRejectedValueOnce(missing());
    expect(await todosSplitTarget({ name: "todos", id: "todo_2" })).toEqual({ name: "tasks", id: "todo_2" });
    answer.mockResolvedValueOnce({ item: { id: "todo_3", schedule_only: true } });
    expect(await todosSplitTarget({ name: "todos", id: "todo_3" })).toEqual({ name: "tasks", id: "todo_3" });
  });

  it("keeps the assistant the address named", async () => {
    answer.mockRejectedValueOnce(missing());
    expect(await todosSplitTarget({ name: "todos", id: "todo_4", manager: "work" })).toEqual({ name: "tasks", id: "todo_4", manager: "work" });
    expect(await todosSplitTarget({ name: "todos", view: "calendar", manager: "work" })).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"], manager: "work" });
  });

  it("opens Tasks for the page itself and Personal To-dos' calendar for the calendar", async () => {
    expect(await todosSplitTarget({ name: "todos" })).toEqual({ name: "tasks" });
    expect(await todosSplitTarget({ name: "todos", view: "board" })).toEqual({ name: "tasks" });
    expect(await todosSplitTarget({ name: "todos", view: "calendar" })).toEqual({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar"] });
    expect(answer).not.toHaveBeenCalled();
  });

  it("stops when the address is left before the answer", async () => {
    const asked = new AbortController();
    answer.mockImplementationOnce(async () => {
      asked.abort();
      throw new DOMException("aborted", "AbortError");
    });
    await expect(todosSplitTarget({ name: "todos", id: "todo_5" }, asked.signal)).rejects.toThrow();
  });
});
