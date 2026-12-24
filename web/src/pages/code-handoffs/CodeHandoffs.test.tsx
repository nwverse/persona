// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { CodeHandoffs, type CodeHandoff, type CodeHandoffList } from "./CodeHandoffs";

const mocks = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("../../lib/api", async (original) => ({ ...(await original<typeof import("../../lib/api")>()), api: mocks.api }));

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  mocks.api.mockReset();
});

function handoff(over: Partial<CodeHandoff>): CodeHandoff {
  return {
    id: "ho_0123456789abcdef01234567", phase: "sent", source: { id: "a", name: "Laptop", online: true }, target: { id: "b", name: "Builder", online: true },
    repository: "project", commit: "0123456789abcdef", dirs: ["app"], access: "edit", files: 3, bytes: 2048,
    created_at: "2026-12-24T10:00:00Z", expires_at: "2026-12-31T10:00:00Z", ...over,
  };
}

async function show(list: CodeHandoffList) {
  mocks.api.mockResolvedValue(list);
  await act(async () => root.render(<CodeHandoffs manager="m" />));
}

const buttons = () => [...host.querySelectorAll("button")].map((b) => b.textContent);

it("draws nothing while the feature is off and unused, or unknown to the manager", async () => {
  await show({ enabled: false, handoffs: [] });
  expect(host.innerHTML).toBe("");
  mocks.api.mockRejectedValue(new Error("404"));
  await act(async () => root.render(<CodeHandoffs key="old" manager="old" />));
  expect(host.innerHTML).toBe("");
});

it("keeps what is there in sight after the feature was turned off", async () => {
  await show({ enabled: false, handoffs: [handoff({ phase: "closed", reason: "expired", unreturned: 2, can_return: true, can_discard: true })] });
  expect(host.textContent).toContain("project");
  expect(buttons()).toHaveLength(2);
});

it("never calls a copy deleted before the computer said so", async () => {
  const away = { id: "b", name: "Builder", online: false };
  await show({ enabled: true, handoffs: [handoff({ phase: "deleting", target: away })] });
  const waiting = host.textContent;
  await show({ enabled: true, handoffs: [] });
  await act(async () => root.render(<CodeHandoffs key="2" manager="m" />));
  await show({ enabled: true, handoffs: [handoff({ phase: "deleted", deleted: { files: 4, bytes: 10, at: "2026-12-24T11:00:00Z" } })] });
  await act(async () => root.render(<CodeHandoffs key="3" manager="m" />));
  expect(waiting).not.toBe(host.textContent);
  expect(waiting).toContain("Builder");
  expect(host.querySelector(".bg-green-tint")).not.toBeNull();
});

it("shows only the steps the manager opened and asks before it gives changes up", async () => {
  await show({ enabled: true, handoffs: [handoff({ phase: "closed", reason: "revoked", unreturned: 2, can_discard: true })] });
  expect(buttons()).toHaveLength(1);
  await act(async () => host.querySelector("button")!.click());
  expect(mocks.api).toHaveBeenCalledTimes(1);
  const confirm = [...document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].at(-1)!;
  await act(async () => confirm.click());
  expect(mocks.api.mock.calls[1][0]).toBe("/code-handoffs/ho_0123456789abcdef01234567/discard");
  expect(mocks.api.mock.calls[1][1].method).toBe("POST");
});
