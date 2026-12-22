// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { useRoute } from "../../lib/router";
import type { MemoryRecord, MemoryRecordsResponse } from "./memory-records";

const feature = vi.hoisted(() => ({ enabled: true }));
vi.mock("../../lib/store", async (load) => {
  const real = await load<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: (select: (state: ReturnType<typeof real.getState>) => unknown) => select({ ...real.getState(), features: feature.enabled ? ["memory_records"] : [] }),
  };
});

import { Knowledge } from "./Knowledge";
import { EntryDetail } from "./KBDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
type Pending = { url: string; init: RequestInit; resolve: (r: Response) => void };
let requests: Pending[];

const text = (key: string) => t(`knowledge-memory-records.${key}`);
const spaces = [{ id: "", name: "" }, { id: "private", name: "Private" }];
const projects = [{ id: "site", name: "Website" }];
const record = (id: string, title: string, space = ""): MemoryRecord => ({
  id, title, text: `${title} body`, kind: "note", status: "saved",
  scope: { space, kind: "space" },
  source: { kind: "memory_file", location: "note.md", quote: "Original evidence" },
  actions: { correct: "edit", forget: "delete_file" },
  revision: `revision-${id}`,
});
const page = (records: MemoryRecord[]): MemoryRecordsResponse => ({ records, spaces, projects });
const memoryRequests = () => requests.filter((r) => r.url.includes("/assistant/memory/records"));
const respond = (r: Pending, value: unknown, status = 200) => act(async () => {
  r.resolve(new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } }));
});
const button = (name: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((el) => el.textContent?.trim() === name);
const row = (name: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((el) => el.textContent?.includes(name));
const select = (name: string, value: string) => act(async () => {
  const control = [...host.querySelectorAll<HTMLSelectElement>("select")].find((el) => el.parentElement?.textContent?.startsWith(name))!;
  control.value = value;
  control.dispatchEvent(new Event("change", { bubbles: true }));
});

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetManagerChoice();
  setToken("synthetic-memory-owner");
  setRosterDefault("assistant");
  feature.enabled = true;
  requests = [];
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve) => requests.push({ url, init, resolve }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.unstubAllGlobals();
});

it("preserves the original kind bar and opens memory from it when the hub supports records", async () => {
  const previous = location.pathname + location.search + location.hash;
  history.replaceState(null, "", "/kb/projects");
  function RoutedKnowledge() {
    const route = useRoute();
    return <Knowledge kind={route.name === "kb" ? route.kind : undefined} onToggleSidebar={() => {}} />;
  }
  const render = () => act(async () => root.render(<RoutedKnowledge />));
  const nav = () => host.querySelector(`nav[aria-label="${t("knowledge-kblist.kinds")}"]`);
  const links = () => Array.from(nav()?.querySelectorAll("a") ?? [], (a) => a.getAttribute("href"));
  const originalLinks = ["/kb/projects", "/kb/topics", "/kb/chats", "/kb/people", "/kb/docs", "/kb/meetings", "/kb/events"];
  const search = (value: string) => act(async () => {
    const input = host.querySelector<HTMLInputElement>(`input[aria-label="${t("knowledge-kblist.search_label")}"]`)!;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  try {
    feature.enabled = false;
    await render();
    expect(links()).toEqual(originalLinks);
    feature.enabled = true;
    await render();
    expect(links()).toEqual([...originalLinks, "/kb/memory"]);
    expect(nav()?.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe("/kb/projects");
    await search("project");
    expect(nav()).toBeNull();
    await search("");
    expect(links()).toEqual([...originalLinks, "/kb/memory"]);
    await act(async () => nav()!.querySelector<HTMLAnchorElement>('a[href="/kb/memory"]')!.click());
    expect(location.pathname).toBe("/kb/memory");
    expect(nav()?.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe("/kb/memory");
    expect(memoryRequests()).toHaveLength(1);
  } finally {
    history.replaceState(null, "", previous);
  }
});

it("integrates the memory view with the existing knowledge navigation and isolates a space switch", async () => {
  await act(async () => root.render(<Knowledge kind="memory" onToggleSidebar={() => {}} />));
  const first = record("main", "Main note");
  expect(memoryRequests()[0].url).toContain("space=");
  await respond(memoryRequests()[0], page([first]));
  expect(host.querySelector('a[aria-current="page"]')?.textContent).toBe(text("title"));
  expect(host.querySelector('a[href="/kb/projects"]')).not.toBeNull();
  expect(host.querySelector('a[href="/kb/meetings"]')).not.toBeNull();
  expect(host.textContent).toContain("Main note");
  await select(text("category"), "rule");
  const lateMain = memoryRequests().at(-1)!;
  expect(lateMain.url).toContain("kind=rule");
  await select(text("privacy_space"), "private");
  const privateRead = memoryRequests().at(-1)!;
  expect(privateRead.url).toContain("space=private");
  expect(host.textContent).not.toContain("Main note");
  await respond(privateRead, page([record("private", "Private note", "private")]));
  await respond(lateMain, page([first]));
  expect(host.textContent).toContain("Private note");
  expect(host.textContent).not.toContain("Main note");
});

it("opens the source and confirms a scoped correction and forget using the latest revision", async () => {
  await act(async () => root.render(<Knowledge kind="memory" onToggleSidebar={() => {}} />));
  await respond(memoryRequests()[0], page([]));
  await select(text("privacy_space"), "private");
  const original = record("private", "Private note", "private");
  await respond(memoryRequests().at(-1)!, page([original]));
  await act(async () => row("Private note")!.click());
  expect(memoryRequests().at(-1)!.url).toContain("/records/private?space=private");
  await respond(memoryRequests().at(-1)!, original);
  expect(document.body.textContent).toContain("Original evidence");
  expect(document.body.textContent).toContain("note.md");
  await act(async () => button(text("correct"))!.click());
  const editor = document.body.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(editor, "Corrected note");
    editor.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => button(t("common.save"))!.click());
  const correction = memoryRequests().at(-1)!;
  expect(correction.url).toContain("/records/private/correct?space=private");
  expect(correction.init.method).toBe("POST");
  expect(JSON.parse(String(correction.init.body))).toEqual({ revision: original.revision, text: "Corrected note" });
  await respond(correction, { ok: true });
  const edited = { ...original, text: "Corrected note", revision: "revision-2" };
  await respond(memoryRequests().at(-1)!, page([edited]));
  await act(async () => row("Private note")!.click());
  await respond(memoryRequests().at(-1)!, edited);
  await act(async () => button(text("forget"))!.click());
  expect(document.body.textContent).toContain(text("forget_file_detail"));
  await act(async () => button(text("forget"))!.click());
  const forget = memoryRequests().at(-1)!;
  expect(forget.init.method).toBe("DELETE");
  expect(forget.url).toContain("/records/private?space=private");
  expect(JSON.parse(String(forget.init.body))).toEqual({ revision: "revision-2" });
  await respond(forget, { ok: true });
  await respond(memoryRequests().at(-1)!, page([]));
  expect(host.textContent).toContain(text("empty"));
  expect(host.textContent).not.toContain("Private note");
});

it("shows the same projection on the project detail, and hides an empty summary", async () => {
  await act(async () => root.render(<EntryDetail kind="projects" id="site" reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />));
  const projectRead = requests.find((r) => r.url.endsWith("/kb/projects/site"))!;
  await respond(projectRead, { detail: { kind: "projects", id: "site", path: "projects/site", meta: { name: "Website" }, summary: "Project summary" } });
  const summaryRead = memoryRequests().at(-1)!;
  expect(summaryRead.url).toContain("project=site");
  expect(summaryRead.url).toContain("limit=4");
  const rule: MemoryRecord = { ...record("rule", "Review before publishing"), kind: "rule", status: "published",
    scope: { space: "", kind: "project", projects }, source: { kind: "agent_note" }, actions: { correct: "none", forget: "none" } };
  await respond(summaryRead, page([rule]));
  const section = host.querySelector('[data-testid="project-memory-records"]')!;
  expect(section.textContent).toContain(rule.title);
  expect(section.querySelector('a[href="/kb/memory/site"]')).not.toBeNull();
  expect(host.textContent).toContain("Project summary");
  await act(async () => root.render(<EntryDetail kind="projects" id="site" reloadKey={1} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />));
  await respond(memoryRequests().at(-1)!, page([]));
  expect(host.querySelector('[data-testid="project-memory-records"]')).toBeNull();
});

it("keeps knowledge usable with an older hub", async () => {
  feature.enabled = false;
  await act(async () => root.render(<Knowledge kind="memory" onToggleSidebar={() => {}} />));
  expect(host.textContent).toContain(text("unsupported"));
  expect(host.querySelector('a[href="/kb/projects"]')).not.toBeNull();
  expect(host.querySelector('a[href="/kb/memory"]')).toBeNull();
  expect(memoryRequests()).toHaveLength(0);
});
