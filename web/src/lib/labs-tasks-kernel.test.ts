// @vitest-environment jsdom
// Tests for the tasks_kernel Assistant Labs adapter (#19908).
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import { parseDocument } from "./configuration/contract";
import {
  getTasksKernelState,
  resetTasksKernelStateForTest,
  tasksKernelLabsSource,
} from "./labs-tasks-kernel";
import { chooseManager, MANAGER_HEADER } from "./manager-choice";

const hubHandlers = new Map<string, Set<(event: Record<string, unknown>) => void>>();

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
vi.mock("./store", async (original) => ({
  ...await original<typeof import("./store")>(),
  patchAssistant: vi.fn(),
  onHubEvent: vi.fn((type: string, fn: (event: Record<string, unknown>) => void) => {
    let set = hubHandlers.get(type);
    if (!set) {
      set = new Set();
      hubHandlers.set(type, set);
    }
    set.add(fn);
    return () => {
      set?.delete(fn);
    };
  }),
}));

import { patchAssistant } from "./store";

afterEach(() => {
  vi.resetAllMocks();
  hubHandlers.clear();
  resetTasksKernelStateForTest();
  chooseManager(null);
});

describe("tasksKernelLabsSource", () => {
  it("reads default-off tasks_kernel, writes toggles and Reset via PUT /api/v1/assistant, and updates store snapshot", async () => {
    const request = vi.mocked(api);
    chooseManager("alpha");

    const source = tasksKernelLabsSource("alpha");
    expect(source.key).toBe("labs:assistant-tasks-kernel:alpha");

    request.mockResolvedValueOnce({ manager: "alpha", tasks_kernel: false });
    const { doc } = parseDocument(await source.read());
    expect(doc.id).toBe("assistant-tasks-kernel");
    expect(doc.values.tasks_kernel).toBe(false);
    expect(doc.groups[0]!.fields[0]!).toMatchObject({ default: false });
    expect(doc.groups[0]!.fields[0]!.read_only).toBeUndefined();
    expect(getTasksKernelState("alpha")).toEqual({ supported: true, enabled: false });
    expect(request).toHaveBeenCalledWith("/assistant", expect.objectContaining({ headers: { [MANAGER_HEADER]: "alpha" } }));

    request.mockResolvedValueOnce({ manager: "alpha", tasks_kernel: true });
    const { doc: turnedOn } = parseDocument(await source.update({ ...doc, changes: { tasks_kernel: true } }));
    expect(turnedOn.values.tasks_kernel).toBe(true);
    expect(getTasksKernelState("alpha")).toEqual({ supported: true, enabled: true });
    expect(patchAssistant).toHaveBeenCalledWith({ tasks_kernel: true });
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      method: "PUT",
      headers: { [MANAGER_HEADER]: "alpha" },
      json: { tasks_kernel: true },
    }));

    request.mockResolvedValueOnce({ manager: "alpha", tasks_kernel: false });
    const { doc: resetDoc } = parseDocument(await source.update({ ...turnedOn, reset: ["tasks_kernel"] }));
    expect(resetDoc.values.tasks_kernel).toBe(false);
    expect(getTasksKernelState("alpha")).toEqual({ supported: true, enabled: false });
    expect(patchAssistant).toHaveBeenLastCalledWith({ tasks_kernel: false });
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      method: "PUT",
      json: { tasks_kernel: false },
    }));
  });

  it("marks tasks_kernel read-only when an older manager omits the flag", async () => {
    vi.mocked(api).mockResolvedValueOnce({ manager: "legacy" });
    const source = tasksKernelLabsSource("legacy");
    const { doc } = parseDocument(await source.read());
    expect(doc.values.tasks_kernel).toBe(false);
    expect(doc.groups[0]!.fields[0]!.read_only).toBe(true);
    expect(getTasksKernelState("legacy")).toEqual({ supported: false, enabled: false });
  });

  it("refuses responses from a different manager and subscribes to matching assistant_settings events", async () => {
    vi.mocked(api).mockResolvedValueOnce({ manager: "other", tasks_kernel: false });
    const source = tasksKernelLabsSource("alpha");
    await expect(source.read()).rejects.toMatchObject({ code: "configuration_unavailable" });

    const changed = vi.fn();
    const unsub = source.subscribe!(changed);
    for (const fn of hubHandlers.get("assistant_settings") ?? []) fn({ manager: "other" });
    expect(changed).not.toHaveBeenCalled();
    for (const fn of hubHandlers.get("assistant_settings") ?? []) fn({ manager: "alpha" });
    expect(changed).toHaveBeenCalledTimes(1);
    unsub();
  });
});
