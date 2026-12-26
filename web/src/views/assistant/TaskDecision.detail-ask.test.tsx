// @vitest-environment jsdom
// A narrow waiting row can arrive without its ask; the detail read brings the decision and the row renders it (#42750).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { reset } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import { TaskDecision } from "./TaskDecision";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
if (!(globalThis as typeof globalThis & { ResizeObserver?: unknown }).ResizeObserver) {
  (globalThis as typeof globalThis & { ResizeObserver: typeof ResizeObserver }).ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
}

const at = "2026-12-22T08:00:00Z";
const detailAsk: TodoAsk = {
  outcome: "decide",
  verdict: "Needs your decision",
  recommend: "10% first",
  asked_at: at,
  question: "Release to everyone now, or to 10% first?",
  why_owner: "priority",
  options: [
    { label: "10% first", leads_to: "one more day" },
    { label: "Everyone now", leads_to: "ships today" },
  ],
};

let host: HTMLDivElement;
let root: Root;
let detailReads: string[];

async function render(el: React.ReactNode) {
  await act(async () => root.render(el));
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
}

describe("TaskDecision asks brought by the detail read (#42750)", () => {
  beforeEach(async () => {
    await initI18n("en");
    detailReads = [];
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    reset();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("en");
  });

  it("renders the decision options from the detail when the list row has no ask", async () => {
    const listed = {
      id: "todo-detail-ask",
      title: "Release verification",
      manager: "m1",
      created_at: at,
      updated_at: at,
      card_version: "v1",
      supervision: { supervisor: "c1", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose" }] },
      decision_review: { review_at: at },
    } as Todo;
    const full: Todo = { ...listed, ask: detailAsk };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/todos/todo-detail-ask")) {
        detailReads.push(url);
        return Response.json({ todo: full });
      }
      return Response.json({});
    }));

    await render(<TaskDecision todo={listed} />);

    expect(detailReads).toHaveLength(1);
    expect(host.textContent).toContain(detailAsk.question);
    expect(host.textContent).toContain("10% first");
    expect(host.textContent).not.toContain(t("assistant-decisionrow.missing_options"));
  });
});
