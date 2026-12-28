// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Task } from "../../../lib/routines";
import * as entries from "../../../lib/space-entries";
import { SpaceTasksEntryPanel } from "./SpaceTasksEntryPanel";

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  return {
    ...actual,
    listAssistantTasks: vi.fn(),
    createSpaceTask: vi.fn(),
    setSpaceTaskEnabled: vi.fn(),
    deleteAssistantTask: vi.fn(),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const taskOf = (id: string, title: string, space: string, enabled = true): Task => ({
  id,
  title,
  prompt: "Check status",
  repeat: "daily",
  time: "09:00",
  weekdays: [],
  enabled,
  space,
  fresh_each_run: false,
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const typeInto = (node: HTMLInputElement | HTMLTextAreaElement, value: string) =>
  act(async () => {
    const proto = node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(node, value);
    node.dispatchEvent(new Event("input", { bubbles: true }));
  });

beforeEach(() => {
  vi.resetAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("SpaceTasksEntryPanel", () => {
  it("prevents stale space load responses from overwriting a newly selected space", async () => {
    let resolveAlpha!: (tasks: Task[]) => void;
    let resolveBeta!: (tasks: Task[]) => void;
    vi.mocked(entries.listAssistantTasks)
      .mockImplementationOnce(() => new Promise<Task[]>((r) => { resolveAlpha = r; }))
      .mockImplementationOnce(() => new Promise<Task[]>((r) => { resolveBeta = r; }));

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="beta" spaceTitle="Beta" />);
    });

    resolveBeta([taskOf("t-beta", "Beta routine", "beta")]);
    await flush();
    expect(host.textContent).toContain("Beta routine");

    // Slow response for alpha arrives later and must not replace beta's list.
    resolveAlpha([taskOf("t-alpha", "Alpha routine", "alpha")]);
    await flush();
    expect(host.textContent).toContain("Beta routine");
    expect(host.textContent).not.toContain("Alpha routine");
  });

  it("prevents rapid double-clicks on create, toggle, and delete confirm from sending duplicate mutations", async () => {
    const alphaTask = taskOf("t-1", "Morning check", "alpha", true);
    let resolveCreate!: (task: Task) => void;
    let resolveToggle!: (task: Task) => void;
    let resolveDelete!: () => void;

    vi.mocked(entries.listAssistantTasks).mockResolvedValue([alphaTask]);
    vi.mocked(entries.createSpaceTask).mockImplementation(() => new Promise<Task>((r) => { resolveCreate = r; }));
    vi.mocked(entries.setSpaceTaskEnabled).mockImplementation(() => new Promise<Task>((r) => { resolveToggle = r; }));
    vi.mocked(entries.deleteAssistantTask).mockImplementation(() => new Promise<void>((r) => { resolveDelete = r; }));

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" />);
    });
    await flush();

    await typeInto(host.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, "Daily digest");
    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, "Summarize updates");
    const createBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-create"]')!;
    await act(async () => {
      createBtn.click();
      createBtn.click();
    });
    expect(entries.createSpaceTask).toHaveBeenCalledTimes(1);
    resolveCreate(taskOf("t-2", "Daily digest", "alpha"));
    await flush();

    const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-list"] [role="switch"]')!;
    await act(async () => {
      toggleBtn.click();
      toggleBtn.click();
    });
    expect(entries.setSpaceTaskEnabled).toHaveBeenCalledTimes(1);
    resolveToggle({ ...alphaTask, enabled: false });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete"]')!.click();
    });
    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete-confirm"]')!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(entries.deleteAssistantTask).toHaveBeenCalledTimes(1);
    resolveDelete();
    await flush();
  });

  it("resets delete confirmation on space switch and suppresses onMutated after unmount", async () => {
    let resolveCreate!: (task: Task) => void;
    const onMutated = vi.fn();
    vi.mocked(entries.listAssistantTasks).mockResolvedValue([
      taskOf("t-1", "Alpha routine", "alpha"),
      taskOf("t-2", "Beta routine", "beta"),
    ]);
    vi.mocked(entries.createSpaceTask).mockImplementation(() => new Promise<Task>((r) => { resolveCreate = r; }));

    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="alpha" spaceTitle="Alpha" onMutated={onMutated} />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-delete"]')!.click();
    });
    expect(host.querySelector('[data-testid="space-task-delete-confirm"]')).not.toBeNull();

    // Switching space clears any armed delete confirmation from the previous space.
    await act(async () => {
      root.render(<SpaceTasksEntryPanel slug="beta" spaceTitle="Beta" onMutated={onMutated} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="space-task-delete-confirm"]')).toBeNull();

    // Unmounting while createSpaceTask is pending must not call onMutated on late completion.
    await typeInto(host.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, "Late task");
    await typeInto(host.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, "Run late");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-task-create"]')!.click();
    });
    act(() => root.unmount());
    resolveCreate(taskOf("t-3", "Late task", "beta"));
    await flush();
    expect(onMutated).not.toHaveBeenCalled();
  });
});
