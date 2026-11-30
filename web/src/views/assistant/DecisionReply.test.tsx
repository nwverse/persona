// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { COMPOSITION_TAIL_MS } from "../../lib/ime";
import { getState, reset } from "../../lib/store";
import type { TodoAsk } from "../../lib/todos";
import { DecisionReply, decisionReplyTarget, type ReplyTodo } from "./DecisionReply";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-11-10T08:00:00Z";
const ASK: TodoAsk = {
  outcome: "decide",
  verdict: "Needs your decision: pick a schedule",
  question: "Ship on Monday or Thursday?",
  asked_at: AT,
  options: [
    { label: "Monday", leads_to: "ships earlier" },
    { label: "Thursday", leads_to: "more soak time" },
  ],
};

function makeTodo(overrides: Partial<ReplyTodo> = {}): ReplyTodo {
  return {
    id: "todo-reply-1",
    title: "Release schedule",
    origin: "conv-main",
    ...overrides,
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  reset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const flush = () => act(async () => {
  for (let i = 0; i < 4; i++) await Promise.resolve();
});

function setTextarea(el: HTMLTextAreaElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function keyDown(el: HTMLElement, init: KeyboardEventInit & { keyCode?: number }) {
  const ev = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  if (init.keyCode !== undefined) {
    Object.defineProperty(ev, "keyCode", { value: init.keyCode });
  }
  act(() => { el.dispatchEvent(ev); });
  return ev;
}

describe("decisionReplyTarget", () => {
  it("resolves a projected decision ask matching the exact round string", () => {
    const todo = makeTodo({
      origin: undefined,
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 0,
        asks: [{ id: `todo:decision@${AT}`, kind: "decision", home: "todo", round: AT }],
      },
    });
    expect(decisionReplyTarget(todo, ASK, false)).toEqual({ askId: `todo:decision@${AT}` });
  });

  it("matches equivalent RFC3339 timestamps with different offsets or trailing fractional zeros", () => {
    const variants = [
      { askAt: "2026-11-10T08:00:00Z", viewRound: "2026-11-10T08:00:00.000Z" },
      { askAt: "2026-11-10T08:00:00Z", viewRound: "2026-11-10T16:00:00+08:00" },
      { askAt: "2026-11-10T08:00:00.123000Z", viewRound: "2026-11-10T08:00:00.123Z" },
      { askAt: "2026-11-10T08:00:00.123456789Z", viewRound: "2026-11-10T08:00:00.123456789+00:00" },
    ];
    for (const { askAt, viewRound } of variants) {
      const id = `todo:decision@${viewRound}`;
      const todo = makeTodo({
        origin: undefined,
        view: {
          phase: "needs_you",
          section: "needs_you",
          reason: "owner_decides",
          rank: 0,
          asks: [{ id, kind: "decision", home: "todo", round: viewRound }],
        },
      });
      expect(decisionReplyTarget(todo, { ...ASK, asked_at: askAt }, false)).toEqual({ askId: id });
    }
  });

  it("does not equate distinct sub-millisecond timestamps", () => {
    const todo = makeTodo({
      origin: undefined,
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 0,
        asks: [{ id: "todo:decision@2026-11-10T08:00:00.123456788Z", kind: "decision", home: "todo", round: "2026-11-10T08:00:00.123456788Z" }],
      },
    });
    expect(decisionReplyTarget(todo, { ...ASK, asked_at: "2026-11-10T08:00:00.123456789Z" }, false)).toBeUndefined();
  });

  it("ignores lifted step asks and empty ask ids on a parent todo", () => {
    const todo = makeTodo({
      origin: "conv-parent",
      view: {
        phase: "needs_you",
        section: "needs_you",
        reason: "owner_decides",
        rank: 0,
        asks: [
          { id: "", kind: "decision", home: "todo", round: AT },
          { id: `step:child-1/todo:decision@${AT}`, kind: "decision", home: "todo", round: AT },
        ],
      },
    });
    expect(decisionReplyTarget(todo, ASK, false)).toEqual({ conversation: "conv-parent" });
  });

  it("falls back to todo:decision@<asked_at> when origin and view are absent on a todo_asks-capable hub", () => {
    const standalone = makeTodo({ origin: undefined, view: undefined });
    expect(decisionReplyTarget(standalone, ASK, false)).toBeUndefined();
    expect(decisionReplyTarget(standalone, ASK, true)).toEqual({ askId: `todo:decision@${AT}` });

    Object.assign(getState() as unknown as Record<string, unknown>, { features: ["todo_asks"] });
    expect(decisionReplyTarget(standalone, ASK)).toEqual({ askId: `todo:decision@${AT}` });
  });
});

describe("DecisionReply keyboard, IME safety, and error handling", () => {
  it("submits on plain Enter and Cmd/Ctrl+Enter, preserves newlines on Shift+Enter, and blurs on Escape", async () => {
    const requests: { url: string; body: unknown; manager: string | null }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        const headers = new Headers(init.headers);
        requests.push({ url: String(url), body: JSON.parse(String(init.body)), manager: headers.get("X-Persona-Manager") });
        return new Response(JSON.stringify({ outcome: "answered", ask: `todo:decision@${AT}` }), { headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
    }));

    const onAnswered = vi.fn();
    const outerKeyDown = vi.fn();
    window.addEventListener("keydown", outerKeyDown);

    try {
      act(() => root.render(
        <div onKeyDown={outerKeyDown}>
          <DecisionReply
            id="reply-kb"
            todo={makeTodo({ manager: "ops" })}
            ask={ASK}
            target={{ askId: `todo:decision@${AT}` }}
            onAnswered={onAnswered}
          />
        </div>,
      ));

      const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
      act(() => { textarea.focus(); });
      expect(document.activeElement).toBe(textarea);

      // Escape blurs without bubbling to parent or window handlers.
      keyDown(textarea, { key: "Escape" });
      expect(document.activeElement).not.toBe(textarea);
      expect(outerKeyDown).not.toHaveBeenCalled();

      // Shift+Enter and Alt+Enter do not submit.
      setTextarea(textarea, "Line 1");
      keyDown(textarea, { key: "Enter", shiftKey: true });
      keyDown(textarea, { key: "Enter", altKey: true });
      expect(requests).toHaveLength(0);

      // Plain Enter submits and sends X-Persona-Manager.
      keyDown(textarea, { key: "Enter" });
      await flush();
      expect(requests).toEqual([{
        url: `/api/v1/todos/todo-reply-1/asks/${encodeURIComponent(`todo:decision@${AT}`)}/answer`,
        body: { text: "Line 1" },
        manager: "ops",
      }]);
      expect(onAnswered).toHaveBeenCalledTimes(1);
      expect(host.querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.answer_recorded"));
    } finally {
      window.removeEventListener("keydown", outerKeyDown);
    }
  });

  it("blocks Enter submission during IME composition and throughout the post-compositionend tail", async () => {
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        posts.push(String(url));
        return new Response(JSON.stringify({ item: { id: "r1" } }), { headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
    }));

    let now = 1_000;
    vi.spyOn(performance, "now").mockImplementation(() => now);

    act(() => root.render(
      <DecisionReply
        id="reply-ime"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Wait until Friday");

    // Browser isComposing / Safari keyCode 229.
    keyDown(textarea, { key: "Enter", isComposing: true });
    keyDown(textarea, { key: "Enter", keyCode: 229 });
    expect(posts).toHaveLength(0);

    // Active compositionstart -> Enter -> compositionend.
    act(() => { textarea.dispatchEvent(new Event("compositionstart", { bubbles: true })); });
    keyDown(textarea, { key: "Enter" });
    expect(posts).toHaveLength(0);

    act(() => { textarea.dispatchEvent(new Event("compositionend", { bubbles: true })); });
    // Immediately after compositionend (Safari/WKWebView tail): still blocked.
    now += COMPOSITION_TAIL_MS - 1;
    keyDown(textarea, { key: "Enter" });
    expect(posts).toHaveLength(0);

    // Once past the tail window, Cmd/Ctrl+Enter submits cleanly.
    now += 2;
    keyDown(textarea, { key: "Enter", metaKey: true });
    await flush();
    expect(posts).toEqual(["/api/v1/assistant/conversations/conv-main/route"]);
  });

  it("locks the composer and reports unconfirmed delivery on transient failures", async () => {
    vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === "POST") throw new TypeError("Failed to fetch");
      return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
    }));

    const onUncertainChange = vi.fn();
    act(() => root.render(
      <DecisionReply
        id="reply-transient"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        onUncertainChange={onUncertainChange}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Proceed with canary");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    await flush();

    expect(onUncertainChange).toHaveBeenCalledWith(true);
    expect(textarea.readOnly).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    expect(host.querySelector("[role=alert]")?.textContent).toBe(t("assistant-decisionrow.reply_unconfirmed"));
  });

  it("respects shared admission lock and external disabled state", async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ ok: true }), { headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    const admission = { current: true };

    act(() => root.render(
      <DecisionReply
        id="reply-locked"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        admission={admission}
        disabled={false}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Blocked by admission");
    keyDown(textarea, { key: "Enter" });
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();

    admission.current = false;
    act(() => root.render(
      <DecisionReply
        id="reply-locked"
        todo={makeTodo()}
        ask={ASK}
        target={{ conversation: "conv-main" }}
        admission={admission}
        disabled
      />,
    ));
    expect(textarea.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    keyDown(textarea, { key: "Enter" });
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("re-enables after non-transient refusal while preserving ApiError details", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(
      JSON.stringify({ code: "accept_not_taken", error: "Agent unavailable" }),
      { status: 502, headers: { "Content-Type": "application/json" } },
    )));

    const onUncertainChange = vi.fn();
    act(() => root.render(
      <DecisionReply
        id="reply-refused"
        todo={makeTodo()}
        ask={ASK}
        target={{ askId: `todo:decision@${AT}` }}
        onUncertainChange={onUncertainChange}
      />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Keep current config");
    act(() => host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    await flush();

    expect(onUncertainChange).not.toHaveBeenCalled();
    expect(textarea.readOnly).toBe(false);
    expect(textarea.value).toBe("Keep current config");
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(false);
    expect(host.querySelector("[role=alert]")?.textContent).toBe(
      t("assistant-decisionrow.failed", { error: errorText(new ApiError(502, "Agent unavailable", { code: "accept_not_taken" })) }),
    );
  });
});
