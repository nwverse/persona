// @vitest-environment jsdom
// One row wherever a task is listed (#24888): the task board the dock's "All" opens and the side panel's "Tasks in
// this conversation" draw the trays' own row — the state mark, the title, what it is doing, the state in its own
// column and one thing at the row's end (S17, S18) — and every status pill goes through the shared one (S19).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { defaultManager } from "../../lib/manager-choice";
import { refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { pillClass } from "../../ui/atoms";
import { ConversationTasksPanel } from "../chat/ConversationTasksPanel";
import { TaskBoard } from "./TaskBoard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const at = "2026-12-01T01:00:00Z";
const conversation = "c1";

function makeTodo(overrides: Partial<Todo> & { id: string; title: string }): Todo {
  return { created_at: at, updated_at: at, origin: conversation, ...overrides };
}

describe("the lists a tray opens draw the trays' row (#24888)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    localStorage.clear();
    reset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  async function serveTodos(todos: Todo[]) {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
  }

  /** The board is a dialog, so it draws into the document rather than into `host`. */
  function board(): HTMLElement {
    return document.querySelector<HTMLElement>('[data-testid="task-board"]')!;
  }

  it("gives the board's rows the trays' shape: the mark, the title, the state in its own column and one › at the end", async () => {
    await serveTodos([makeTodo({ id: "t-working", title: "Rename the settings tab" })]);
    await act(async () => root.render(<TaskBoard open conversation={conversation} onClose={() => undefined} />));
    const row = board().querySelector<HTMLElement>('[data-board-row="t-working"]')!;
    expect(row).not.toBeNull();
    const button = row.querySelector<HTMLButtonElement>("button")!;
    // the trays' own sizes, not the board's old text-[13.5px] / text-[12px]
    expect(button.querySelector(".text-sm.font-semibold")?.textContent).toBe("Rename the settings tab");
    expect(row.innerHTML).not.toContain("13.5px");
    expect(row.innerHTML).not.toContain("text-[12px]");
    // the section says where the task is, the row's own column says what state it is in
    const state = row.querySelector<HTMLElement>("[data-task-status]")!;
    expect(state).not.toBeNull();
    expect(state.textContent?.trim()).not.toBe("");
    expect(row.querySelector("[data-task-mark]")).not.toBeNull();
  });

  it("puts removing a task over the row's end column, so the row still ends in one thing", async () => {
    await serveTodos([
      makeTodo({ id: "t-removable", title: "Draft the release note" }),
    ]);
    await act(async () => root.render(<TaskBoard open conversation={conversation} onClose={() => undefined} />));
    const remove = board().querySelector<HTMLButtonElement>('[data-board-remove="t-removable"]')!;
    expect(remove).not.toBeNull();
    // revealed on hover or keyboard focus, always where nothing hovers (#24596, the owner's option A)
    expect(remove.className).toContain("group-hover/row-end:opacity-100");
    expect(remove.className).toContain("focus-visible:opacity-100");
    expect(remove.className).toContain("[@media(hover:none)]:opacity-100");
    // and the row's own › steps aside for it instead of sitting beside it
    const row = board().querySelector<HTMLElement>('[data-board-row="t-removable"]')!;
    expect(row.innerHTML).toContain("group-hover/row-end:opacity-0");
    // it lies over that column rather than beside it: the row has no second control at its end any more
    expect(remove.className).toContain("absolute");
    expect(row.querySelector("button[class*='mr-1.5']")).toBeNull();
  });

  it("draws the side panel's tasks as the same row, with no box and no Agent link of its own", async () => {
    await serveTodos([makeTodo({ id: "t-panel", title: "Collect the week's receipts" })]);
    await act(async () => root.render(<ConversationTasksPanel sid={conversation} manager={defaultManager()} onClose={() => undefined} />));
    const row = host.querySelector<HTMLElement>('[data-conversation-task="t-panel"]')!;
    expect(row).not.toBeNull();
    expect(row.querySelector(".text-sm.font-semibold")?.textContent).toBe("Collect the week's receipts");
    expect(row.querySelector("[data-task-mark]")).not.toBeNull();
    expect(row.querySelector("[data-task-status]")?.textContent?.trim()).not.toBe("");
    // the boxed row and its underlined title are gone; the row opens the task, whose panel is that Agent's own chat
    expect(host.querySelector(".rounded-control.bg-field.p-3")).toBeNull();
    expect(host.querySelector("button.hover\\:underline")).toBeNull();
    expect(host.textContent).not.toContain("Agent");
  });

  it("builds every status pill from the shared one, outlined labels included", () => {
    // the filled default a state uses, and the outline a label that names something else uses: one shape, one size
    expect(pillClass()).toContain("rounded-full");
    expect(pillClass()).toContain("text-[11px]");
    expect(pillClass({ tone: "outline" })).toContain("border border-line");
    // an outline pill takes its colour from what it says (an archived conversation is dimmer), so it carries none
    expect(pillClass({ tone: "outline" })).not.toContain("text-ink-2");
  });
});
