// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { codeProjectsLabsSource } from "./labs-code-projects";
import { reviewReportLabsSource } from "./labs-review-report";
import { sidebarKeepPlaceLabsSource } from "./labs-sidebar-keep-place";
import { sidebarMainTasksLabsSource } from "./labs-sidebar-main-tasks";
import { todoDetailLayoutLabsSource } from "./labs-todo-detail-layout";
import { verifyDrawerLabsSource } from "./labs-verify-drawer";
import { uiLabStorageKey } from "./labs-catalog";
import { MANAGER_HEADER } from "./manager-choice";
import { parseDocument } from "./configuration/contract";

const labs = [
  ["todo_detail_layout", "layout", todoDetailLayoutLabsSource],
  ["verify_drawer", "enabled", verifyDrawerLabsSource],
  ["review_report", "review_report", reviewReportLabsSource],
  ["sidebar_keep_place", "keep_place", sidebarKeepPlaceLabsSource],
  ["code_projects", "enabled", codeProjectsLabsSource],
  ["sidebar_main_tasks", "main_tasks", sidebarMainTasksLabsSource],
] as const;
const manager = "assistant";

beforeEach(() => localStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe.each(labs)("Hub Labs source for %s", (id, field, sourceFor) => {
  it("starts off and preserves browser storage on older hubs", async () => {
    const fetch = vi.fn(async () => Response.json({ manager }));
    vi.stubGlobal("fetch", fetch);
    const source = sourceFor(manager);
    const { doc } = parseDocument(await source.read());
    expect(doc.values[field]).toBe(false);
    const enabled = parseDocument(await source.update({ ...doc, changes: { [field]: true } })).doc;
    expect(enabled.values[field]).toBe(true);
    expect(localStorage.getItem(uiLabStorageKey(id))).toBe("1");
    expect(fetch.mock.calls).toHaveLength(2);
  });

  it("honors the earlier opt-in until an explicit Hub value, and writes with a raw revision", async () => {
    localStorage.setItem(uiLabStorageKey(id), "1");
    let value: boolean | null = null;
    const fetch = vi.fn(async (_url: string, init?: RequestInit) => {
      expect(new Headers(init?.headers).get(MANAGER_HEADER)).toBe(manager);
      if (init?.method === "PUT") {
        const write = JSON.parse(String(init.body));
        expect(write).toEqual({ [id]: false, expected_ui_labs: { [id]: null } });
        value = write[id];
      }
      return Response.json({ manager, [id]: value });
    });
    vi.stubGlobal("fetch", fetch);
    const source = sourceFor(manager);
    const { doc } = parseDocument(await source.read());
    expect(doc.values[field]).toBe(true);
    const disabled = parseDocument(await source.update({ ...doc, changes: { [field]: false } })).doc;
    expect(disabled.values[field]).toBe(false);
    expect(parseDocument(await source.read()).doc.values[field]).toBe(false);
    expect(localStorage.getItem(uiLabStorageKey(id))).toBe("1");
  });
});
