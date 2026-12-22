// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { defaultManager } from "../../lib/manager-choice";
import { getState, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { ConversationTasksPanel, conversationTasks } from "./ConversationTasksPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function task(id: string, fields: Partial<Todo>): Todo {
  return { id, title: id, created_at: "", updated_at: "", ...fields };
}

describe("conversation tasks", () => {
  it("includes tasks dispatched by the main chat and tasks supervised by it, once each", () => {
    const supervised: NonNullable<Todo["supervision"]> = { supervisor: "main", done_when: [], round: 0, reviews: [] };
    const todos = [
      task("dispatched", { origin: "main", supervision: { ...supervised, supervisor: "background" } }),
      task("supervised", { origin: "other", supervision: supervised }),
      task("both", { origin: "main", supervision: supervised }),
      task("unrelated", { origin: "other" }),
      task("other-manager", { origin: "main", manager: "another" }),
    ];
    expect(conversationTasks(todos, "main", "home", "home").map((todo) => todo.id))
      .toEqual(["dispatched", "supervised", "both"]);
  });

  describe("the panel's Needs you projection (#38861)", () => {
    let host: HTMLDivElement | null = null;
    beforeEach(async () => {
      await initI18n("en");
      localStorage.clear();
      vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
      reset();
      Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", conversations: [] } });
    });
    afterEach(() => {
      host?.remove();
      reset();
      vi.unstubAllGlobals();
      vi.restoreAllMocks();
    });

    it("keeps a quiet main-origin task in the main panel while another conversation supervises it", async () => {
      const at = "2026-12-01T01:00:00Z";
      const handedOff = task("handed-off", {
        title: "Choose the launch date", origin: "main", quiet: true, created_at: at, updated_at: at,
        supervision: { supervisor: "other", state: "needs_user", reviews: [{ at, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Needs your decision", asked_at: at },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      });
      host = document.createElement("div");
      document.body.append(host);
      vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos: [handedOff] }), { status: 200, headers: { "Content-Type": "application/json" } })));
      await refreshTodos();
      const root = createRoot(host);
      await act(async () => root.render(createElement(ConversationTasksPanel, { sid: "main", manager: defaultManager(), onClose: () => undefined })));
      expect(host.querySelector('[data-needs-row="task:handed-off"]')).not.toBeNull();
      act(() => root.unmount());

      // the origin conversation still does not own it
      host = document.createElement("div");
      document.body.append(host);
      const origin = createRoot(host);
      await act(async () => origin.render(createElement(ConversationTasksPanel, { sid: "c1", manager: defaultManager(), onClose: () => undefined })));
      expect(host.querySelector('[data-needs-row="task:handed-off"]')).toBeNull();
      act(() => origin.unmount());
    });
  });

  it("homes an expired todo_ask_ question in its asking conversation only (#1617)", () => {
    const asked = task("todo_ask_ix1", { ask: { verdict: "Q", asked_at: "", ask_conversation: "c-asker" } });
    const todos = [asked, task("todo_ask_ix2", { ask: { verdict: "Q2", asked_at: "", ask_conversation: "c-other" } })];
    expect(conversationTasks(todos, "c-asker", "home", "home").map((todo) => todo.id)).toEqual(["todo_ask_ix1"]);
    expect(conversationTasks(todos, "c-other", "home", "home").map((todo) => todo.id)).toEqual(["todo_ask_ix2"]);
  });
});
