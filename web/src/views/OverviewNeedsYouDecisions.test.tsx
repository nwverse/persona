// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { reset } from "../lib/store";
import type { Todo } from "../lib/todos";
import { OverviewNeedsYouDecisions } from "./OverviewNeedsYouDecisions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-01T10:00:00Z";
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  reset();
  vi.unstubAllGlobals();
});

describe("OverviewNeedsYouDecisions", () => {
  it("shows direction label, links to to-do detail, and submits safe decision options", async () => {
    const calls: { url: string; method?: string; body?: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url: String(url), method: init?.method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      return Response.json({ todos: [] });
    }));

    const safeDecision: Todo = {
      id: "todo_safe_1",
      title: "Roll out canary build",
      origin: "dir-search",
      effective_direction_id: "dir-search",
      effective_direction_name: "Search Platform",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-search", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose rollout ratio" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Needs decision",
        question: "Proceed with 50% rollout?",
        recommend: "Roll out 50%",
        options: [{ label: "Roll out 50%" }, { label: "Hold at 10%" }],
      },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[safeDecision]} />));

    const card = host.querySelector('[data-overview-decision="todo_safe_1"]')!;
    expect(card).not.toBeNull();
    expect(card.querySelector("[data-overview-decision-direction]")?.textContent).toBe("Search Platform");
    expect(card.textContent).toContain("Proceed with 50% rollout?");
    expect(card.querySelector<HTMLAnchorElement>("a")?.getAttribute("href")).toBe("/todos?id=todo_safe_1");

    const pickBtn = [...card.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Hold at 10%"));
    expect(pickBtn).toBeDefined();
    await act(async () => pickBtn!.click());

    const acceptCall = calls.find((c) => c.url.includes("/todos/todo_safe_1/accept") && c.method === "POST");
    expect(acceptCall?.body).toEqual({ asked_at: at, option: "Hold at 10%" });
    expect(card.textContent).toContain(t("home.answered", { answer: "Hold at 10%" }));
  });

  it("opens detail for review on irreversible or card-less review-only needs_user tasks instead of one-tap submit", async () => {
    const fetchMock = vi.fn(async () => Response.json({}));
    vi.stubGlobal("fetch", fetchMock);

    const irreversible: Todo = {
      id: "todo_irrev",
      title: "Drop archived shard",
      origin: "dir-storage",
      effective_direction_id: "dir-storage",
      effective_direction_name: "Storage",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-storage", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Irreversible cleanup" }] },
      ask: {
        outcome: "decide",
        asked_at: at,
        verdict: "Irreversible cleanup",
        why_owner: "irreversible",
        options: [{ label: "Delete" }, { label: "Keep" }],
      },
    };
    const reviewOnly: Todo = {
      id: "todo_nocard",
      title: "Confirm external notice",
      origin: "dir-ops",
      effective_direction_id: "dir-ops",
      effective_direction_name: "Ops",
      created_at: at,
      updated_at: at,
      supervision: { supervisor: "dir-ops", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "No chat card sent; confirm plan" }] },
    };

    act(() => root.render(<OverviewNeedsYouDecisions todos={[irreversible, reviewOnly]} />));

    const irrevCard = host.querySelector('[data-overview-decision="todo_irrev"]')!;
    expect(irrevCard.textContent).not.toContain("Delete");
    const reviewBtn = [...irrevCard.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("approval-impact.review"));
    expect(reviewBtn).toBeDefined();
    await act(async () => reviewBtn!.click());
    expect(location.pathname + location.search).toBe("/todos?id=todo_irrev");
    expect(fetchMock).not.toHaveBeenCalled();

    const noCardEl = host.querySelector('[data-overview-decision="todo_nocard"]')!;
    expect(noCardEl.querySelector("[data-overview-decision-direction]")?.textContent).toBe("Ops");
    expect(noCardEl.textContent).toContain("No chat card sent; confirm plan");
  });
});
