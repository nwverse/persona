// @vitest-environment jsdom
// Functional tests for the Personal To-dos module UI: checklist CRUD, Someday/Restore, calendar projection,
// Apple Reminders import, and "Hand to AI" delegation with linked Core Task cards.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n, t } from "../../i18n";
import { chooseManager, MANAGER_HEADER } from "../../lib/manager-choice";
import { href } from "../../lib/router";
import { delegatedTaskRoute, parseRemindersImportInput, type PersonalCalendarEntry, type PersonalTodo } from "./api";
import { personalTodos } from "./module";
import { PersonalTodosPage } from "./PersonalTodosPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

let host: HTMLDivElement;
let root: Root;

const settle = async (turns = 6) => {
  for (let i = 0; i < turns; i++) await act(async () => { await Promise.resolve(); });
};

function setControlValue(el: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement
    ? HTMLTextAreaElement.prototype
    : el instanceof HTMLSelectElement
      ? HTMLSelectElement.prototype
      : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function makeItem(over: Partial<PersonalTodo> = {}): PersonalTodo {
  return {
    id: "todo_pt1",
    title: "Buy oat milk",
    notes: "Two cartons",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T08:00:00Z",
    ...over,
  };
}

beforeEach(async () => {
  localStorage.clear();
  await initI18n("en");
  await addCatalogs(personalTodos.locales!);
  chooseManager("alpha");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  if (root) act(() => root.unmount());
  host?.remove();
  act(() => chooseManager(null));
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("PersonalTodosPage", () => {
  it("supports quick-add with details, optimistic completion, edit with null clear, Someday/Restore, and delete", async () => {
    const store: PersonalTodo[] = [
      makeItem({
        id: "todo_1",
        title: "Renew passport",
        due_date: "2026-12-15",
        remind_at: "2026-12-14T09:00:00Z",
        priority: "high",
      }),
    ];
    const calls: Array<{ method: string; path: string; body?: unknown; manager: string | null }> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ method, path: url.pathname + url.search, body, manager: new Headers(init?.headers).get(MANAGER_HEADER) });

      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST") {
        const created = makeItem({
          id: "todo_2",
          title: body.title,
          notes: body.notes,
          due_date: body.due_date,
          due_at: body.due_at,
          remind_at: body.remind_at,
          priority: body.priority,
        });
        store.unshift(created);
        return Response.json({ item: created }, { status: 201 });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_1" && method === "PATCH") {
        const idx = store.findIndex((x) => x.id === "todo_1");
        const cur = { ...store[idx]! };
        if (typeof body.title === "string") cur.title = body.title;
        if (typeof body.notes === "string") cur.notes = body.notes;
        if (body.due_date === null) { cur.due_date = undefined; cur.due_at = null; }
        else if (typeof body.due_date === "string") cur.due_date = body.due_date;
        if (body.remind_at === null) cur.remind_at = null;
        if (typeof body.done === "boolean") cur.done_at = body.done ? "2026-12-02T10:00:00Z" : null;
        if (typeof body.priority === "string") cur.priority = body.priority;
        store[idx] = cur;
        return Response.json({ item: cur });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2/someday" && method === "PUT") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        store[idx] = { ...store[idx]!, someday_until: "2099-01-01T00:00:00Z" };
        return Response.json({ item: store[idx] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2/someday" && method === "DELETE") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        store[idx] = { ...store[idx]!, someday_until: null };
        return Response.json({ item: store[idx] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2/restored" && method === "PUT") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        // Matches server db.RestoreTodo: sets restored_at without clearing someday_until.
        store[idx] = { ...store[idx]!, restored_at: "2026-12-02T11:00:00Z" };
        return Response.json({ item: store[idx] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2" && method === "DELETE") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        if (idx >= 0) store.splice(idx, 1);
        return new Response(null, { status: 204 });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    expect(host.textContent).toContain("Renew passport");
    expect(calls[0]!.manager).toBe("alpha");

    // 1. Quick-add with due date, priority, and notes
    const toggleDetails = host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-toggle-details"]')!;
    act(() => toggleDetails.click());
    await settle();
    act(() => {
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-title-input"]')!, "Book dentist");
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-due-date"]')!, "2026-12-20");
      setControlValue(host.querySelector<HTMLSelectElement>('[data-testid="personal-todos-priority"]')!, "high");
      setControlValue(host.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-notes"]')!, "Morning slot");
    });
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-add-submit"]')!.click());
    await settle();
    expect(host.textContent).toContain("Book dentist");
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({
      title: "Book dentist",
      notes: "Morning slot",
      due_date: "2026-12-20",
      priority: "high",
    });

    // 2. Edit Renew passport: update title & clear due date and reminder (explicit nulls)
    const row1 = host.querySelector<HTMLElement>('[data-item-id="todo_1"]')!;
    const titleBtn = [...row1.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Renew passport")!;
    act(() => titleBtn.click());
    await settle();
    act(() => {
      setControlValue(document.querySelector<HTMLInputElement>('[data-testid="personal-todo-edit-title"]')!, "Renew passport ASAP");
    });
    const clearDue = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("personal-todos.clear_due"))!;
    const clearRem = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("personal-todos.clear_reminder"))!;
    act(() => { clearDue.click(); clearRem.click(); });
    await settle();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="personal-todo-edit-save"]')!.click());
    await settle();
    expect(host.textContent).toContain("Renew passport ASAP");
    expect(calls.find((c) => c.method === "PATCH" && c.path.endsWith("/todo_1"))?.body).toMatchObject({
      title: "Renew passport ASAP",
      due_date: null,
      remind_at: null,
    });

    // 3. Complete Renew passport ASAP -> moves to Completed tab
    const checkbox1 = host.querySelector<HTMLButtonElement>('[data-item-id="todo_1"] [data-testid="personal-todo-checkbox"]')!;
    act(() => checkbox1.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_1"]')).toBeNull();
    const doneTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("personal-todos.filter_done")))!;
    act(() => doneTab.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_1"]')).not.toBeNull();

    // 4. Move Book dentist to Someday via row menu, view Someday tab, then Restore back to Active
    const activeTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("personal-todos.filter_active")))!;
    act(() => activeTab.click());
    await settle();
    const more2 = host.querySelector<HTMLButtonElement>('[data-item-id="todo_2"] button[aria-label*="More actions"]')!;
    act(() => more2.click());
    await settle();
    const somedayBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(t("personal-todos.someday")))!;
    act(() => somedayBtn.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_2"]')).toBeNull();

    const somedayTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("personal-todos.filter_someday")))!;
    act(() => somedayTab.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_2"]')).not.toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-item-id="todo_2"] button[aria-label*="More actions"]')!.click());
    await settle();
    const restoreBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(t("personal-todos.restore")))!;
    act(() => restoreBtn.click());
    await settle();
    expect(calls.some((c) => c.method === "PUT" && c.path.endsWith("/todo_2/restored"))).toBe(true);
    expect(calls.some((c) => c.method === "DELETE" && c.path.endsWith("/todo_2/someday"))).toBe(true);
    expect(host.querySelector('[data-item-id="todo_2"]')).not.toBeNull();

    // 5. Delete Book dentist with inline confirmation
    act(() => host.querySelector<HTMLButtonElement>('[data-item-id="todo_2"] button[aria-label*="More actions"]')!.click());
    await settle();
    const deleteMenu = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(t("personal-todos.delete")))!;
    act(() => deleteMenu.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-delete-confirm"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-delete-confirm-btn"]')!.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_2"]')).toBeNull();
    expect(calls.some((c) => c.method === "DELETE" && c.path.endsWith("/todo_2"))).toBe(true);
  });

  it("renders Month and Day calendar views against /calendar, toggles show_done, and prefills quick-add for a day", async () => {
    const today = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    const todayStr = `${today.getFullYear()}-${pad(today.getMonth() + 1)}-${pad(today.getDate())}`;
    const calendarRequests: string[] = [];

    const openEntry: PersonalCalendarEntry = {
      id: "todo_cal1",
      title: "Call mom",
      day: todayStr,
      due_at: `${todayStr}T15:30:00Z`,
      all_day: false,
      done: false,
      reminding: true,
    };
    const doneEntry: PersonalCalendarEntry = {
      id: "todo_cal2",
      title: "Water plants",
      day: todayStr,
      all_day: true,
      done: true,
      reminding: false,
    };

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/items") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") {
        calendarRequests.push(url.search);
        const showDone = url.searchParams.get("show_done") === "true";
        return Response.json({
          time_zone: "Asia/Shanghai",
          entries: showDone ? [openEntry, doneEntry] : [openEntry],
        });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={["calendar"]} />));
    await settle();

    expect(host.querySelector('[data-testid="personal-calendar-month"]')).not.toBeNull();
    expect(host.textContent).toContain("Call mom");
    expect(host.textContent).not.toContain("Water plants");
    expect(calendarRequests[0]).toMatch(/from=\d{4}-\d{2}-\d{2}&to=\d{4}-\d{2}-\d{2}$/);

    // Toggle Show completed
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-calendar-show-done"]')!.click());
    await settle();
    expect(host.textContent).toContain("Water plants");
    expect(calendarRequests.at(-1)).toContain("show_done=true");

    // Click today's cell -> Day view with both all-day and timed groups
    const todayCell = host.querySelector<HTMLElement>(`[data-testid="personal-calendar-day-cell"][data-day="${todayStr}"]`)!;
    act(() => todayCell.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-calendar-day"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-testid="personal-calendar-agenda-row"]')).toHaveLength(2);

    // Click "Add for this day" -> returns to List with date prefilled
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-calendar-add-day"]')!.click());
    await settle();
    expect(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-due-date"]')?.value).toBe(todayStr);
  });

  it("imports Apple Reminders JSON or plain lines and displays created/updated/unchanged/skipped feedback", async () => {
    let importedBody: unknown;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/items") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/import/reminders" && init?.method === "POST") {
        importedBody = JSON.parse(String(init.body));
        return Response.json({ created: 2, updated: 1, unchanged: 0, skipped: 1 });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-btn"]')!.click());
    await settle();

    // Invalid JSON shows validation error
    act(() => {
      setControlValue(document.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-import-input"]')!, "{ bad json");
    });
    await settle();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-submit"]')!.click());
    await settle();
    expect(document.querySelector('[data-testid="personal-todos-import-error"]')?.textContent).toContain(t("personal-todos.import_invalid_error"));

    // Valid JSON submits to /import/reminders and renders counts
    const payload = JSON.stringify({
      items: [
        { external_id: "ek-1", title: "Pick up dry cleaning", due_date: "2026-12-10" },
        { external_id: "ek-2", title: "Pay utility bill", notes: "Auto-pay check" },
      ],
    });
    act(() => {
      setControlValue(document.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-import-input"]')!, payload);
    });
    await settle();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-submit"]')!.click());
    await settle();

    expect(importedBody).toEqual({
      items: [
        { external_id: "ek-1", title: "Pick up dry cleaning", due_date: "2026-12-10" },
        { external_id: "ek-2", title: "Pay utility bill", notes: "Auto-pay check" },
      ],
    });
    const result = document.querySelector('[data-testid="personal-todos-import-result"]')!;
    expect(result).not.toBeNull();
    expect(result.textContent).toContain(t("personal-todos.import_created", { count: 2 }));
    expect(result.textContent).toContain(t("personal-todos.import_updated", { count: 1 }));
    expect(result.textContent).toContain(t("personal-todos.import_skipped", { count: 1 }));
  });

  it("delegates an item via POST /items/{id}/delegate, shows a linked Core Task card with safe route, and persists the link", async () => {
    const item = makeItem({ id: "todo_pt9", title: "Draft Q1 travel budget" });
    let delegateCalls = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/items") {
        return Response.json({ items: [item] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_pt9/delegate" && init?.method === "POST") {
        delegateCalls++;
        return Response.json({ task_id: "todo_task42" });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-delegate"]')!.click());
    await settle();

    expect(delegateCalls).toBe(1);
    const card = host.querySelector<HTMLElement>('[data-testid="personal-todo-linked-task"]')!;
    expect(card).not.toBeNull();
    expect(card.getAttribute("data-task-id")).toBe("todo_task42");
    const link = card.querySelector<HTMLAnchorElement>('[data-testid="personal-todo-open-task"]')!;
    expect(link.getAttribute("href")).toBe(href(delegatedTaskRoute("todo_task42", "alpha")));
    expect(link.getAttribute("href")).toBe("/tasks/todo_task42?manager=alpha");

    // Remount preserves the linked card from localStorage without calling delegate again
    act(() => root.render(<PersonalTodosPage key="remount" path={[]} />));
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-linked-task"]')?.getAttribute("data-task-id")).toBe("todo_task42");
  });

  it("parses plain newline lists into valid reminder import items", () => {
    const res = parseRemindersImportInput("Buy milk\n\nCall dentist");
    expect(res.error).toBeUndefined();
    expect(res.items).toHaveLength(2);
    expect(res.items[0]!.title).toBe("Buy milk");
    expect(res.items[1]!.title).toBe("Call dentist");
    expect(res.items[0]!.external_id).toBeTruthy();
  });

  it("discards stale manual refresh and in-flight create responses after switching managers", async () => {
    type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void };
    const defer = <T,>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const alphaRefresh = defer<Response>();
    const alphaCreate = defer<Response>();
    let alphaGetCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        if (mgr === "alpha") {
          alphaGetCount++;
          if (alphaGetCount === 1) return Response.json({ items: [makeItem({ id: "todo_a1", title: "Alpha task" })] });
          return alphaRefresh.promise;
        }
        if (mgr === "beta") {
          return Response.json({ items: [makeItem({ id: "todo_b1", title: "Beta task" })] });
        }
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST" && mgr === "alpha") {
        return alphaCreate.promise;
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    expect(host.textContent).toContain("Alpha task");

    // Trigger manual refresh AND quick-add create under alpha while both stay in flight.
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("personal-todos.refresh")}"]`)!.click());
    act(() => {
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-title-input"]')!, "Alpha new");
    });
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-add-submit"]')!.click());
    await settle();

    // Switch to beta manager; beta loads cleanly.
    act(() => chooseManager("beta"));
    await settle();
    expect(host.textContent).toContain("Beta task");
    expect(host.textContent).not.toContain("Alpha task");

    // Stale alpha manual refresh and alpha create now resolve late: must not corrupt beta's list.
    act(() => alphaRefresh.resolve(Response.json({ items: [makeItem({ id: "todo_a_stale", title: "Alpha stale refresh" })] })));
    act(() => alphaCreate.resolve(Response.json({ item: makeItem({ id: "todo_a_new", title: "Alpha new" }) }, { status: 201 })));
    await settle();

    expect(host.textContent).toContain("Beta task");
    expect(host.textContent).not.toContain("Alpha stale refresh");
    expect(host.textContent).not.toContain("Alpha new");
  });

  it("reloads PersonalCalendarView when switching managers and ignores stale retry responses", async () => {
    const today = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    const todayStr = `${today.getFullYear()}-${pad(today.getMonth() + 1)}-${pad(today.getDate())}`;
    const calendarManagers: Array<string | null> = [];

    const alphaEntry: PersonalCalendarEntry = {
      id: "todo_cal_a",
      title: "Alpha standup",
      day: todayStr,
      all_day: true,
      done: false,
      reminding: false,
    };
    const betaEntry: PersonalCalendarEntry = {
      id: "todo_cal_b",
      title: "Beta planning",
      day: todayStr,
      all_day: true,
      done: false,
      reminding: false,
      schedule_only: true,
    };

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.pathname === "/api/v1/modules/personal-todos/items") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") {
        calendarManagers.push(mgr);
        return Response.json({
          time_zone: "Asia/Shanghai",
          entries: mgr === "beta" ? [betaEntry] : [alphaEntry],
        });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={["calendar"]} />));
    await settle();
    expect(host.textContent).toContain("Alpha standup");
    expect(calendarManagers).toEqual(["alpha"]);

    // Switch to beta while on Calendar view: must reload beta's calendar entries and drop alpha's.
    act(() => chooseManager("beta"));
    await settle();
    expect(calendarManagers).toContain("beta");
    expect(host.textContent).toContain("Beta planning");
    expect(host.textContent).not.toContain("Alpha standup");

    // Open Day view and verify schedule-only task link preserves manager=beta.
    const todayCell = host.querySelector<HTMLElement>(`[data-testid="personal-calendar-day-cell"][data-day="${todayStr}"]`)!;
    act(() => todayCell.click());
    await settle();
    const openLink = host.querySelector<HTMLAnchorElement>('[data-testid="personal-calendar-agenda-row"] a');
    expect(openLink?.getAttribute("href")).toBe("/tasks/todo_cal_b?manager=beta");
  });
});
