// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ChecklistEntry } from "../../lib/supervision";
import type { Todo } from "../../lib/todos";
import { CriterionReviewActions } from "./CriterionReviewActions";
const mocks = vi.hoisted(() => ({ send: vi.fn(), put: vi.fn(), refresh: vi.fn(), supported: true }));
vi.mock("../../lib/ops", () => ({ apiOp: mocks.send }));
vi.mock("../../lib/store", async () => {
 const actual = await vi.importActual<typeof import("../../lib/store")>("../../lib/store");
 return { ...actual, putTodo: mocks.put, refreshTodos: mocks.refresh,
 useStore: <T,>(selector: (state: ReturnType<typeof actual.getState>) => T) => selector({ ...actual.getState(), features: mocks.supported ? ["todo_criterion_review"] : [] }) };
});
const todo: Todo = { id: "demo", title: "Preview export", created_at: "", updated_at: "" };
const entry: ChecklistEntry = { criterion: "HTML preview works", mark: "met", evidence: "Checked", review: { revision: "revision-1", actions: ["pass", "return"] } };
let root: Root, host: HTMLDivElement;
async function click(text: string) {
 const button = [...document.querySelectorAll("button")].find((b) => b.textContent === text);
 expect(button).toBeTruthy();
 await act(async () => button!.click());
}
beforeEach(() => {
 mocks.supported = true; mocks.send.mockReset(); mocks.put.mockReset(); mocks.refresh.mockReset();
 host = document.createElement("div"); document.body.append(host); root = createRoot(host);
 mocks.send.mockResolvedValue({ todo, delivery: "sent" });
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });
describe("single criterion review", () => {
 it("uses the selected criterion and snapshot revision for a pass", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={entry} />));
  await click("通过此条");
  expect(JSON.parse(mocks.send.mock.calls[0][1].body)).toEqual({ criterion: entry.criterion, revision: "revision-1", action: "pass" });
  expect(mocks.put).toHaveBeenCalledWith({ ...todo, manager: undefined });
 });
 it("keeps the dialog's original revision if evidence updates while typing", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={entry} />));
  await click("打回此条");
  const textarea = document.querySelector("textarea")!;
  expect(textarea).toBeTruthy();
  await act(async () => {
   Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "Please fix this preview");
   textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={{ ...entry, review: { ...entry.review!, revision: "revision-2" } }} />));
  const buttons = [...document.querySelectorAll("button")].filter((b) => b.textContent === "打回此条");
  await act(async () => buttons.at(-1)!.click());
  expect(JSON.parse(mocks.send.mock.calls[0][1].body)).toEqual({ criterion: entry.criterion, revision: "revision-1", action: "return", reason: "Please fix this preview" });
 });
 it("hides the owner's redundant pass but allows a fresh pass on expired evidence", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={{ ...entry, by: " user " }} compact />));
  expect(host.querySelector('[aria-label="通过此条"]')).toBeNull();
  expect(host.querySelector('[aria-label="打回此条"]')?.textContent).toBe("打回");
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={{ ...entry, by: "user", mark: "stale" }} compact />));
  const pass = host.querySelector<HTMLButtonElement>('[aria-label="通过此条"]')!;
  expect(pass.textContent).toBe("通过");
  await act(async () => pass.click());
  expect(JSON.parse(mocks.send.mock.calls[0][1].body).action).toBe("pass");
 });
 it("does not offer writes through an older hub even if its manager supplies affordances", async () => {
  mocks.supported = false;
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={entry} />));
  expect(host.querySelectorAll("button")).toHaveLength(0);
 });
 it("does not offer writes on an older server without action affordances", async () => {
  await act(async () => root.render(<CriterionReviewActions todo={todo} entry={{ ...entry, review: undefined }} />));
  expect(host.querySelectorAll("button")).toHaveLength(0);
 });
});
