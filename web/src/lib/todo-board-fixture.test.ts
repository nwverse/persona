// Web replay of the shared To-do board cases (spec/fixtures/todo-board/cases.json): every case pins what the hub
// sends and what Web's read, merge, projection and fallback parsers make of it. Cases are read from disk, never
// copied inline, and every handler validates the shape first so a missing field fails instead of passing quietly.
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MANAGER_HEADER } from "./manager-choice";
import { resetRoster } from "./managers";
import { getState, refreshTodos, reset, updateTodoCache, type State } from "./store";
import { isClosedForHistory, type Todo } from "./todos";
import {
  TODO_ACTIVE_BLOCKER_KINDS,
  TODO_BOARD_DUE_KEYS,
  TODO_BOARD_ITEM_TYPES,
  TODO_BOARD_SECTION_KEYS,
  TODO_DECISION_CAUSE_KINDS,
  TODO_REPO_GATE_STATES,
  parseTodoActiveBlockerKind,
  parseTodoBlockerState,
  parseTodoBlockerTargetStatus,
  parseTodoBoardDueKey,
  parseTodoBoardItemType,
  parseTodoBoardSectionKey,
  parseTodoDecisionCauseKind,
  parseTodoDecisionOutsideKind,
  parseTodoDecisionSuggestionKind,
  parseTodoRepoGateState,
  parseTodoSharedBlockerKind,
  todoAskID,
  todoDecisionID,
  type TodoActiveBlocker,
  type TodoBoardCounts,
  type TodoBoardProjection,
  type TodoChildSummary,
  type TodoDecisionGroupsResponse,
  type TodoOwnerAttestation,
  type TodoWriteDelta,
} from "./todo-board-wire";
import {
  parseTodoWaitKind,
  parseTodoWaitTargetKind,
  type TodoPrimaryWait,
} from "./todo-wait-wire";
import { applyTodoCountDelta as applyTodoCountDeltaFromBoardReads } from "../features/tasks/board-reads";
import { applyTodoCountDelta } from "../features/tasks/board-local";
import { boardSectionToTriageSection } from "../features/tasks/board-row-status";
import { closedHistoryError, loadOlderClosed, resetScopedConversationMemberships } from "../features/tasks/closed-history";
import { consumeBoardDue } from "../features/tasks/due-groups";
import { primaryWaitBlocker, primaryWaitMatchesPR } from "../features/tasks/primary-wait";
import { repoGateTone } from "../features/tasks/repo-gate";
import { taskSubtaskMeter } from "./task-cards";

const apiMock = vi.hoisted(() => vi.fn<(path: string, init?: unknown) => Promise<unknown>>());
vi.mock("./api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./api")>()),
  api: apiMock,
}));

type JsonRecord = Record<string, unknown>;

interface FixtureCase {
  name: string;
  description?: string;
  input: JsonRecord;
  expected: JsonRecord;
}

function isRecord(value: unknown): value is JsonRecord {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function requireRecord(value: unknown, label: string): JsonRecord {
  if (!isRecord(value)) throw new Error(`${label}: expected an object`);
  return value;
}

function requireArray(value: unknown, label: string): unknown[] {
  if (!Array.isArray(value)) throw new Error(`${label}: expected an array`);
  return value;
}

function requireString(value: unknown, label: string): string {
  if (typeof value !== "string") throw new Error(`${label}: expected a string`);
  return value;
}

function requireText(value: unknown, label: string): string {
  if (typeof value !== "string" || value.trim().length === 0) throw new Error(`${label}: expected a non-empty string`);
  return value;
}

function requireNumber(value: unknown, label: string): number {
  if (typeof value !== "number" || !Number.isFinite(value)) throw new Error(`${label}: expected a finite number`);
  return value;
}

function requireInteger(value: unknown, label: string): number {
  if (typeof value !== "number" || !Number.isInteger(value)) throw new Error(`${label}: expected an integer`);
  return value;
}

function requireBoolean(value: unknown, label: string): boolean {
  if (typeof value !== "boolean") throw new Error(`${label}: expected a boolean`);
  return value;
}

function requireStringArray(value: unknown, label: string): string[] {
  return requireArray(value, label).map((item, index) => requireString(item, `${label}[${index}]`));
}

function requireChildSummary(value: unknown, label: string): TodoChildSummary {
  const summary = requireRecord(value, label);
  for (const key of ["total", "open", "needs_you", "working", "done"]) {
    requireNumber(summary[key], `${label}.${key}`);
  }
  return summary as unknown as TodoChildSummary;
}

const BOARD_COUNT_KEYS: readonly (keyof TodoBoardCounts)[] = [
  "needs_you", "can_wait", "in_progress", "pending_review", "waiting",
  "todo", "someday", "done", "cancelled", "open_total",
];

function requireBoardCounts(value: unknown, label: string): TodoBoardCounts {
  const counts = requireRecord(value, label);
  for (const key of BOARD_COUNT_KEYS) requireNumber(counts[key], `${label}.${key}`);
  return counts as unknown as TodoBoardCounts;
}

function requireBoard(value: unknown, label: string): TodoBoardProjection {
  const board = requireRecord(value, label);
  const statusGroups = requireArray(board.status_groups, `${label}.status_groups`);
  for (const [index, rawGroup] of statusGroups.entries()) {
    const groupLabel = `${label}.status_groups[${index}]`;
    const group = requireRecord(rawGroup, groupLabel);
    requireString(group.key, `${groupLabel}.key`);
    requireNumber(group.total_count, `${groupLabel}.total_count`);
    requireNumber(group.visible_count, `${groupLabel}.visible_count`);
    for (const [entryIndex, rawEntry] of requireArray(group.entries, `${groupLabel}.entries`).entries()) {
      const entryLabel = `${groupLabel}.entries[${entryIndex}]`;
      const entry = requireRecord(rawEntry, entryLabel);
      requireText(entry.todo_id, `${entryLabel}.todo_id`);
      if (entry.folded_count !== undefined) requireNumber(entry.folded_count, `${entryLabel}.folded_count`);
      if (entry.folded_child_ids !== undefined) requireStringArray(entry.folded_child_ids, `${entryLabel}.folded_child_ids`);
      if (entry.child_summary !== undefined) requireChildSummary(entry.child_summary, `${entryLabel}.child_summary`);
    }
  }
  const directionGroups = requireArray(board.direction_groups, `${label}.direction_groups`);
  for (const [index, rawGroup] of directionGroups.entries()) {
    const groupLabel = `${label}.direction_groups[${index}]`;
    const group = requireRecord(rawGroup, groupLabel);
    requireString(group.direction_id, `${groupLabel}.direction_id`);
    requireStringArray(group.todo_ids, `${groupLabel}.todo_ids`);
    const counts = requireRecord(group.counts, `${groupLabel}.counts`);
    for (const key of ["needs_you", "in_progress", "pending_review", "waiting", "done", "total"]) {
      requireNumber(counts[key], `${groupLabel}.counts.${key}`);
    }
  }
  if (board.project_groups !== undefined) {
    for (const [index, rawGroup] of requireArray(board.project_groups, `${label}.project_groups`).entries()) {
      const groupLabel = `${label}.project_groups[${index}]`;
      const group = requireRecord(rawGroup, groupLabel);
      requireText(group.key, `${groupLabel}.key`);
      requireStringArray(group.todo_ids, `${groupLabel}.todo_ids`);
      const counts = requireRecord(group.counts, `${groupLabel}.counts`);
      for (const key of ["total", "open", "needs_you"]) requireNumber(counts[key], `${groupLabel}.counts.${key}`);
    }
  }
  if (board.pending_decisions !== undefined) requireArray(board.pending_decisions, `${label}.pending_decisions`);
  if (board.due !== undefined) {
    const due = requireRecord(board.due, `${label}.due`);
    for (const [index, rawGroup] of requireArray(due.groups, `${label}.due.groups`).entries()) {
      const groupLabel = `${label}.due.groups[${index}]`;
      const group = requireRecord(rawGroup, groupLabel);
      requireString(group.key, `${groupLabel}.key`);
      requireNumber(group.total_count, `${groupLabel}.total_count`);
      requireNumber(group.visible_count, `${groupLabel}.visible_count`);
      requireStringArray(group.todo_ids, `${groupLabel}.todo_ids`);
    }
  }
  requireArray(board.sidebar_tree, `${label}.sidebar_tree`);
  requireBoardCounts(board.counts, `${label}.counts`);
  return board as unknown as TodoBoardProjection;
}

function requireTodoRow(value: unknown, label: string): Todo {
  const row = requireRecord(value, label);
  requireText(row.id, `${label}.id`);
  requireText(row.title, `${label}.title`);
  requireText(row.created_at, `${label}.created_at`);
  requireText(row.updated_at, `${label}.updated_at`);
  const view = requireRecord(row.view, `${label}.view`);
  requireText(view.phase, `${label}.view.phase`);
  requireText(view.section, `${label}.view.section`);
  requireText(view.reason, `${label}.view.reason`);
  requireNumber(view.rank, `${label}.view.rank`);
  const itemType = parseTodoBoardItemType(requireString(row.item_type, `${label}.item_type`));
  if (typeof itemType !== "string") throw new Error(`${label}: item_type must be a known item type`);
  if (row.part_of !== undefined) requireText(row.part_of, `${label}.part_of`);
  if (row.child_summary !== undefined) requireChildSummary(row.child_summary, `${label}.child_summary`);
  if (row.repo_gate !== undefined) {
    const gate = requireRecord(row.repo_gate, `${label}.repo_gate`);
    requireString(gate.state, `${label}.repo_gate.state`);
    requireNumber(gate.target_count, `${label}.repo_gate.target_count`);
    requireNumber(gate.ready_count, `${label}.repo_gate.ready_count`);
    requireNumber(gate.reference_count, `${label}.repo_gate.reference_count`);
  }
  if (row.primary_wait !== undefined) {
    const wait = requireRecord(row.primary_wait, `${label}.primary_wait`);
    requireString(wait.kind, `${label}.primary_wait.kind`);
    requireString(wait.target_kind, `${label}.primary_wait.target_kind`);
    if (wait.repo_key !== undefined) requireText(wait.repo_key, `${label}.primary_wait.repo_key`);
    if (wait.pr_number !== undefined) requireNumber(wait.pr_number, `${label}.primary_wait.pr_number`);
  }
  if (row.active_blockers !== undefined) {
    for (const [index, rawBlocker] of requireArray(row.active_blockers, `${label}.active_blockers`).entries()) {
      const blockerLabel = `${label}.active_blockers[${index}]`;
      const blocker = requireRecord(rawBlocker, blockerLabel);
      requireText(blocker.id, `${blockerLabel}.id`);
      requireString(blocker.kind, `${blockerLabel}.kind`);
      requireText(blocker.target_ref, `${blockerLabel}.target_ref`);
      requireString(blocker.state, `${blockerLabel}.state`);
    }
  }
  return row as unknown as Todo;
}

function requireTodoRows(value: unknown, label: string): Todo[] {
  return requireArray(value, label).map((row, index) => requireTodoRow(row, `${label}[${index}]`));
}

function requirePrimaryWait(row: Todo, label: string): TodoPrimaryWait {
  const raw = requireRecord((row as unknown as JsonRecord).primary_wait, `${label}.primary_wait`);
  requireString(raw.kind, `${label}.primary_wait.kind`);
  requireString(raw.target_kind, `${label}.primary_wait.target_kind`);
  if (raw.repo_key !== undefined) requireText(raw.repo_key, `${label}.primary_wait.repo_key`);
  if (raw.pr_number !== undefined) requireNumber(raw.pr_number, `${label}.primary_wait.pr_number`);
  return raw as unknown as TodoPrimaryWait;
}

function requireBlockers(row: Todo, label: string): TodoActiveBlocker[] {
  const raw = requireArray((row as unknown as JsonRecord).active_blockers, `${label}.active_blockers`);
  for (const [index, rawBlocker] of raw.entries()) {
    const blocker = requireRecord(rawBlocker, `${label}.active_blockers[${index}]`);
    requireString(blocker.kind, `${label}.active_blockers[${index}].kind`);
    requireString(blocker.state, `${label}.active_blockers[${index}].state`);
  }
  return raw as unknown as TodoActiveBlocker[];
}

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

const fixturePath = fileURLToPath(new URL("../../../spec/fixtures/todo-board/cases.json", import.meta.url));
const fixtureDocument = requireRecord(JSON.parse(readFileSync(fixturePath, "utf8")) as unknown, "cases.json");
const cases: FixtureCase[] = requireArray(fixtureDocument.cases, "cases.json.cases").map((raw, index) => {
  const item = requireRecord(raw, `cases[${index}]`);
  const name = requireText(item.name, `cases[${index}].name`);
  const input = requireRecord(item.input, `cases[${index}].input`);
  const expected = requireRecord(item.expected, `cases[${index}].expected`);
  return { name, input, expected, ...(typeof item.description === "string" ? { description: item.description } : {}) };
});

const PINNED_CASE_NAMES = ["folded_goal", "closed_history", "merged_managers", "future_enums", "owner_attestation"] as const;

function caseNamed(name: string): FixtureCase {
  const found = cases.find((item) => item.name === name);
  if (!found) throw new Error(`cases.json is missing ${name}`);
  return found;
}

function listPart(c: FixtureCase) {
  const expected = requireRecord(c.expected, `${c.name}.expected`);
  const list = requireRecord(expected.list, `${c.name}.expected.list`);
  const todos = requireTodoRows(list.todos, `${c.name}.expected.list.todos`);
  const board = requireBoard(list.board, `${c.name}.expected.list.board`);
  return { expected, list, todos, board };
}

function replayFoldedGoal(c: FixtureCase): void {
  const { todos: rows, board } = listPart(c);
  expect(rows.map((row) => row.id)).toEqual(["todo_release", "todo_build", "todo_build_report", "todo_test"]);
  expect(rows.map((row) => row.view?.rank)).toEqual([0, 1, 2, 3]);
  expect(board.status_groups.map((group) => group.key)).toEqual([...TODO_BOARD_SECTION_KEYS]);
  expect(board.status_groups.map((group) => group.key)).toEqual([
    "needs_you", "can_wait", "in_progress", "pending_review", "waiting", "todo", "someday", "done", "cancelled",
  ]);

  const inProgress = board.status_groups.find((group) => group.key === "in_progress");
  if (!inProgress) throw new Error("folded_goal: missing in_progress status group");
  expect(inProgress.total_count).toBe(2);
  expect(inProgress.visible_count).toBe(1);
  expect(inProgress.entries).toHaveLength(1);
  const entry = inProgress.entries[0]!;
  expect(String(entry.todo_id)).toBe("todo_release");
  expect(entry.folded_count).toBe(3);
  const folded = (entry.folded_child_ids ?? []).map((id) => String(id));
  expect(folded).toEqual(["todo_build", "todo_build_report", "todo_test"]);
  expect(folded).toEqual(rows.slice(1).map((row) => row.id));

  const topLevelIds = board.status_groups.flatMap((group) => group.entries.map((item) => String(item.todo_id)));
  expect(topLevelIds).toEqual(["todo_release"]);
  for (const id of folded) expect(topLevelIds).not.toContain(id);

  const directChildren = rows.filter((row) => row.part_of === "todo_release");
  expect(directChildren.map((row) => row.id)).toEqual(["todo_build", "todo_test"]);
  const nestedChildren = rows.filter((row) => row.part_of === "todo_build");
  expect(nestedChildren.map((row) => row.id)).toEqual(["todo_build_report"]);
  expect(rows.find((row) => row.id === "todo_build_report")?.part_of).toBe("todo_build");

  const summary = entry.child_summary;
  if (!summary) throw new Error("folded_goal: entry.child_summary is missing");
  const derived = {
    total: directChildren.length,
    open: directChildren.filter((row) => !isClosedForHistory(row)).length,
    needs_you: directChildren.filter((row) => row.view?.phase === "needs_you").length,
    working: directChildren.filter((row) => row.view?.phase === "working").length,
    done: directChildren.filter((row) => isClosedForHistory(row)).length,
  };
  expect(derived).toEqual({ total: 2, open: 1, needs_you: 0, working: 1, done: 1 });
  expect(summary).toEqual(derived);
  expect(rows[0]?.child_summary).toEqual(derived);

  expect(board.sidebar_tree).toHaveLength(1);
  const node = board.sidebar_tree[0]!;
  expect(String(node.todo_id)).toBe("todo_release");
  expect((node.child_ids ?? []).map((id) => String(id))).toEqual(folded);
  expect(node.folded_count).toBe(3);
  expect(node.active_count).toBe(2);
  expect(node.needs_you_count).toBe(0);
  expect(node.child_summary).toEqual(derived);
  expect((board.direction_groups[0]?.todo_ids ?? []).map((id) => String(id))).toEqual(rows.map((row) => row.id));
  expect((board.project_groups?.[0]?.todo_ids ?? []).map((id) => String(id))).toEqual(rows.map((row) => row.id));
  expect(taskSubtaskMeter(rows[0]!, rows.slice(1))).toEqual({ value: 1, total: 2, source: "children" });
}

function decodeLegacyCursor(cursor: string, label: string): { created_at: string; id: string } {
  if (!/^[A-Za-z0-9_-]+$/.test(cursor)) throw new Error(`${label}: cursor is not base64url`);
  let raw: unknown;
  try {
    raw = JSON.parse(Buffer.from(cursor, "base64url").toString("utf8")) as unknown;
  } catch {
    throw new Error(`${label}: cursor is not base64 JSON`);
  }
  const payload = requireRecord(raw, label);
  expect(Object.keys(payload).sort()).toEqual(["created_at", "id"]);
  return {
    created_at: requireText(payload.created_at, `${label}.created_at`),
    id: requireText(payload.id, `${label}.id`),
  };
}

function closedFixture(c: FixtureCase) {
  const { list, todos: listTodos, board } = listPart(c);
  const input = requireRecord(c.input, "closed_history.input");
  expect(requireNumber(input.closed_limit, "closed_history.input.closed_limit")).toBe(1);
  expect(requireNumber(input.page_limit, "closed_history.input.page_limit")).toBe(1);
  const finalRow = requireTodoRow(input.final_row, "closed_history.input.final_row");
  const expected = requireRecord(c.expected, "closed_history.expected");
  const page = requireRecord(expected.page, "closed_history.expected.page");
  const pageTodos = requireTodoRows(page.todos, "closed_history.expected.page.todos");
  expect(requireBoolean(page.has_more, "closed_history.expected.page.has_more")).toBe(true);
  const pageCursor = requireText(page.next_cursor, "closed_history.expected.page.next_cursor");
  const cursors = requireRecord(list.closed_cursors, "closed_history.expected.list.closed_cursors");
  const assistant = requireRecord(cursors.assistant, "closed_history.expected.list.closed_cursors.assistant");
  const cursor = requireText(assistant.next_cursor, "closed_history.expected.list.closed_cursors.assistant.next_cursor");
  expect(requireBoolean(assistant.has_more, "closed_history.expected.list.closed_cursors.assistant.has_more")).toBe(true);

  expect(listTodos.map((row) => row.id)).toEqual(["todo_closed_0"]);
  expect(pageTodos.map((row) => row.id)).toEqual(["todo_closed_1"]);
  expect(finalRow.id).toBe("todo_closed_2");
  expect(decodeLegacyCursor(cursor, "closed_history list cursor")).toEqual({
    created_at: listTodos[0]!.created_at,
    id: listTodos[0]!.id,
  });
  expect(decodeLegacyCursor(pageCursor, "closed_history page cursor")).toEqual({
    created_at: pageTodos[0]!.created_at,
    id: pageTodos[0]!.id,
  });

  const doneGroup = board.status_groups.find((group) => group.key === "done");
  if (!doneGroup) throw new Error("closed_history: missing done status group");
  expect(doneGroup.total_count).toBe(3);
  expect(doneGroup.visible_count).toBe(3);
  expect(doneGroup.entries.map((entry) => String(entry.todo_id))).toEqual([
    "todo_closed_0", "todo_closed_1", "todo_closed_2",
  ]);
  expect(board.counts.done).toBe(3);
  for (const row of [...listTodos, ...pageTodos, finalRow]) expect(isClosedForHistory(row)).toBe(true);
  return { listTodos, pageTodos, finalRow, cursor, pageCursor, board, doneGroup };
}

async function replayClosedHistory(c: FixtureCase): Promise<void> {
  const { listTodos, pageTodos, finalRow, cursor, pageCursor, doneGroup } = closedFixture(c);
  reset();
  getState().features = [];
  updateTodoCache(() => ({
    todos: clone(listTodos),
    olderClosedTodos: [],
    closedCursors: { assistant: { next_cursor: cursor, has_more: true } },
  }));
  apiMock.mockReset();
  apiMock.mockResolvedValueOnce({ todos: clone(pageTodos), has_more: true, next_cursor: pageCursor });

  await loadOlderClosed("assistant");
  expect(apiMock).toHaveBeenCalledTimes(1);
  const firstCall = apiMock.mock.calls[0]!;
  expect(firstCall[0].startsWith("/todos?")).toBe(true);
  const firstUrl = new URL(firstCall[0], "http://hub");
  expect(firstUrl.searchParams.get("cursor")).toBe(cursor);
  expect(firstUrl.searchParams.get("fields")).toBe("list");
  expect(firstUrl.searchParams.get("limit")).toBe("50");
  expect(new Headers((firstCall[1] as { headers?: HeadersInit } | undefined)?.headers).get(MANAGER_HEADER)).toBe("assistant");
  expect(getState().todos.map((row) => row.id)).toEqual(["todo_closed_0", "todo_closed_1"]);
  expect(getState().olderClosedTodos.map((row) => row.id)).toEqual(["todo_closed_1"]);
  expect(getState().closedCursors.assistant).toEqual({ next_cursor: pageCursor, has_more: true });
  expect(closedHistoryError(getState(), "assistant")).toBeNull();

  apiMock.mockResolvedValueOnce({ todos: [clone(finalRow)], has_more: false });
  await loadOlderClosed("assistant");
  expect(apiMock).toHaveBeenCalledTimes(2);
  expect(new URL(apiMock.mock.calls[1]![0], "http://hub").searchParams.get("cursor")).toBe(pageCursor);
  const walkedIds = getState().todos.map((row) => row.id);
  expect(walkedIds).toEqual(["todo_closed_0", "todo_closed_1", "todo_closed_2"]);
  expect(new Set(walkedIds).size).toBe(3);
  expect(getState().olderClosedTodos.map((row) => row.id)).toEqual(["todo_closed_1", "todo_closed_2"]);
  expect(getState().closedCursors.assistant).toEqual({ next_cursor: "", has_more: false });
  expect(closedHistoryError(getState(), "assistant")).toBeNull();
  expect(getState().todos.every((row) => isClosedForHistory(row))).toBe(true);
  expect(doneGroup.total_count).toBe(getState().todos.length);
  expect(doneGroup.entries.map((entry) => String(entry.todo_id))).toEqual(walkedIds);
}

async function replayClosedHistoryDedup(c: FixtureCase): Promise<void> {
  const { listTodos, pageTodos, finalRow, cursor, pageCursor } = closedFixture(c);
  reset();
  getState().features = [];
  updateTodoCache(() => ({
    todos: clone(listTodos),
    olderClosedTodos: [],
    closedCursors: { assistant: { next_cursor: cursor, has_more: true } },
  }));
  apiMock.mockReset();
  apiMock.mockResolvedValueOnce({
    todos: [clone(pageTodos[0]!), clone(listTodos[0]!), clone(pageTodos[0]!)],
    has_more: true,
    next_cursor: pageCursor,
  });
  await loadOlderClosed("assistant");
  expect(getState().todos.map((row) => row.id)).toEqual(["todo_closed_0", "todo_closed_1"]);
  expect(getState().olderClosedTodos.map((row) => row.id)).toEqual(["todo_closed_1"]);

  apiMock.mockResolvedValueOnce({ todos: [clone(pageTodos[0]!), clone(finalRow)], has_more: false });
  await loadOlderClosed("assistant");
  const ids = getState().todos.map((row) => row.id);
  expect(ids).toEqual(["todo_closed_0", "todo_closed_1", "todo_closed_2"]);
  expect(new Set(ids).size).toBe(3);
  expect(getState().olderClosedTodos.map((row) => row.id)).toEqual(["todo_closed_1", "todo_closed_2"]);
  expect(closedHistoryError(getState(), "assistant")).toBeNull();
}

interface ManagerFixture {
  todos: Todo[];
  board: TodoBoardProjection;
}

function mergedFixture(c: FixtureCase) {
  const input = requireRecord(c.input, "merged_managers.input");
  const rawManagers = requireRecord(input.managers, "merged_managers.input.managers");
  const managers: Record<string, ManagerFixture> = {};
  for (const [id, raw] of Object.entries(rawManagers)) {
    const manager = requireRecord(raw, `merged_managers.input.managers.${id}`);
    managers[id] = {
      todos: requireTodoRows(manager.todos, `merged_managers.input.managers.${id}.todos`),
      board: requireBoard(manager.board, `merged_managers.input.managers.${id}.board`),
    };
  }
  expect(Object.keys(managers).sort()).toEqual(["assistant", "m-0c0c0c"]);
  const { expected, list, todos: rows, board } = listPart(c);
  const decisionsRaw = requireRecord(expected.decision_groups, "merged_managers.expected.decision_groups");
  const writeRaw = requireRecord(expected.write, "merged_managers.expected.write");
  return { input, managers, expected, list, rows, board, decisionsRaw, writeRaw };
}

async function replayMergedManagers(c: FixtureCase): Promise<void> {
  const { managers, list, rows, board, decisionsRaw, writeRaw } = mergedFixture(c);
  const managerOrder = ["assistant", "m-0c0c0c"] as const;
  const mergedFromManagers: Todo[] = [];
  for (const managerId of managerOrder) {
    const manager = managers[managerId];
    if (!manager) throw new Error(`merged_managers: missing manager ${managerId}`);
    for (const row of manager.todos) mergedFromManagers.push({ ...row, manager: managerId });
  }
  expect(mergedFromManagers.map((row) => row.id)).toEqual(rows.map((row) => row.id));
  expect(rows.map((row) => row.id)).toEqual([
    "todo_a_decision", "todo_a_pr", "todo_a_report", "todo_b_decision", "todo_b_pr",
  ]);
  expect(rows.map((row) => row.manager)).toEqual([
    "assistant", "assistant", "assistant", "m-0c0c0c", "m-0c0c0c",
  ]);
  for (const [index, row] of rows.entries()) expect(mergedFromManagers[index]).toEqual(row);

  for (const key of BOARD_COUNT_KEYS) {
    const sum = managerOrder.reduce((total, id) => total + managers[id]!.board.counts[key], 0);
    expect(board.counts[key], key).toBe(sum);
  }
  expect(board.counts.open_total).toBe(5);
  for (const group of board.status_groups) {
    const perManager = managerOrder.map((id) => managers[id]!.board.status_groups.find((item) => item.key === group.key));
    if (perManager.some((item) => !item)) throw new Error(`merged_managers: missing status group ${group.key}`);
    const combinedEntries = perManager.flatMap((item) => item!.entries.map((entry) => String(entry.todo_id)));
    expect(group.entries.map((entry) => String(entry.todo_id)), group.key).toEqual(combinedEntries);
    expect(group.total_count, group.key).toBe(perManager.reduce((total, item) => total + item!.total_count, 0));
    expect(group.visible_count, group.key).toBe(perManager.reduce((total, item) => total + item!.visible_count, 0));
  }
  expect(board.status_groups.find((group) => group.key === "needs_you")?.entries.map((entry) => String(entry.todo_id)))
    .toEqual(["todo_a_decision", "todo_b_decision"]);
  expect(board.status_groups.find((group) => group.key === "waiting")?.entries.map((entry) => String(entry.todo_id)))
    .toEqual(["todo_a_pr", "todo_a_report", "todo_b_pr"]);
  expect(board.direction_groups.find((group) => group.direction_id === "conv_release")?.todo_ids.map(String))
    .toEqual(["todo_a_decision", "todo_b_decision"]);
  expect(board.project_groups?.map((group) => group.key)).toEqual([
    "direction:/repositories/repo_mobile",
    "direction:conv_release/project:release",
    "direction:/repositories/repo_service",
  ]);
  expect(board.sidebar_tree.map((node) => String(node.todo_id))).toEqual(rows.map((row) => row.id));

  const scopedBoards: Record<string, TodoBoardProjection> = {
    assistant: managers["assistant"]!.board,
    "m-0c0c0c": managers["m-0c0c0c"]!.board,
  };
  const responseBody = { ...clone(list), boards_by_manager: clone(scopedBoards) };
  apiMock.mockReset();
  apiMock.mockImplementation(async (path) => {
    if (path === "/todos") return clone(responseBody);
    throw new Error(`merged_managers: unexpected api path ${path}`);
  });
  reset();
  getState().features = [];
  await refreshTodos({ invalidate: true });
  expect(apiMock).toHaveBeenCalledTimes(1);
  expect(apiMock.mock.calls[0]![0]).toBe("/todos");
  const query = (apiMock.mock.calls[0]![1] as { query?: Record<string, string> } | undefined)?.query;
  expect(query).toMatchObject({ closed_limit: "20", fields: "list" });
  expect(getState().todoBoard).toEqual(board);
  expect(getState().boardsByManager).toEqual(scopedBoards);
  expect(Object.keys(getState().boardsByManager ?? {})).toEqual(["assistant", "m-0c0c0c"]);
  expect(getState().scopedTodoBoard).toBeUndefined();
  expect(getState().todos.map((row) => row.id)).toEqual(rows.map((row) => row.id));
  expect(getState().todos.map((row) => row.manager)).toEqual(rows.map((row) => row.manager));
  expect(getState().todoRead?.settings_revision).toBe("settings-a");
  expect(getState().todoRead?.settings_revisions_by_manager).toEqual({
    assistant: "settings-a", "m-0c0c0c": "settings-b",
  });
  expect(getState().todoRead?.count_revision).toBeNull();
  expect(getState().todoRead?.count_revisions_by_manager).toEqual({
    assistant: "counts-a", "m-0c0c0c": "counts-b",
  });
  expect(getState().todoRead?.todo_contract).toEqual(list.todo_contract);
  expect(getState().sharedBlockers).toEqual(list.shared_blockers);

  const due = board.due;
  if (!due) throw new Error("merged_managers: board.due is missing");
  expect(due.zone).toBe("Asia/Shanghai");
  expect(due.next_boundary).toBe("2026-12-05T17:00:00+08:00");
  for (const group of due.groups) expect(parseTodoBoardDueKey(group.key)).toBe(group.key);
  const byId = new Map(rows.map((row) => [row.id, row]));
  const dueSections = consumeBoardDue(due, byId);
  expect(dueSections.map((section) => section.key)).toEqual(["overdue", "due_today", "later"]);
  expect(dueSections.map((section) => section.key)).toEqual([...TODO_BOARD_DUE_KEYS]);
  expect(dueSections.map((section) => section.count)).toEqual([1, 2, 2]);
  expect(dueSections.map((section) => section.todos.map((todo) => todo.id)))
    .toEqual(due.groups.map((group) => group.todo_ids.map(String)));
  const narrowedDue = consumeBoardDue(due, byId, (todo) => todo.id === "todo_a_pr");
  expect(narrowedDue.map((section) => section.count)).toEqual([1, 0, 0]);
  expect(narrowedDue[0]?.todos.map((todo) => todo.id)).toEqual(["todo_a_pr"]);

  const rowA = rows.find((row) => row.id === "todo_a_pr");
  const rowB = rows.find((row) => row.id === "todo_b_pr");
  if (!rowA || !rowB) throw new Error("merged_managers: PR rows are missing");
  const waitA = requirePrimaryWait(rowA, "merged_managers.todo_a_pr");
  const waitB = requirePrimaryWait(rowB, "merged_managers.todo_b_pr");
  expect(waitA.pr_number).toBe(123);
  expect(waitB.pr_number).toBe(123);
  expect(waitA.repo_key).toBe("github.com/example/mobile");
  expect(waitB.repo_key).toBe("github.com/example/service");
  expect(waitA.repo_key).not.toBe(waitB.repo_key);
  expect(waitA.repo_id).not.toBe(waitB.repo_id);
  expect(parseTodoWaitKind(waitA.kind)).toBe("pr_merge");
  expect(parseTodoWaitTargetKind(waitA.target_kind)).toBe("pull_request");
  const blockersA = requireBlockers(rowA, "merged_managers.todo_a_pr");
  const blockersB = requireBlockers(rowB, "merged_managers.todo_b_pr");
  expect(primaryWaitMatchesPR(waitA, "https://github.com/example/mobile/pull/123")).toBe(true);
  expect(primaryWaitMatchesPR(waitA, "https://github.com/example/service/pull/123")).toBe(false);
  expect(primaryWaitMatchesPR(waitB, "https://github.com/example/service/pull/123")).toBe(true);
  expect(primaryWaitMatchesPR(waitB, "https://github.com/example/mobile/pull/123")).toBe(false);
  expect(primaryWaitBlocker(waitA, blockersA)?.target_ref).toBe("https://github.com/example/mobile/pull/123");
  expect(primaryWaitBlocker(waitA, blockersB)).toBeUndefined();
  expect(primaryWaitBlocker(waitB, blockersB)?.target_ref).toBe("https://github.com/example/service/pull/123");
  expect(primaryWaitBlocker(waitB, blockersA)).toBeUndefined();
  for (const [label, row] of [["todo_a_pr", rowA], ["todo_b_pr", rowB]] as const) {
    const gate = requireRecord((row as unknown as JsonRecord).repo_gate, `merged_managers.${label}.repo_gate`);
    expect(parseTodoRepoGateState(requireString(gate.state, `merged_managers.${label}.repo_gate.state`)))
      .toBe("checks_pending");
  }
  const sharedBlockers = requireArray(list.shared_blockers, "merged_managers.expected.list.shared_blockers");
  expect(sharedBlockers).toHaveLength(1);
  const sharedBlocker = requireRecord(sharedBlockers[0], "merged_managers.shared_blockers[0]");
  expect(sharedBlocker.key).toBe("pull_request:https://github.com/example/mobile/pull/123");
  expect(requireStringArray(sharedBlocker.todo_ids, "merged_managers.shared_blockers[0].todo_ids"))
    .toEqual(["todo_a_pr", "todo_a_report"]);
  expect(parseTodoSharedBlockerKind(requireString(sharedBlocker.kind, "merged_managers.shared_blockers[0].kind")))
    .toBe("pull_request");

  const decisions = decisionsRaw as unknown as TodoDecisionGroupsResponse;
  const decisionGroups = requireArray(decisions.groups, "merged_managers.expected.decision_groups.groups");
  expect(decisionGroups).toHaveLength(1);
  expect(requireNumber(decisionsRaw.total_pending, "merged_managers.expected.decision_groups.total_pending")).toBe(1);
  const decisionGroup = requireRecord(decisionGroups[0], "merged_managers.expected.decision_groups.groups[0]");
  expect(decisionGroup.key).toBe("todo:todo_a_decision");
  expect(parseTodoDecisionCauseKind(requireString(decisionGroup.cause_kind, "merged_managers.decision_groups.cause_kind")))
    .toBe("singleton");
  expect(decisionGroup.label).toBe("Approve release");
  expect(requireStringArray(decisionGroup.todo_ids, "merged_managers.decision_groups.todo_ids"))
    .toEqual(["todo_a_decision"]);
  expect(requireNumber(decisionGroup.count, "merged_managers.decision_groups.count")).toBe(1);
  expect((board.pending_decisions ?? []).map((item) => String(item.todo_id)))
    .toEqual(["todo_a_decision", "todo_b_decision"]);
  for (const item of board.pending_decisions ?? []) {
    expect(requireText(item.ask_id, "merged_managers.pending_decision.ask_id")).toBeTruthy();
    expect(requireText(item.asked_at, "merged_managers.pending_decision.asked_at")).toBeTruthy();
    const ask = requireRecord(item.ask, "merged_managers.pending_decision.ask");
    expect(requireText(ask.verdict, "merged_managers.pending_decision.ask.verdict")).toBe("Choose a release window");
  }

  expect(applyTodoCountDeltaFromBoardReads).toBe(applyTodoCountDelta);
  const write = writeRaw as unknown as TodoWriteDelta;
  const writeCounts = requireBoardCounts(writeRaw.counts, "merged_managers.expected.write.counts");
  expect(writeCounts.todo).toBe(-1);
  expect(writeCounts.waiting).toBe(1);
  expect(writeCounts.open_total).toBe(0);
  for (const key of BOARD_COUNT_KEYS) {
    if (key !== "todo" && key !== "waiting") expect(writeCounts[key], key).toBe(0);
  }
  const base = requireText(writeRaw.base_count_revision, "merged_managers.expected.write.base_count_revision");
  const next = requireText(writeRaw.count_revision, "merged_managers.expected.write.count_revision");
  expect(base).toBe("counts-before-a");
  expect(next).toBe("counts-a");
  const writeSummary = requireRecord(writeRaw.summary, "merged_managers.expected.write.summary");
  expect(writeSummary.todo_id).toBe("todo_a_pr");
  expect(parseTodoBoardSectionKey(requireString(writeSummary.section, "merged_managers.write.summary.section")))
    .toBe("waiting");
  const summaryWait = requireRecord(writeSummary.primary_wait, "merged_managers.write.summary.primary_wait");
  expect(parseTodoWaitTargetKind(requireString(summaryWait.target_kind, "merged_managers.write.primary_wait.target_kind")))
    .toBe("pull_request");
  expect(summaryWait.url).toBe("https://github.com/example/mobile/pull/123");
  expect(summaryWait.repo_key).toBe("github.com/example/mobile");
  expect(summaryWait.pr_number).toBe(123);

  const preState: Pick<State, "todoBoard" | "boardsByManager" | "scopedTodoBoard" | "todoRead"> = {
    todoBoard: clone(board),
    boardsByManager: clone(scopedBoards),
    scopedTodoBoard: undefined,
    todoRead: { count_revisions_by_manager: { assistant: base, "m-0c0c0c": "counts-b" } },
  };
  const patched = applyTodoCountDeltaFromBoardReads(preState, "assistant", write);
  if (!patched) throw new Error("merged_managers: signed delta did not apply to its base revision");
  expect(patched.todoBoard?.counts).toEqual({
    needs_you: 2, can_wait: 0, in_progress: 0, pending_review: 0, waiting: 4,
    todo: -1, someday: 0, done: 0, cancelled: 0, open_total: 5,
  });
  expect(patched.boardsByManager?.assistant?.counts).toEqual({
    needs_you: 1, can_wait: 0, in_progress: 0, pending_review: 0, waiting: 3,
    todo: -1, someday: 0, done: 0, cancelled: 0, open_total: 3,
  });
  expect(patched.boardsByManager?.["m-0c0c0c"]).toEqual(scopedBoards["m-0c0c0c"]);
  const expectedRevisions = requireRecord(
    list.count_revisions_by_manager,
    "merged_managers.expected.list.count_revisions_by_manager",
  ) as Record<string, string>;
  expect(patched.todoRead?.count_revisions_by_manager).toEqual({ assistant: next, "m-0c0c0c": "counts-b" });
  expect(patched.todoRead?.count_revisions_by_manager).toEqual(expectedRevisions);
  expect(patched.scopedTodoBoard).toBeUndefined();
  expect(preState.todoBoard?.counts.todo).toBe(0);
  expect(preState.boardsByManager?.assistant?.counts.waiting).toBe(2);
  expect(applyTodoCountDelta(preState, undefined, write)).toEqual(patched);
  expect(applyTodoCountDelta(preState, "m-0c0c0c", write)).toBeUndefined();
  expect(applyTodoCountDelta(
    { ...preState, todoRead: { count_revisions_by_manager: expectedRevisions } },
    "assistant",
    write,
  )).toBeUndefined();
  expect(applyTodoCountDelta(getState(), "assistant", write)).toBeUndefined();
  expect(applyTodoCountDelta(preState, "assistant", { counts: writeCounts, count_revision: next })).toBeUndefined();
  expect(applyTodoCountDelta(preState, "assistant", { base_count_revision: base, count_revision: next }))
    .toBeUndefined();

  const singleRevisionState: Pick<State, "todoBoard" | "boardsByManager" | "scopedTodoBoard" | "todoRead"> = {
    todoBoard: clone(board),
    boardsByManager: undefined,
    scopedTodoBoard: undefined,
    todoRead: { count_revision: base },
  };
  const singlePatch = applyTodoCountDelta(singleRevisionState, "assistant", write);
  expect(singlePatch?.todoBoard?.counts.todo).toBe(-1);
  expect(singlePatch?.todoRead?.count_revision).toBe(next);
  expect(applyTodoCountDelta(
    { ...singleRevisionState, todoRead: { count_revision: next } },
    "assistant",
    write,
  )).toBeUndefined();
}

function expectUnknownFallback<T extends { unknown: string }>(
  parse: (raw: string) => string | T,
  raw: string,
  label: string,
): void {
  const parsed = parse(raw);
  if (typeof parsed === "string") throw new Error(`${label}: ${raw} parsed as known ${parsed}`);
  expect(parsed).toEqual({ unknown: raw });
  expect(Object.keys(parsed)).toEqual(["unknown"]);
}

function expectKnownValue(
  parse: (raw: string) => string | { unknown: string },
  raw: string,
  label: string,
): void {
  const parsed = parse(raw);
  if (typeof parsed !== "string") throw new Error(`${label}: ${raw} fell back to unknown`);
  expect(parsed).toBe(raw);
}

function replayFutureEnums(c: FixtureCase): void {
  const input = requireRecord(c.input, "future_enums.input");
  const list = requireRecord(input.list, "future_enums.input.list");
  const rows = requireTodoRows(list.todos, "future_enums.input.list.todos");
  const board = requireBoard(list.board, "future_enums.input.list.board");
  const expected = requireRecord(c.expected, "future_enums.expected");
  expect(rows).toHaveLength(1);
  const row = rows[0]!;

  const group = board.status_groups[0];
  if (!group) throw new Error("future_enums: status group is missing");
  expect(group.key).toBe("waiting_on_workflow");
  expectUnknownFallback(parseTodoBoardSectionKey, group.key, "future_enums section");
  expect(boardSectionToTriageSection(group.key)).toBe(requireText(expected.section, "future_enums.expected.section"));
  expect(boardSectionToTriageSection(group.key)).toBe("other");

  const gate = requireRecord((row as unknown as JsonRecord).repo_gate, "future_enums.repo_gate");
  const gateState = requireText(gate.state, "future_enums.repo_gate.state");
  expect(gateState).toBe("awaiting_external_check");
  expectUnknownFallback(parseTodoRepoGateState, gateState, "future_enums repo_gate.state");
  expect(repoGateTone(gateState)).toBe(requireText(expected.repo_gate_tone, "future_enums.expected.repo_gate_tone"));
  expect(repoGateTone(gateState)).toBe("muted");

  const wait = requirePrimaryWait(row, "future_enums");
  expect(parseTodoWaitKind(wait.kind)).toBe("external_event");
  expect(wait.target_kind).toBe("workflow_run");
  expectUnknownFallback(parseTodoWaitTargetKind, wait.target_kind, "future_enums primary_wait.target_kind");

  const blockers = requireBlockers(row, "future_enums");
  expect(blockers).toHaveLength(1);
  const blocker = blockers[0]!;
  expectUnknownFallback(parseTodoActiveBlockerKind, blocker.kind as string, "future_enums blocker kind");
  expect(parseTodoBlockerState(blocker.state)).toBe("active");

  for (const key of TODO_BOARD_SECTION_KEYS) expectKnownValue(parseTodoBoardSectionKey, key, "section");
  for (const value of TODO_BOARD_ITEM_TYPES) expectKnownValue(parseTodoBoardItemType, value, "item_type");
  for (const value of TODO_BOARD_DUE_KEYS) expectKnownValue(parseTodoBoardDueKey, value, "due");
  for (const value of TODO_REPO_GATE_STATES) expectKnownValue(parseTodoRepoGateState, value, "repo_gate");
  for (const value of TODO_ACTIVE_BLOCKER_KINDS) expectKnownValue(parseTodoActiveBlockerKind, value, "blocker");
  for (const value of TODO_DECISION_CAUSE_KINDS) expectKnownValue(parseTodoDecisionCauseKind, value, "cause");
  expectUnknownFallback(parseTodoBoardItemType, "future_item_type", "item_type");
  expectUnknownFallback(parseTodoBoardDueKey, "due_next_week", "due");
  expectUnknownFallback(parseTodoDecisionCauseKind, "shared_future", "cause");
  expectUnknownFallback(parseTodoBlockerState, "paused_future", "blocker state");
  expectUnknownFallback(parseTodoBlockerTargetStatus, "merged_future", "target status");
  expectUnknownFallback(parseTodoSharedBlockerKind, "check_future", "shared blocker");
  expectUnknownFallback(parseTodoDecisionOutsideKind, "worker_future", "outside kind");
  expectUnknownFallback(parseTodoDecisionSuggestionKind, "future_suggestion", "suggestion kind");
  expectUnknownFallback(parseTodoWaitKind, "future_wait", "wait kind");
  expectUnknownFallback(parseTodoWaitTargetKind, "future_target", "wait target");

  expect(parseTodoBoardItemType("task")).toBe("task");
  expect(parseTodoWaitKind("external_event")).toBe("external_event");
  expect(parseTodoActiveBlockerKind("todo_done")).toBe("todo_done");
  expect(parseTodoDecisionOutsideKind("extension")).toBe("extension");
  expect(parseTodoDecisionSuggestionKind("standing_authorization")).toBe("standing_authorization");
  expect(parseTodoBlockerTargetStatus("open")).toBe("open");
  expect(parseTodoSharedBlockerKind("pull_request")).toBe("pull_request");
}

function requireOwnerAttestation(value: unknown, label: string): TodoOwnerAttestation {
  const raw = requireRecord(value, label);
  const decisionId = raw.decision_id === undefined
    ? undefined
    : todoDecisionID(requireText(raw.decision_id, `${label}.decision_id`));
  const askId = todoAskID(requireText(raw.ask_id, `${label}.ask_id`));
  const optionLabel = requireText(raw.option_label, `${label}.option_label`);
  const whyOwner = raw.why_owner === undefined ? undefined : requireText(raw.why_owner, `${label}.why_owner`);
  const completionMode = requireText(raw.completion_mode, `${label}.completion_mode`);
  const gate = requireText(raw.gate, `${label}.gate`);
  const deliveryPrs = raw.delivery_prs === undefined
    ? undefined
    : requireStringArray(raw.delivery_prs, `${label}.delivery_prs`);
  const deliveryIssues = raw.delivery_issues === undefined
    ? undefined
    : requireStringArray(raw.delivery_issues, `${label}.delivery_issues`);
  let prHeads: Record<string, string> | undefined;
  if (raw.pr_heads !== undefined) {
    const heads = requireRecord(raw.pr_heads, `${label}.pr_heads`);
    prHeads = {};
    for (const [url, sha] of Object.entries(heads)) {
      requireText(url, `${label}.pr_heads key`);
      const digest = requireText(sha, `${label}.pr_heads[${url}]`);
      if (!/^[0-9a-f]{40}$/.test(digest)) {
        throw new Error(`${label}.pr_heads[${url}]: expected a 40-character lowercase hex SHA`);
      }
      prHeads[url] = digest;
    }
  }
  let repoRevision: number | undefined;
  if (raw.repo_revision !== undefined) {
    repoRevision = requireInteger(raw.repo_revision, `${label}.repo_revision`);
    if (repoRevision < 0) throw new Error(`${label}.repo_revision: expected a non-negative integer`);
  }
  let attestedAt: string | undefined;
  if (raw.attested_at !== undefined) {
    attestedAt = requireText(raw.attested_at, `${label}.attested_at`);
    if (!Number.isFinite(Date.parse(attestedAt))) {
      throw new Error(`${label}.attested_at: expected an RFC 3339 time`);
    }
  }
  return {
    ...(decisionId !== undefined ? { decision_id: decisionId } : {}),
    ask_id: askId,
    option_label: optionLabel,
    ...(whyOwner !== undefined ? { why_owner: whyOwner } : {}),
    completion_mode: completionMode,
    gate,
    ...(deliveryPrs !== undefined ? { delivery_prs: deliveryPrs } : {}),
    ...(deliveryIssues !== undefined ? { delivery_issues: deliveryIssues } : {}),
    ...(prHeads !== undefined ? { pr_heads: prHeads } : {}),
    ...(repoRevision !== undefined ? { repo_revision: repoRevision } : {}),
    ...(attestedAt !== undefined ? { attested_at: attestedAt } : {}),
  };
}

function replayOwnerAttestation(c: FixtureCase): void {
  const expected = requireRecord(c.expected, "owner_attestation.expected");
  const raw = requireRecord(expected.owner_attestation, "owner_attestation.expected.owner_attestation");
  const attestation = requireOwnerAttestation(raw, "owner_attestation");
  expect(Object.keys(raw).sort()).toEqual([
    "ask_id", "attested_at", "completion_mode", "decision_id", "delivery_issues",
    "delivery_prs", "gate", "option_label", "pr_heads", "repo_revision", "why_owner",
  ]);
  expect(attestation.decision_id).toBe("dec_attest_1");
  expect(attestation.ask_id).toBe("ix_accept_1");
  expect(attestation.option_label).toBe("Approve and close");
  expect(attestation.why_owner).toBe("acceptance");
  expect(attestation.completion_mode).toBe("verified");
  expect(attestation.gate).toBe("live");
  expect(attestation.delivery_prs).toEqual(["https://github.com/example/repo/pull/42"]);
  expect(attestation.delivery_issues).toEqual(["https://github.com/example/repo/issues/10"]);
  expect(attestation.pr_heads).toEqual({
    "https://github.com/example/repo/pull/42": "0123456789abcdef0123456789abcdef01234567",
  });
  expect(attestation.repo_revision).toBe(3);
  expect(attestation.attested_at).toBe("2026-12-17T12:00:00Z");
  expect(Number.isFinite(Date.parse(attestation.attested_at ?? ""))).toBe(true);
  expect(clone(attestation)).toEqual(raw);
  expect(attestation).toEqual(raw);

  const minimal = requireOwnerAttestation(
    { ask_id: "ask_min", option_label: "Approve", completion_mode: "verified", gate: "live" },
    "minimal attestation",
  );
  expect(minimal).toEqual({
    ask_id: "ask_min", option_label: "Approve", completion_mode: "verified", gate: "live",
  });
}

const HANDLERS: Record<string, (c: FixtureCase) => Promise<void> | void> = {
  folded_goal: replayFoldedGoal,
  closed_history: replayClosedHistory,
  merged_managers: replayMergedManagers,
  future_enums: replayFutureEnums,
  owner_attestation: replayOwnerAttestation,
};

function runCase(c: FixtureCase): Promise<void> | void {
  const handler = HANDLERS[c.name];
  if (!handler) throw new Error(`no Web replay handler for case ${c.name}`);
  return handler(c);
}

beforeEach(() => {
  reset();
  resetRoster();
  resetScopedConversationMemberships();
  apiMock.mockReset();
  getState().features = [];
});

afterEach(() => {
  reset();
  resetRoster();
  resetScopedConversationMemberships();
  vi.unstubAllGlobals();
});

describe("shared To-do board cases manifest", () => {
  it("cases.json pins exactly the five shared cases in order", () => {
    expect(cases).toHaveLength(5);
    expect(cases.map((c) => c.name)).toEqual([...PINNED_CASE_NAMES]);
    expect(Object.keys(HANDLERS).sort()).toEqual([...PINNED_CASE_NAMES].sort());
  });

  it.each(cases)("$name replays through Web production helpers", async (c) => {
    await runCase(c);
  });
});

describe("closed history deduplication", () => {
  it("does not double-count repeated rows across cursor pages", async () => {
    await replayClosedHistoryDedup(caseNamed("closed_history"));
  });
});

describe("anti-vacuity guards", () => {
  it("rejects malformed fixture shapes instead of passing silently", () => {
    expect(() => requireRecord(null, "x")).toThrow();
    expect(() => requireRecord([], "x")).toThrow();
    expect(() => requireArray({}, "x")).toThrow();
    expect(() => requireText("", "x")).toThrow();
    expect(() => requireNumber(Number.NaN, "x")).toThrow();
    expect(() => requireTodoRows([{ id: "only" }], "x")).toThrow();
    expect(() => requireBoard({ status_groups: [] }, "x")).toThrow();
    expect(() => runCase({ name: "unsupported_future_case", input: {}, expected: {} }))
      .toThrow(/no Web replay handler/);
    expect(() => expectUnknownFallback(parseTodoBoardSectionKey, "waiting", "x")).toThrow();
    expect(() => expectKnownValue(parseTodoBoardSectionKey, "waiting_on_workflow", "x")).toThrow();
  });

  it("fails when pinned folded_goal fields are tampered", () => {
    const tampered = clone(caseNamed("folded_goal"));
    const expected = requireRecord(tampered.expected, "tampered.expected");
    const list = requireRecord(expected.list, "tampered.list");
    const board = requireRecord(list.board, "tampered.board");
    const groups = requireArray(board.status_groups, "tampered.status_groups")
      .map((raw, index) => requireRecord(raw, `tampered.status_groups[${index}]`));
    const inProgress = groups.find((group) => group.key === "in_progress");
    if (!inProgress) throw new Error("tampered fixture lost in_progress");
    const entries = requireArray(inProgress.entries, "tampered.entries")
      .map((raw, index) => requireRecord(raw, `tampered.entries[${index}]`));
    delete entries[0]!.child_summary;
    expect(() => replayFoldedGoal(tampered)).toThrow(/child_summary/);
  });

  it("fails when the closed history cursor or page is tampered", async () => {
    const tampered = clone(caseNamed("closed_history"));
    const expected = requireRecord(tampered.expected, "tampered.expected");
    const list = requireRecord(expected.list, "tampered.list");
    const cursors = requireRecord(list.closed_cursors, "tampered.closed_cursors");
    const assistant = requireRecord(cursors.assistant, "tampered.assistant");
    assistant.next_cursor = Buffer.from(
      JSON.stringify({ created_at: "2026-10-05T09:00:00Z", id: "todo_wrong" }),
      "utf8",
    ).toString("base64url");
    await expect(replayClosedHistory(tampered)).rejects.toThrow();
  });

  it("fails when merged manager rows or owner attestation fields are tampered", async () => {
    const tampered = clone(caseNamed("merged_managers"));
    const input = requireRecord(tampered.input, "tampered.input");
    const managers = requireRecord(input.managers, "tampered.managers");
    const managerB = requireRecord(managers["m-0c0c0c"], "tampered.managerB");
    const managerRows = requireArray(managerB.todos, "tampered.managerB.todos")
      .map((raw, index) => requireRecord(raw, `tampered.managerB.todos[${index}]`));
    const managerRowB = managerRows.find((row) => row.id === "todo_b_pr");
    if (!managerRowB) throw new Error("tampered fixture lost manager todo_b_pr");
    const managerWait = requireRecord(managerRowB.primary_wait, "tampered.manager.todo_b_pr.primary_wait");
    managerWait.repo_key = "github.com/example/mobile";
    const expected = requireRecord(tampered.expected, "tampered.expected");
    const list = requireRecord(expected.list, "tampered.list");
    const rows = requireArray(list.todos, "tampered.todos")
      .map((raw, index) => requireRecord(raw, `tampered.todos[${index}]`));
    const rowB = rows.find((row) => row.id === "todo_b_pr");
    if (!rowB) throw new Error("tampered fixture lost todo_b_pr");
    const wait = requireRecord(rowB.primary_wait, "tampered.todo_b_pr.primary_wait");
    wait.repo_key = "github.com/example/mobile";
    await expect(replayMergedManagers(tampered)).rejects.toThrow(/example\/service/);

    const tamperedAttestation = clone(caseNamed("owner_attestation"));
    const attestationExpected = requireRecord(tamperedAttestation.expected, "tampered.expected");
    const attestation = requireRecord(
      attestationExpected.owner_attestation,
      "tampered.owner_attestation",
    );
    delete attestation.ask_id;
    expect(() => replayOwnerAttestation(tamperedAttestation)).toThrow();
    expect(() => requireOwnerAttestation(
      { ask_id: "ask_min", option_label: "Approve", completion_mode: "verified", gate: "live", pr_heads: { "https://example.invalid/pr/1": "not-a-sha" } },
      "bad heads",
    )).toThrow(/SHA/);
  });

  it("fails when future_enums expected section is tampered", () => {
    const tampered = clone(caseNamed("future_enums"));
    const expected = requireRecord(tampered.expected, "tampered.expected");
    expected.section = "needs_you";
    expect(() => replayFutureEnums(tampered)).toThrow();
  });
});
