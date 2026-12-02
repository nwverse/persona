// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { BackgroundTask, Session } from "../../lib/types";
import { QueuePanel, type QueuePanelProps } from "./QueuePanel";

let host: HTMLDivElement;
let root: Root;

const task1: BackgroundTask = {
  id: "bg-1",
  kind: "shell",
  command: "npm run dev -- --port 5173",
  started_at: new Date(Date.now() - 83_000).toISOString(),
  output_file: "/tmp/bg-1.log",
};

const task2: BackgroundTask = {
  id: "bg-2",
  kind: "monitor",
  command: "tail -f /var/log/app.log",
  started_at: new Date(Date.now() - 15_000).toISOString(),
};

function makeSession(over: Partial<Session> = {}): Session {
  return {
    machine_id: "hub",
    session_id: "c1",
    title: "Chat",
    cwd: "/tmp/repo",
    status: "working",
    state: "working",
    queued: [],
    ...over,
  } as Session;
}

async function renderPanel(props: Partial<QueuePanelProps> & { session: Session }) {
  await act(async () => {
    root.render(<QueuePanel draftKey="d1" canEdit offline={false} {...props} />);
  });
}

async function click(el: Element | null | undefined) {
  expect(el).toBeTruthy();
  await act(async () => {
    el!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
}

describe("QueuePanel background wait integration (#21108)", () => {
  beforeAll(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("zh-Hans");
  });

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders a single-line ambient wait strip before queueing and opens the inline inspector on click", async () => {
    const onStopWait = vi.fn();
    const onOpenBackgroundTask = vi.fn();
    const onCopyCommand = vi.fn();
    const onNotify = vi.fn();

    await renderPanel({
      session: makeSession({ queued: [] }),
      waitTasks: [task1, task2],
      onStopWait,
      onOpenBackgroundTask,
      onCopyCommand,
      onNotify,
    });

    expect(host.querySelector("[data-queue-panel]")).toBeTruthy();
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeTruthy();
    expect(host.querySelector("[data-queue-header]")).toBeNull();
    expect(host.querySelector("[data-queue-ambient-wait]")?.textContent).toContain("+1");
    expect(host.querySelector("[data-queue-wait-elapsed]")?.textContent?.trim()).not.toBe("");

    const toggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(toggle?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-queue-wait-inspector]")).toBeNull();

    await click(toggle);
    expect(toggle?.getAttribute("aria-expanded")).toBe("true");
    const inspector = host.querySelector("[data-queue-wait-inspector]");
    expect(inspector).toBeTruthy();
    expect(inspector?.querySelector('[data-wait-task="bg-1"]')?.textContent).toContain("npm run dev -- --port 5173");
    expect(inspector?.querySelector('[data-wait-task="bg-2"]')).toBeTruthy();

    await click(inspector?.querySelector('[data-wait-copy="bg-1"]'));
    expect(onCopyCommand).toHaveBeenCalledWith("npm run dev -- --port 5173");
    expect(onNotify).toHaveBeenCalledWith(expect.any(String), "ok");

    await click(inspector?.querySelector('[data-wait-output="bg-1"]'));
    expect(onOpenBackgroundTask).toHaveBeenCalledWith(task1);

    await click(inspector?.querySelector("[data-queue-wait-stop]"));
    expect(onStopWait).toHaveBeenCalledTimes(1);

    await click(inspector?.querySelector("[data-queue-wait-hide]"));
    expect(host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")?.getAttribute("aria-expanded")).toBe("false");
  });

  it("merges wait disclosure into the unified queued header instead of stacking two bars", async () => {
    await renderPanel({
      session: makeSession({ queued: ["Run unit tests next"] }),
      waitTasks: [task1],
    });

    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    const header = host.querySelector("[data-queue-header]");
    expect(header).toBeTruthy();
    expect(header?.textContent).toContain("已排队");
    expect(header?.textContent).not.toContain("已排队，尚未发送");
    const toggle = header?.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(toggle).toBeTruthy();
    expect(toggle?.textContent).toContain("等待");
  });

  it("falls back to waiting_fallback when task description and command are empty", async () => {
    const emptyTask: BackgroundTask = { id: "bg-empty", kind: "shell" };
    await renderPanel({
      session: makeSession({ queued: ["Wait for it"] }),
      waitTasks: [emptyTask],
    });

    const toggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(toggle?.textContent).toContain("等待后台任务");
    await click(toggle);
    expect(host.querySelector('[data-wait-task="bg-empty"]')?.textContent).toContain("命令");
  });

  it("renders amber stalled state when not background_waiting, and suppresses amber while background_waiting is true", async () => {
    const stalledAt = new Date(Date.now() - 4 * 60_000).toISOString();
    await renderPanel({
      session: makeSession({ queued: ["Follow up"], background_stalled_since: stalledAt }),
      waitTasks: [task1, task2],
    });

    const toggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(toggle?.className).toContain("bg-orange-tint");
    expect(toggle?.className).toContain("text-orange");
    expect(toggle?.textContent).toContain("+1");
    expect(toggle?.querySelector("[data-queue-wait-elapsed]")).toBeNull();

    // Expecting user-intended waiting/polling commands never flag as stalled amber.
    await renderPanel({
      session: makeSession({ queued: ["Follow up"], background_waiting: true, background_stalled_since: stalledAt }),
      waitTasks: [task1, task2],
    });
    const calmToggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(calmToggle?.className).not.toContain("bg-orange-tint");
    expect(calmToggle?.querySelector("[data-queue-wait-elapsed]")).toBeTruthy();
  });

  it("notifies error when controlled copy fails without unhandled rejection", async () => {
    const onNotify = vi.fn();
    const onCopyCommand = vi.fn().mockRejectedValue(new Error("clipboard denied"));
    await renderPanel({
      session: makeSession({ queued: [] }),
      waitTasks: [task1],
      onCopyCommand,
      onNotify,
    });
    await click(host.querySelector("[data-queue-wait-toggle]"));
    await click(host.querySelector('[data-wait-copy="bg-1"]'));
    expect(onNotify).toHaveBeenCalledWith(expect.any(String), "error");
  });

  it("shows stopping spinner and disables stop button while stoppingWait is true", async () => {
    await renderPanel({
      session: makeSession({ queued: [] }),
      waitTasks: [task1],
      onStopWait: () => {},
      stoppingWait: true,
    });
    await click(host.querySelector("[data-queue-wait-toggle]"));
    const stop = host.querySelector<HTMLButtonElement>("[data-queue-wait-stop]");
    expect(stop?.disabled).toBe(true);
    expect(stop?.querySelector("svg")).toBeNull();
  });

  it("closes inspector on Escape (respecting IME composition and open dialogs/menus) and restores toggle focus", async () => {
    await renderPanel({
      session: makeSession({ queued: [] }),
      waitTasks: [task1],
    });
    const toggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")!;
    await click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    const imeEvent = new KeyboardEvent("keydown", { key: "Escape", isComposing: true, bubbles: true, cancelable: true });
    await act(async () => {
      window.dispatchEvent(imeEvent);
    });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    const dialog = document.createElement("div");
    dialog.setAttribute("role", "dialog");
    document.body.appendChild(dialog);
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    dialog.remove();

    const lowerListener = vi.fn();
    window.addEventListener("keydown", lowerListener);
    const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    await act(async () => {
      window.dispatchEvent(esc);
      await Promise.resolve();
    });
    window.removeEventListener("keydown", lowerListener);
    expect(esc.defaultPrevented).toBe(true);
    expect(lowerListener).not.toHaveBeenCalled();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(toggle);
  });

  it("transitions from queued header back to ambient strip and unmounts when wait ends; resets open on session switch", async () => {
    await renderPanel({
      session: makeSession({ queued: ["Queued item"] }),
      waitTasks: [task1],
    });
    await click(host.querySelector("[data-queue-wait-toggle]"));
    expect(host.querySelector("[data-queue-wait-inspector]")).toBeTruthy();

    await renderPanel({
      session: makeSession({ queued: [] }),
      waitTasks: [task1],
    });
    expect(host.querySelector("[data-queue-header]")).toBeNull();
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeTruthy();

    await renderPanel({
      session: makeSession({ session_id: "c2", queued: [] }),
      waitTasks: [task1],
    });
    expect(host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")?.getAttribute("aria-expanded")).toBe("false");

    await renderPanel({
      session: makeSession({ session_id: "c2", queued: [] }),
      waitTasks: [],
    });
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
  });

  it("supports compact strip mode when only background wait tasks are active", async () => {
    await renderPanel({
      compact: true,
      session: makeSession({ queued: [] }),
      waitTasks: [task1, task2],
    });

    const panel = host.querySelector('[data-queue-strip="true"]');
    expect(panel).toBeTruthy();
    const toggle = panel?.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(toggle).toBeTruthy();
    expect(toggle?.textContent).toContain("+1");
    expect(toggle?.getAttribute("aria-expanded")).toBe("false");

    await click(toggle);
    expect(toggle?.getAttribute("aria-expanded")).toBe("true");
    expect(panel?.querySelector("[data-queue-wait-inspector]")).toBeTruthy();
  });

  it("preserves existing queued header wording without waitTasks and unmounts when both are empty", async () => {
    await renderPanel({
      session: makeSession({ queued: ["Normal queued prompt"] }),
    });
    expect(host.querySelector("[data-queue-header]")?.textContent).toContain("已排队，尚未发送");
    expect(host.querySelector("[data-queue-wait-toggle]")).toBeNull();

    await renderPanel({
      session: makeSession({ queued: [] }),
    });
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
  });
});
