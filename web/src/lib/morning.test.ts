import { afterEach, describe, expect, it } from "vitest";
import { t } from "../i18n";
import type { BriefBody, FeedItem, TodayBody } from "./feed";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster } from "./managers";
import { agendaRows, briefConversations, dueOf, followRows, latestBrief, personaChatRows, recapRows } from "./morning";
import type { Task } from "./routines";
import type { Todo, TodoStatus } from "./todos";
import type { AssistantInfo, Session } from "./types";

const now = new Date(2026, 11, 1, 8, 42); // Monday 1 December 2026, 08:42 local
// days 1–9 are December, 20–30 the end of November (the day before "now" is 30 November)
const iso = (d: number, h: number, m = 0) => new Date(2026, d >= 20 ? 10 : 11, d, h, m).toISOString();
const task = (over: Partial<Task>): Task => ({ id: "t", title: "Routine", prompt: "", repeat: "daily", enabled: true, ...over });
const todo = (over: Partial<Todo>): Todo => ({ id: "td", title: "To-do", created_at: iso(1, 0), updated_at: iso(1, 0), ...over }) as Todo;
const brief = (over: Partial<BriefBody>): BriefBody => ({
  title: "Morning", at: iso(1, 9), hours: 12, waiting: [], failed: [], failed_total: 0, done: [], done_total: 0, accept: [], later: [], later_total: 0,
  progress: [], progress_total: 0, setup: [], contributions: [], deferred_supervision: [], ...over,
});

describe("briefConversations", () => {
  it("lists the briefing routines' chats, the one that ran last first, skipping others and repeats", () => {
    const tasks = [
      task({ id: "a", facts: true, run_session_id: "evening", last_run: iso(30, 21) }),
      task({ id: "b", facts: true, run_session_id: "morning", last_run: iso(1, 9) }),
      task({ id: "c", run_session_id: "other", last_run: iso(1, 10) }),
      task({ id: "d", facts: true, session_id: "morning", last_run: iso(1, 8) }),
    ];
    expect(briefConversations(tasks)).toEqual(["morning", "evening"]);
  });
});

describe("latestBrief", () => {
  const item = (at: string, kind: FeedItem["kind"] = "brief"): FeedItem => ({ id: at, conversation: "c", at, kind, body: { ...brief({ title: at }) } });
  it("takes the newest brief of the last day across the feeds", () => {
    const got = latestBrief([[item(iso(30, 9)), item(iso(30, 21))], [item(iso(1, 9)), item(iso(1, 9, 5), "message")]], now.getTime());
    expect(got?.title).toBe(iso(1, 9));
  });
  it("has none when the last one is older than a day", () => {
    expect(latestBrief([[item(iso(29, 9))]], now.getTime())).toBeUndefined();
  });
});

describe("recapRows", () => {
  it("lists the brief's done and failed, newest first", () => {
    const rows = recapRows(brief({
      done: [{ id: "1", title: "Blog moved", at: iso(30, 22, 40) }, { id: "2", title: "Orders fixed", at: iso(30, 18, 5) }],
      failed: [{ kind: "routine", id: "r", title: "Nightly backup", at: iso(1, 3), why: " NAS offline " }],
    }), undefined);
    expect(rows.map((r) => [r.title, r.ok, r.why])).toEqual([["Nightly backup", false, "NAS offline"], ["Blog moved", true, undefined], ["Orders fixed", true, undefined]]);
  });
  it("falls back to the Today card without a brief", () => {
    const today: TodayBody = { date: "2026-12-01", done: [{ id: "1", title: "Notes sorted" }], failed: [{ kind: "task", id: "x", title: "Deploy", at: iso(30, 19) }] };
    expect(recapRows(undefined, today).map((r) => r.title)).toEqual(["Deploy", "Notes sorted"]);
  });
});

describe("dueOf", () => {
  it("reads a day and a moment against today", () => {
    expect(dueOf({ due_date: "2026-12-01" }, now)?.due).toBe("today");
    expect(dueOf({ due_date: "2026-11-30" }, now)?.due).toBe("overdue");
    expect(dueOf({ due_at: iso(3, 15) }, now)?.due).toBe("soon");
    expect(dueOf({ due_date: "2026-12-09" }, now)?.due).toBe("later");
    expect(dueOf({}, now)).toBeUndefined();
  });
});

describe("followRows (2026-12-01 feedback: what to follow up this morning, not a backlog)", () => {
  const row = (id: string, status: TodoStatus, over: Partial<Todo> = {}) => ({ todo: todo({ id, title: id, ...over }), status });
  const ids = (r: { rows: { todo: Todo }[] }) => r.rows.map((x) => x.todo.id);

  it("keeps what the owner follows up and what is due soon, the most pressing first", () => {
    const got = followRows([
      row("follow-no-due", "follow_up"),
      row("working-due-today", "working", { due_date: "2026-12-01" }),
      row("waiting-overdue", "waiting", { due_date: "2026-11-28" }),
      row("working-no-due", "working"),
      row("not-started-later", "not_started", { due_date: "2026-12-20" }),
      row("done", "follow_up", { done_at: iso(30, 10), due_date: "2026-12-01" }),
    ], now);
    expect(ids(got)).toEqual(["waiting-overdue", "working-due-today", "follow-no-due"]);
  });

  it("counts a to-do overdue for more than a week apart, taking no place, and puts the latest overdue first", () => {
    const got = followRows([
      row("nov-15", "not_started", { due_date: "2026-11-15" }), // 16 days late
      row("nov-17", "not_started", { due_at: new Date(2026, 10, 17, 12).toISOString() }), // 14 days late
      row("nov-24", "not_started", { due_date: "2026-11-24" }), // 7 days late: still this week's
      row("nov-29", "not_started", { due_date: "2026-11-29" }),
      row("nov-30", "not_started", { due_at: iso(30, 18) }),
    ], now);
    expect(ids(got)).toEqual(["nov-30", "nov-29", "nov-24"]);
    expect(got.moreOverdue.map((x) => x.id)).toEqual(["nov-15", "nov-17"]);
  });

  it("gives overdue to-dos at most three of the six places, the rest to today, the next days and what waits", () => {
    const got = followRows([
      ...["11-26", "11-27", "11-28", "11-29", "11-30"].map((d) => row(`late-${d}`, "not_started", { due_date: `2026-${d}` })),
      row("today", "not_started", { due_date: "2026-12-01" }),
      row("in-two-days", "working", { due_date: "2026-12-03" }),
      row("waiting", "waiting"),
      row("handed-back", "follow_up"),
    ], now);
    expect(ids(got)).toEqual(["late-11-30", "late-11-29", "late-11-28", "today", "in-two-days", "waiting"]);
    expect(got.rows.filter((r) => r.due === "overdue")).toHaveLength(3);
    // the two overdue ones without a place go out of sight only into the line that counts and opens them
    expect(got.moreOverdue.map((x) => x.id)).toEqual(["late-11-27", "late-11-26"]);
  });

  it("leaves out a to-do not started without a due day: only one handed back or waiting is followed up without one", () => {
    const got = followRows([row("idea", "not_started"), row("working", "working"), row("waiting", "waiting"), row("handed-back", "follow_up")], now);
    expect(ids(got)).toEqual(["waiting", "handed-back"]);
  });

  it("shows two to-dos of one title both, told apart by their direction or project, else the day they were made", () => {
    const got = followRows([
      row("mail-a", "not_started", { title: "Outlook mail", due_date: "2026-11-30", created_at: iso(28, 9) }),
      row("mail-b", "not_started", { title: "Outlook mail", due_date: "2026-11-29", created_at: iso(27, 9) }),
      row("report-a", "waiting", { title: "Report", effective_direction_name: "Thesis" }),
      row("report-b", "waiting", { title: "Report", project: "lab-notes" }),
      row("alone", "waiting", { title: "Alone", project: "lab-notes" }),
    ], now);
    const by = Object.fromEntries(got.rows.map((r) => [r.todo.id, r]));
    expect(got.rows).toHaveLength(5);
    expect(by["mail-a"].madeOn?.getDate()).toBe(28);
    expect(by["mail-b"].madeOn?.getDate()).toBe(27);
    expect(by["report-a"].hint).toBe("Thesis");
    expect(by["report-b"].hint).toBe("lab-notes");
    expect(by.alone.hint).toBeUndefined();
    expect(by.alone.madeOn).toBeUndefined();
  });
});

describe("agendaRows", () => {
  it("puts today's meetings, due to-dos and routines in time order", () => {
    const today: TodayBody = { date: "2026-12-01", meetings: [{ start: iso(1, 14), end: iso(1, 14, 30), title: "1:1" }, { start: iso(1, 10, 30), end: iso(1, 11, 30), title: "Weekly" }, { start: iso(2, 9), end: iso(2, 10), title: "Tomorrow" }] };
    const todos = [todo({ id: "tls", title: "Renew TLS", due_date: "2026-12-01" }), todo({ id: "later", title: "Later", due_date: "2026-12-05" })];
    const tasks = [
      task({ id: "brief", title: "Morning brief", last_run: iso(1, 9 - 1), last_status: "ok", next_run: iso(2, 9) }),
      task({ id: "review", title: "Evening review", next_run: iso(1, 21, 30) }),
      task({ id: "inbox", title: "Inbox sweep", repeat: "interval", every_minutes: 60, last_run: iso(1, 8), next_run: iso(1, 9) }),
      task({ id: "off", title: "Off one", enabled: false, next_run: iso(1, 12) }),
    ];
    expect(agendaRows(today, todos, tasks, now).map((r) => r.title)).toEqual(["Renew TLS", "Morning brief", "Weekly", "1:1", "Evening review"]);
    expect(agendaRows(today, todos, [task({ id: "b", title: "B", last_run: iso(1, 3), last_status: "failed" })], now).find((r) => r.kind === "routine")?.ran).toBe("failed");
  });
});

describe("personaChatRows", () => {
  const chat = (id: string, over: Partial<Session> = {}): Session => ({
    machine_id: "hub",
    session_id: id,
    title: `Chat ${id}`,
    cwd: "/home",
    status: "idle",
    state: "idle",
    assistant: true,
    origin: "user",
    updated_at: iso(1, 8, 30),
    ...over,
  });

  const assistantInfo = (conversations: Session[], over: Partial<AssistantInfo> = {}): AssistantInfo => ({
    machine_id: "hub",
    main: "main",
    leaders: [],
    conversations,
    ...over,
  });

  afterEach(() => {
    resetRoster();
    resetManagerChoice();
  });

  it("includes working and unread chats, orders working ahead of unread, and sorts newest first within each group", () => {
    const rows = personaChatRows({
      assistant: assistantInfo([
        chat("u-old", { state: "unread", title: "Old reply", last_text: "**Done** reviewing notes.", updated_at: iso(1, 8, 10) }),
        chat("w-old", { state: "working", title: "Draft itinerary", state_since: iso(1, 8, 20), updated_at: iso(1, 8, 22), last_text: "Checking flights" }),
        chat("u-new", { state: "unread", title: "Fresh reply", last_text: "Ready to send.", updated_at: iso(1, 8, 40) }),
        chat("w-new", { state: "working", title: "Summarize doc", state_since: iso(1, 8, 35), updated_at: iso(1, 8, 36), work: { phase: "working", line: "Reading **chapter 3**" } }),
        chat("idle", { state: "idle", title: "Already seen", updated_at: iso(1, 8, 41) }),
      ]),
    });

    expect(rows.map((r) => [r.session.session_id, r.status, r.preview])).toEqual([
      ["w-new", "working", "Reading chapter 3"],
      ["w-old", "working", "Checking flights"],
      ["u-new", "unread", "Ready to send."],
      ["u-old", "unread", "Done reviewing notes."],
    ]);
  });

  it("handles server view phases, backgroundWaiting, locallySeen, usage_limit, archived, deleted, space, and background supervisor", () => {
    const rows = personaChatRows({
      assistant: assistantInfo(
        [
          chat("bg-wait", {
            state: "working",
            view: { phase: "working", rank: 10, reason: { kind: "background", waiting: true } },
            updated_at: iso(1, 8, 39),
          }),
          chat("view-unread", {
            state: "idle",
            view: { phase: "done", rank: 20, reason: { kind: "unseen" } },
            last_text: "Server-computed unread reply",
            updated_at: iso(1, 8, 38),
          }),
          chat("locally-seen", {
            state: "idle",
            locallySeen: true,
            view: { phase: "done", rank: 20, reason: { kind: "unseen" } },
            updated_at: iso(1, 8, 37),
          }),
          chat("usage-limited", {
            state: "unread",
            turn_error: "Usage limit reached",
            turn_error_kind: "usage_limit",
            updated_at: iso(1, 8, 36),
          }),
          chat("just-finished", {
            state: "idle",
            view: { phase: "done", rank: 30, reason: { kind: "just_finished" } },
            updated_at: iso(1, 8, 35),
          }),
          chat("archived", { state: "unread", archived: true, updated_at: iso(1, 8, 34) }),
          chat("deleted", { state: "working", deleted: true, updated_at: iso(1, 8, 33) }),
          chat("health-space", { state: "unread", space: "health", updated_at: iso(1, 8, 32) }),
          chat("bg-sup", { state: "working", origin: "task", updated_at: iso(1, 8, 31) }),
          chat("routine-hidden", { state: "unread", origin: "task", updated_at: iso(1, 8, 30) }),
          chat("routine-pinned", { state: "unread", origin: "task", title: "Daily brief", updated_at: iso(1, 8, 29) }),
        ],
        { background_supervisor: "bg-sup", leaders: ["routine-pinned"] },
      ),
    });

    expect(rows.map((r) => [r.session.session_id, r.status, r.backgroundWaiting])).toEqual([
      ["bg-wait", "working", true],
      ["view-unread", "unread", false],
      ["routine-pinned", "unread", false],
    ]);
  });

  it("deduplicates listed and live rows, hides live-archived rows, and picks up newly pushed live working chats", () => {
    const c1 = chat("c1", { state: "unread", title: "Listed chat", updated_at: iso(1, 8, 20) });
    const c2 = chat("c2", { state: "unread", title: "Archived live", updated_at: iso(1, 8, 25) });
    const rows = personaChatRows({
      assistant: assistantInfo([c1, c1, c2]),
      live: [
        { ...c1 },
        { ...c2, archived: true },
        chat("c-live", { state: "working", title: "Started on phone", updated_at: iso(1, 8, 41) }),
        // non-assistant coding Agent must never appear here
        chat("agent-1", { assistant: false, state: "working", title: "Coding agent", updated_at: iso(1, 8, 42) }),
      ],
      manager: "assistant",
    });

    expect(rows.map((r) => r.session.session_id)).toEqual(["c-live", "c1"]);
  });

  it("titles and routes main chat to /persona, pinned directions with direction names, and ordinary chats to /persona/<id>", () => {
    const rows = personaChatRows({
      assistant: assistantInfo(
        [
          chat("main", { state: "working", title: "Ignored first message", updated_at: iso(1, 8, 40) }),
          chat("dir-1", { state: "unread", title: "0501 | plan | Trip", updated_at: iso(1, 8, 35) }),
          chat("chat-2", { state: "unread", title: "Book recommendations", updated_at: iso(1, 8, 30) }),
        ],
        { main: "main", leaders: ["dir-1"] },
      ),
      directionNames: new Map([["dir-1", "Summer Trip"]]),
    });

    expect(rows.map((r) => ({ id: r.session.session_id, isMain: r.isMain, title: r.title, to: r.to }))).toEqual([
      { id: "main", isMain: true, title: t("sidebar.main_chat"), to: { name: "persona" } },
      { id: "dir-1", isMain: false, title: "Summer Trip", to: { name: "persona", sid: "dir-1" } },
      { id: "chat-2", isMain: false, title: "Book recommendations", to: { name: "persona", sid: "chat-2" } },
    ]);
  });

  it("respects multi-assistant scope and omits mismatched assistant snapshots", () => {
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Personal", online: true, builtin: true },
        { id: "work", name: "Work", online: true },
      ],
    });
    chooseManager("work");

    // Stale assistant snapshot from previous manager yields no rows
    expect(
      personaChatRows({
        assistant: assistantInfo([chat("a1", { state: "working", manager: "assistant" })], { manager: "assistant" }),
        manager: "work",
      }),
    ).toEqual([]);

    // Active work assistant includes its own chats with machine + manager routing and ignores other managers' live rows
    const rows = personaChatRows({
      assistant: assistantInfo(
        [
          chat("work-main", { machine_id: "hub-w", state: "working", updated_at: iso(1, 8, 40) }),
          chat("work-1", { machine_id: "hub-w", state: "unread", title: "Q4 review", updated_at: iso(1, 8, 35) }),
        ],
        { machine_id: "hub-w", main: "work-main", manager: "work" },
      ),
      live: [
        chat("other-live", { machine_id: "hub-w", manager: "assistant", state: "working", updated_at: iso(1, 8, 41) }),
      ],
      manager: "work",
    });

    expect(rows.map((r) => [r.session.session_id, r.to])).toEqual([
      ["work-main", { name: "persona" }],
      ["work-1", { name: "persona", sid: "work-1", mid: "hub-w", manager: "work" }],
    ]);
  });
});
