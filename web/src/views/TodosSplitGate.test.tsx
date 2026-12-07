// @vitest-environment jsdom
// A To-dos address once To-dos has split (#24893): the matching page opens in its place, the address replaced; with
// the split off, To-dos.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const split = vi.hoisted(() => ({ on: false }));
vi.mock("../lib/todos-split", () => ({
  useTodosSplit: () => split.on,
  todosSplitTarget: vi.fn(async (route: { id?: string }) => (route.id ? { name: "tasks", id: route.id } : { name: "tasks" })),
}));
vi.mock("../lib/router", async (original) => ({ ...(await original<typeof import("../lib/router")>()), navigate: vi.fn() }));
import { navigate } from "../lib/router";
import { TodosSplitGate } from "./TodosSplitGate";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
const flush = async () => { for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); }); };

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.mocked(navigate).mockReset();
});

describe("TodosSplitGate", () => {
  it("shows To-dos while it has not split", async () => {
    split.on = false;
    act(() => root.render(<TodosSplitGate route={{ name: "todos", id: "todo_1" }}><p>To-dos</p></TodosSplitGate>));
    await flush();
    expect(host.textContent).toBe("To-dos");
    expect(navigate).not.toHaveBeenCalled();
  });

  it("opens the matching page in To-dos' place, replacing the address", async () => {
    split.on = true;
    act(() => root.render(<TodosSplitGate route={{ name: "todos", id: "todo_1" }}><p>To-dos</p></TodosSplitGate>));
    await flush();
    expect(host.textContent).toBe("");
    expect(navigate).toHaveBeenCalledWith({ name: "tasks", id: "todo_1" }, true);
  });
});
