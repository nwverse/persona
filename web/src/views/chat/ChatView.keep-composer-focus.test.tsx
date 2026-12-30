// @vitest-environment jsdom
// Regression tests for #36245: keep the focused composer mounted and editable across transient
// read-only / capability refreshes in the same chat while blocking every send path.
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setAgentDefaultView } from "../../lib/agent-default-view-write";
import { clearResume } from "../../lib/agent-resume";
import { COMPOSER_INPUT } from "../../lib/dock-focus";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ChatView } from "../shell/chat/ChatView";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
});
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../session/TerminalPanel", () => ({ TerminalPanel: () => <div data-test-terminal><textarea /></div> }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-30T10:00:00Z";
const machine = { id: "workstation", name: "Workstation", online: true, engine_hosts: ["orca"] };
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const writableSession = (patch: Partial<Session> = {}): Session => ({
  machine_id: machine.id,
  session_id: "s1",
  title: "Fix checkout",
  cwd: "/projects/shop",
  host: "orca",
  launcher: "claude",
  agent: "claude",
  status: "idle",
  state: "idle",
  capabilities: { read: true, send: true, terminal: true },
  ...patch,
});

const valueSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;

let host: HTMLDivElement;
let root: Root;
let fetcher: ReturnType<typeof vi.fn<(url: string, options?: RequestInit) => Promise<Response>>>;

const settle = async () => {
  await act(async () => {
    await vi.dynamicImportSettled();
    await Promise.resolve();
  });
};

const textarea = () => host.querySelector<HTMLTextAreaElement>(`textarea${COMPOSER_INPUT}`);
const sendButton = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
const sendCalls = () =>
  fetcher.mock.calls.filter(([url, opts]) =>
    opts?.method === "POST" && (String(url).includes("/messages") || String(url).endsWith("/sessions")));

const open = async (
  session: Session,
  props: Partial<ComponentProps<typeof ChatView>> = {},
  machineOnline = true,
) => {
  await act(async () => {
    applyCompleteSessions([session], [], { machines: [{ ...machine, online: machineOnline }] });
    root.render(<ChatView mid={session.machine_id} sid={session.session_id} inPage {...props} />);
  });
  await settle();
};

const refreshSession = async (session: Session, machineOnline = true) => {
  await act(async () => {
    applyCompleteSessions([session], [], { machines: [{ ...machine, online: machineOnline }] });
  });
  await settle();
};

const focusAndType = async (text: string, selection?: [number, number]) => {
  const box = textarea();
  expect(box).not.toBeNull();
  await act(async () => {
    box!.focus();
    valueSetter.call(box!, text);
    const [start, end] = selection ?? [text.length, text.length];
    box!.setSelectionRange(start, end);
    box!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(document.activeElement).toBe(box);
  return box!;
};

const pressKey = async (el: HTMLElement, init: KeyboardEventInit) => {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  await act(async () => {
    el.dispatchEvent(event);
    await Promise.resolve();
  });
  return event;
};

const assertAllSendPathsBlocked = async (box: HTMLTextAreaElement) => {
  const before = sendCalls().length;
  const btn = sendButton();
  expect(btn).not.toBeNull();
  expect(btn!.disabled).toBe(true);
  await act(async () => { btn!.click(); });

  const enterEv = await pressKey(box, { key: "Enter", keyCode: 13 });
  expect(enterEv.defaultPrevented).toBe(true);

  const ctrlEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, ctrlKey: true });
  expect(ctrlEnterEv.defaultPrevented).toBe(true);

  const metaEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, metaKey: true });
  expect(metaEnterEv.defaultPrevented).toBe(true);

  const altEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, altKey: true });
  expect(altEnterEv.defaultPrevented).toBe(true);

  // Shift+Enter remains a local newline while read-only and never sends.
  const shiftEnterEv = await pressKey(box, { key: "Enter", keyCode: 13, shiftKey: true });
  expect(shiftEnterEv.defaultPrevented).toBe(false);

  expect(sendCalls()).toHaveLength(before);
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setAgentDefaultView("chat");
  // Desktop fine pointer so Enter sends when enabled and must be blocked when read-only.
  vi.stubGlobal("matchMedia", (query: string) => ({
    media: query,
    matches: query.includes("fine"),
    addEventListener() {},
    removeEventListener() {},
  }));
  fetcher = vi.fn(async (url: string, options?: RequestInit) => {
    if (url.includes("/items")) {
      return json({ items: [{ id: "m1", seq: 1, role: "assistant", kind: "text", text: "Ready.", ts: at }] });
    }
    if (options?.method === "POST") return json({ delivered: true, session: writableSession() });
    return json({});
  });
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearResume(machine.id, "s1");
  setAgentDefaultView("chat");
  vi.unstubAllGlobals();
});

describe("ChatView composer focus preservation on transient read-only refreshes (#36245)", () => {
  it("preserves textarea, focus, selection, IME, and draft across readOnlyContinue refresh and recovery without auto-sending", async () => {
    const base = writableSession();
    await open(base);
    const initialBox = await focusAndType("Draft before refresh", [6, 12]);

    await act(async () => {
      initialBox.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "中" }));
    });

    const reason = "The terminal is no longer available.";
    await refreshSession({
      ...base,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: reason,
    });

    // Exact same textarea stays mounted, focused, editable, with selection and draft intact.
    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(6);
    expect(initialBox.selectionEnd).toBe(12);
    expect(initialBox.value).toBe("Draft before refresh");
    // Read-only reason is visible in the composer area.
    expect(host.textContent).toContain(reason);

    // Finish IME composition and continue editing while temporarily read-only.
    await act(async () => {
      valueSetter.call(initialBox, "Draft 中文 refresh");
      initialBox.setSelectionRange(8, 8);
      initialBox.dispatchEvent(new Event("input", { bubbles: true }));
      initialBox.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "中文" }));
    });
    expect(initialBox.value).toBe("Draft 中文 refresh");
    expect(document.activeElement).toBe(initialBox);

    // Wait past Safari post-composition tail window before testing send blocking.
    const realNow = performance.now();
    vi.spyOn(performance, "now").mockReturnValue(realNow + 500);
    try {
      await assertAllSendPathsBlocked(initialBox);

      // Session recovers: same textarea, focus and draft preserved, and NEVER auto-sends.
      await refreshSession(base);
      expect(textarea()).toBe(initialBox);
      expect(initialBox.disabled).toBe(false);
      expect(document.activeElement).toBe(initialBox);
      expect(initialBox.value).toBe("Draft 中文 refresh");
      expect(sendCalls()).toHaveLength(0);
      expect(sendButton()?.disabled).toBe(false);

      // Explicit user send works normally after recovery.
      await act(async () => { sendButton()!.click(); });
      await settle();
      expect(sendCalls()).toHaveLength(1);
    } finally {
      vi.restoreAllMocks();
    }
  });

  it("preserves focus across childReadOnly refresh and exits cleanly on deliberate blur", async () => {
    const child = writableSession({
      session_id: "sub-1",
      is_subagent: true,
      parent_session_id: "parent-1",
      capabilities: { read: true, send: true },
    });
    await open(child);
    const initialBox = await focusAndType("Subagent note", [2, 8]);

    const reason = "Subagent finished.";
    await refreshSession({
      ...child,
      capabilities: { read: true, send: false },
      read_only_reason: reason,
    });

    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(2);
    expect(initialBox.selectionEnd).toBe(8);
    expect(host.textContent).toContain(reason);
    await assertAllSendPathsBlocked(initialBox);

    // Recovering restores sending without auto-sending.
    await refreshSession(child);
    expect(textarea()).toBe(initialBox);
    expect(document.activeElement).toBe(initialBox);
    expect(sendCalls()).toHaveLength(0);
    expect(sendButton()?.disabled).toBe(false);

    // Refresh to read-only again, then deliberately blur -> shows subagent read-only line.
    await refreshSession({ ...child, capabilities: { read: true, send: false }, read_only_reason: reason });
    expect(textarea()).toBe(initialBox);
    await act(async () => { initialBox.blur(); });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-subagent-readonly-line]")?.textContent).toContain(reason);
  });

  it("preserves focus across Codex and Claude readOnlyTakeover refreshes while keeping takeover controls reachable", async () => {
    const codex = writableSession({
      session_id: "codex-1",
      agent: "codex",
      capabilities: { read: true, send: true, terminal: true },
    });
    await open(codex);
    const initialBox = await focusAndType("Codex draft", [0, 5]);

    await refreshSession({
      ...codex,
      source_kind: "codex_history",
      capabilities: { read: true, send: false, terminal: false, takeover: { running: false, can_resume: true } },
    });

    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(0);
    expect(initialBox.selectionEnd).toBe(5);
    // Takeover bar stays visible within reach above the composer.
    expect(host.querySelector("[data-codex-readonly-line]")).not.toBeNull();
    await assertAllSendPathsBlocked(initialBox);

    // Recovery does not auto-send.
    await refreshSession(codex);
    expect(textarea()).toBe(initialBox);
    expect(document.activeElement).toBe(initialBox);
    expect(sendCalls()).toHaveLength(0);

    // Claude takeover transition while typing also keeps focus and exposes takeover bar.
    const claude = writableSession({
      session_id: "claude-1",
      agent: "claude",
      source_kind: "claude_cli",
      can_fork: true,
      capabilities: { read: true, send: true },
    });
    await open(claude);
    const claudeBox = await focusAndType("Claude draft", [1, 6]);
    await refreshSession({
      ...claude,
      capabilities: { read: true, send: false, claude_takeover: { running: false, can_resume: true } },
    });
    expect(textarea()).toBe(claudeBox);
    expect(claudeBox.disabled).toBe(false);
    expect(document.activeElement).toBe(claudeBox);
    expect(host.querySelector("[data-claude-takeover-line]")).not.toBeNull();
    await assertAllSendPathsBlocked(claudeBox);

    // Deliberate blur exits focus-preservation and leaves only the takeover bar.
    await act(async () => { claudeBox.blur(); });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-claude-takeover-line]")).not.toBeNull();
  });

  it("preserves focus when send becomes false without offlineLine (e.g. unknown capabilities)", async () => {
    const base = writableSession();
    await open(base);
    const initialBox = await focusAndType("Unknown refresh draft", [4, 11]);

    await refreshSession({
      ...base,
      status: "unknown",
      state: "offline",
      capabilities: { read: false, send: false, terminal: false },
    });

    expect(textarea()).toBe(initialBox);
    expect(initialBox.disabled).toBe(false);
    expect(document.activeElement).toBe(initialBox);
    expect(initialBox.selectionStart).toBe(4);
    expect(initialBox.selectionEnd).toBe(11);
    await assertAllSendPathsBlocked(initialBox);

    await refreshSession(base);
    expect(textarea()).toBe(initialBox);
    expect(document.activeElement).toBe(initialBox);
    expect(sendCalls()).toHaveLength(0);
  });

  it("preserves focus across terminal availability changes (stopped-agent terminal drop and defaultView=term flip)", async () => {
    // 1. Stopped resumable Agent temporarily loses terminal capability while typing.
    const resumable = writableSession({
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: true },
    });
    await open(resumable);
    const box1 = await focusAndType("Resume prompt", [0, 6]);

    await refreshSession({ ...resumable, capabilities: { read: true, send: false, terminal: false } });
    expect(textarea()).toBe(box1);
    expect(box1.disabled).toBe(false);
    expect(document.activeElement).toBe(box1);
    expect(box1.selectionStart).toBe(0);
    expect(box1.selectionEnd).toBe(6);
    await assertAllSendPathsBlocked(box1);

    await refreshSession(resumable);
    expect(textarea()).toBe(box1);
    expect(document.activeElement).toBe(box1);
    expect(sendCalls()).toHaveLength(0);

    // 2. User has defaultView="term" and starts typing while terminal is unavailable;
    //    when terminal becomes available, ChatView must not yank view to Terminal or steal focus.
    act(() => setAgentDefaultView("term"));
    const noTerm = writableSession({
      session_id: "s-term-flip",
      capabilities: { read: true, send: true, terminal: false },
    });
    await open(noTerm);
    const box2 = await focusAndType("Keep me in chat", [5, 10]);

    await refreshSession({ ...noTerm, capabilities: { read: true, send: true, terminal: true } });
    expect(textarea()).toBe(box2);
    expect(document.activeElement).toBe(box2);
    expect(box2.closest("[inert]")).toBeNull();
    expect(box2.value).toBe("Keep me in chat");
  });

  it("keeps genuinely read-only chats unchanged on open, and exits focus-hold on blur or chat switch", async () => {
    const readOnly: Session = writableSession({
      session_id: "ro-open",
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "External read-only session.",
    });

    // Opening a genuinely read-only chat renders ReadOnlyAgentLine with no textarea.
    await open(readOnly);
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("External read-only session.");

    // Switching from an actively focused writable chat to a read-only chat exits focus-hold.
    const writable = writableSession({ session_id: "w-1" });
    await open(writable);
    const box = await focusAndType("Typing in w-1");

    await refreshSession({
      ...writable,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Temporarily read-only.",
    });
    expect(textarea()).toBe(box);

    // Switching to another read-only session shows its normal read-only line.
    await open(readOnly);
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("External read-only session.");

    // Returning to writable, holding focus across read-only refresh, then blurring shows ReadOnlyAgentLine.
    await open(writable);
    const boxAgain = await focusAndType("Hold then blur");
    await refreshSession({
      ...writable,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false, terminal: false },
      read_only_reason: "Temporarily read-only.",
    });
    expect(textarea()).toBe(boxAgain);
    await act(async () => { boxAgain.blur(); });
    await settle();
    expect(textarea()).toBeNull();
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain("Temporarily read-only.");
    expect(host.querySelector("[data-readonly-agent-line]")?.textContent).toContain(t("chat-readonly-agent.start_new"));
  });
});
