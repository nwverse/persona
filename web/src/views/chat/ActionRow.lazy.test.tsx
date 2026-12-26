// @vitest-environment jsdom
// An edit's numbered diff and an output's colours are drawn only in an opened row, so their files are not part of a
// first screen. The row asks for the one it has when the pointer or focus reaches it. Until the file is in, and when it
// cannot be had, the opened row shows the same lines as plain text.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";

const files = vi.hoisted(() => {
  const file = () => {
    let open = () => {}, fail = (_: Error) => {};
    const gate = new Promise<void>((resolve, reject) => { open = resolve; fail = reject; });
    gate.catch(() => {});
    return { asked: 0, gate, open: () => open(), fail: () => fail(new Error("offline")) };
  };
  return { diff: file(), ansi: file() };
});
vi.mock("../../lib/lazy-page", async (original) => {
  const real = await original<typeof import("../../lib/lazy-page")>();
  // the two files behind a gate each, told apart by what they load
  const gated: typeof real.lazyPage = (load, opts) => {
    const file = String(load).includes("DiffBlocks") ? files.diff : String(load).includes("AnsiOutput") ? files.ansi : null;
    return real.lazyPage(file ? async () => { file.asked++; await file.gate; return load(); } : load, opts);
  };
  return { ...real, lazyPage: gated };
});
import { ActionRow } from "./ActionRow";
import { forgetExpanded } from "./expanded";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

let host: HTMLDivElement;
let root: Root;
const until = async (done: () => boolean) => {
  for (let i = 0; i < 200 && !done(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
};
const step = (name: string, input: Record<string, unknown>, text: string): ToolStep => {
  const use: Item = { id: "t1#0", seq: 1, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: "c1", tool_input: input };
  return { kind: "tool", id: use.id, use, result: { id: "t1-r#0", seq: 2, role: "user", kind: "tool_result", tool_use_id: "c1", text }, images: [] };
};
const edit = step("Edit", { file_path: "/w/a.ts", old_string: "keep\nold", new_string: "keep\nnew" }, "ok");
const plain = step("Bash", { command: "ls" }, "a.ts");
const coloured = step("Bash", { command: "ls" }, "\u001b[32mgreen\u001b[0m rest");
const row = () => host.querySelector<HTMLButtonElement>("[data-action-row] > button")!;
const reach = () => act(() => { row().dispatchEvent(new PointerEvent("pointerover", { bubbles: true })); });
const draw = (s: ToolStep) => act(() => root.render(<ActionRow step={s} mid="m" sid="s" />));

beforeEach(() => {
  forgetExpanded();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("what only an opened tool row draws", () => {
  it("asks for nothing for a row without it, and draws its output at once", () => {
    draw(plain);
    reach();
    act(() => row().click());
    expect(host.querySelector("[data-inline-detail]")!.textContent).toContain("a.ts");
    expect([files.diff.asked, files.ansi.asked]).toEqual([0, 0]);
  });

  it("asks for an edit's diff as the pointer reaches the row, and shows its lines as text until it is in", async () => {
    draw(edit);
    expect(files.diff.asked).toBe(0);
    reach();
    expect(files.diff.asked).toBe(1);
    act(() => row().click());
    const box = () => host.querySelector("[data-edit-diff]")!;
    expect(box().textContent).toBe(" keep\n-old\n+new");
    expect(box().querySelector("[data-diff-line]")).toBeNull();
    files.diff.open();
    await until(() => box().querySelector("[data-diff-line]") !== null);
    expect([...box().querySelectorAll("[data-diff-line]")].map((l) => l.getAttribute("data-diff-line"))).toEqual(["same", "del", "add"]);
    expect([files.diff.asked, files.ansi.asked]).toEqual([1, 0]);
  });

  it("keeps an output readable, without its terminal codes, when the file that colours it cannot be had", async () => {
    const quiet = vi.spyOn(console, "error").mockImplementation(() => {});
    draw(coloured);
    reach();
    act(() => row().click());
    const box = () => host.querySelector("[data-inline-detail]")!;
    expect(box().textContent).toContain("green rest");
    files.ansi.fail();
    await until(() => quiet.mock.calls.length > 0);
    expect(box().textContent).toContain("green rest");
    expect(box().textContent).not.toContain("[32m");
    expect(files.ansi.asked).toBeGreaterThan(0);
    quiet.mockRestore();
  });
});
