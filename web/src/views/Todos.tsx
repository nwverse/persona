import {
  createContext,
  lazy,
  memo,
  Suspense,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
  type RefObject,
} from "react";
import { BatchReorganizeBar } from "../components/BatchReorganizeBar";
import { SharedBlockersStrip } from "../components/SharedBlockersStrip";
import { TodoDirectionPicker } from "../components/TodoDirectionPicker";
import { TodoParentPicker } from "../components/TodoParentPicker";
import {
  boardAttention,
  boardSectionMap,
  consumeBoardDirectionGroups,
  consumeBoardStatusGroups,
  isBoardOpen,
} from "../features/todos/board-consumer";
import { loadOlderClosed } from "../features/todos/closed-history";
import { viewDrawOn } from "../features/todos/model/view-gates";
import { drawnFromView, openAsDrawn } from "../features/todos/model/view-triage";
import { pref, setPref, useTodoPreference } from "../features/todos/preferences";
import { groupTodosByProject, type TodoProjectGroup } from "../features/todos/project-groups";
import {
  formatRowRepoGate,
  formatRowRepoGateTitle,
  repoGatePRLook,
  repoGateTone,
  shouldShowRowRepoGate,
  type RepoGateTone,
} from "../features/todos/repo-gate";
import { formatDate, t } from "../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../lib/api";
import { foldedState } from "../lib/child-sessions";
import { scoped, useScope } from "../lib/current-assistant";
import { useCachedDirectionNames } from "../lib/direction-names";
import { directionTitle, groupsByDirection, refreshDirectionTree, useDirectionTree, type Direction } from "../lib/direction-tree";
import { ago } from "../lib/format";
import { lazyPage } from "../lib/lazy-page";
import { sameManager, useShownManager } from "../lib/manager-choice";
import { plainMarkdown } from "../lib/plain-markdown";
import { hasRequestPieces } from "../lib/request-pieces";
import type { Route } from "../lib/router";
import { navigate } from "../lib/router";
import { useScrollMemory } from "../lib/scroll-memory";
import { stateName } from "../lib/state-labels";
import { dropTodo, getState, putTodo, refreshTodos, useStore } from "../lib/store";
import { parkedLine, progressLine } from "../lib/supervision";
import { orderWaitGroups } from "../lib/task-wait";
import { timeMs } from "../lib/times";
import { dayKey, isCalendarMode, parseDayKey, startOfDay, type CalendarMode } from "../lib/todo-calendar";
import { cancellationReason, seenCanFile } from "../lib/todo-details";
import { createEffectiveDirectionResolver, type EffectiveDirection } from "../lib/todo-effective-direction";
import { foldGoalTasks, nestSectionHierarchy, type GoalFoldResult, type GoalSummary, type SectionHierarchyEntry } from "../lib/todo-goal-fold";
import {
  hiddenWaiting,
  isTodoKindFilter,
  isTodoListFilter,
  isTodoListSort,
  listFilterCounts,
  matchesKindFilter,
  matchesListFilter,
  sortTodosForList,
  sortTriageGroups,
  TODO_LIST_FILTERS,
  TODO_LIST_SORTS,
  type TodoKindFilter,
  type TodoListFilter,
  type TodoListSort,
} from "../lib/todo-list-filter";
import { useOwnerNeeds, useTodoBoard, useTodoLookup, useTodoMinute } from "../lib/todo-owner-needs";
import { projectNames, useTodoProjects } from "../lib/todo-projects";
import {
  eligibleParentTargets,
  reorganizeDirectionOptions,
  reorganizeTodos,
  resolveDirectionSections,
  type TodoReorganizeRequest,
} from "../lib/todo-reorganize";
import { useRestoredTodos } from "../lib/todo-restore";
import { setTodoSeen, todoSeenOn } from "../lib/todo-seen";
import { findSelectedBlocker, matchesSharedBlocker, parseSharedBlockers } from "../lib/todo-shared-blockers";
import {
  isPersonalSlimRow,
  repoCountOf,
  sectionStartsFoldedV2,
  selectSlimLine2Badges,
  slimSecondaryCue,
  type SlimCueTone,
  type SlimLine2BadgeKind,
} from "../lib/todo-slim-row";
import { stepsWords } from "../lib/todo-steps";
import { boundThread, threadLine, todoThreadsOn } from "../lib/todo-thread";
import { treeStateLabel, type TreeState } from "../lib/todo-tree";
import {
  checksAsOpen,
  countsAsOpen,
  FOLDED_SECTIONS,
  lastActivity,
  openMergePRs,
  sectionStartsFolded,
  supersededFailedStarts,
  triage,
  TRIAGE_SECTIONS,
  triageTodos,
  type OwnerNeed,
  type Triage,
  type TriageGroup,
  type TriageResult,
  type TriageRule,
  type TriageSection,
} from "../lib/todo-triage";
import { todoLook, waitOf, type WaitReason } from "../lib/todo-wait-reason";
import {
  deleteTodo,
  fetchTodoMergeTrain,
  heldDelivery,
  isAutoDone,
  isCancelled,
  isOverdue,
  mostUrgentAgent,
  normalizedPR,
  openAsk,
  orphanedLine,
  responsibleOf,
  shownStatus,
  sortTodos,
  strikesThrough,
  taskNow,
  TODO_TONE_CLASS,
  todoDueText,
  todoRestLook,
  todoStatus,
  todoSupervisorLabel,
  updateTodo,
  type MergeTrainTodoBadge,
  type PRFacts,
  type SessionLookup,
  type Todo,
  type TodoPatch,
  type TodoStatus,
} from "../lib/todos";
import type { Interaction, StatusMarkState } from "../lib/types";
import { todoUltracode } from "../lib/ultracode";
import { usageLimitLabel } from "../lib/usage-limit";
import { useFolded } from "../lib/use-folded";
import { ONE_PANE, useMedia } from "../lib/viewport";
import { Button, cx, Dialog, IconButton, Loading, Menu, toast, useMenu } from "../ui/atoms";
import { contextMenuProps } from "../ui/context-menu";
import { Icon } from "../ui/icons";
import type { MenuAt, MenuItem } from "../ui/menu-model";
import { SearchField } from "../ui/SearchField";
import { StatusMark } from "../ui/StatusMark";
import { scrollBehavior } from "../ui/stream/motion";
import { Empty, Segmented, Tag } from "./assistant/parts";
import { ReviewBadge } from "./assistant/Supervision";
import { TaskWaitInfo } from "./assistant/TaskWaitInfo";
import { UltraMark } from "./chat/Ultracode";
import { DirectionCountsText } from "./DirectionMarks";
import { OfflineState, useShownOffline } from "./ManagerParts";
import { PageBoundary } from "./PageBoundary";
import { settingsHref } from "./settings/nav";
import { todoRowMenu } from "./todo-row-menu";
import { TodoAskLine } from "./TodoAsk";
import { TodoBoard } from "./TodoBoard";
import { TodoCalendar, type CalendarSlot } from "./TodoCalendar";
import { prLink } from "./TodoStageBar";

import { askText, ownerCard } from "../features/todos/ask-text";
import { TodoDetail } from "../features/todos/detail/TodoDetail";
import { decisionQueueCandidates } from "../features/todos/dialogs/decision-queue-candidates";
import { DecisionQueuePanel, HandoverDialog, NewTodoDialog } from "../features/todos/dialogs/lazy-dialogs";
import { ReportConcernDialog, TodoDueDialog } from "../features/todos/dialogs/TodoActionDialogs";
import { hasOpenOverlayModal, isEditableTarget } from "../features/todos/keyboard";
import { mergeTrainBadgeText } from "../features/todos/merge-train-labels";

/** What this browser was last on (#2029): the list or the calendar, the calendar's mode, and whether it shows done ones. */
const VIEW_KEY = "persona.todos.view";
const MODE_KEY = "persona.todos.calendar.mode";
const DONE_KEY = "persona.todos.calendar.showDone";
const CALENDAR_DAY_KEY = "persona.todos.calendar.day";
/** The list by status sections (default, #3156), by folder (#2526), by pinned direction (#4352) or as a graph of requests. */
const GROUPING_KEY = "persona.todos.grouping";
/** The list's filter by due date and its order inside each section (#3740), kept per browser like the view. */
const FILTER_KEY = "persona.todos.filter";
const SORT_KEY = "persona.todos.sort";

/** A filter's and a sort's name, as the menu and the chip say them. */
const filterLabel = (f: TodoListFilter) => t(`todos.filter_${f}`);
const sortLabel = (s: TodoListSort, todosV2 = false) =>
  todosV2 && s === "recent" ? t("todos.v2_sort_smart") : t(`todos.sort_${s}`);
const kindFilterLabel = (k: TodoKindFilter) => t(`todos.kind_filter_${k}`);

type TodoGrouping = "status" | "folder" | "direction" | "request";

/** Tracks currently expanded & visibly mounted list row IDs while Batch Reorganize mode is active (#17696). */
interface ReorganizeVisibilityRegistry {
  register: (id: string) => () => void;
  currentIds: () => string[];
}

const ReorganizeVisibilityContext = createContext<ReorganizeVisibilityRegistry | null>(null);

const DONE_UNCATEGORIZED_ID = "__uncategorized__";

type CompletedDirectionBucket = {
  id: string;
  label: string;
  uncategorized: boolean;
  todos: Todo[];
  count: number;
};

function mergeTrainPRKey(url: string, pr?: PRFacts): string | undefined {
  if (!url || (pr && (pr.state !== "open" || pr.draft))) return undefined;
  return JSON.stringify([url, pr?.head_oid, pr?.review, pr?.checks, pr?.conflicts]);
}

function mergeTrainKey(todos: readonly Todo[], manager: string): string {
  const keys: string[] = [];
  for (const todo of todos) {
    if (todo.done_at || isCancelled(todo) || !sameManager(todo.manager, manager)) continue;
    const url = normalizedPR(todo.pr_url);
    const facts = normalizedPR(todo.pr_status?.url) === url ? todo.pr_status : undefined;
    const prs = [mergeTrainPRKey(url, facts)];
    for (const pr of todo.other_prs ?? []) {
      const earlier = normalizedPR(pr.url);
      if (earlier !== url) prs.push(mergeTrainPRKey(earlier, pr));
    }
    const open = prs.filter((pr) => pr !== undefined).sort();
    if (open.length) {
      const blockers = (todo.active_blockers ?? [])
        .filter((b) => b.kind === "merge_train")
        .map((b) => JSON.stringify([b.target_ref, b.state, b.attempts])).sort();
      keys.push(JSON.stringify([todo.id, open, blockers]));
    }
  }
  return keys.length ? JSON.stringify(keys.sort()) : "";
}

type ClosedHistory = {
  hasMore: boolean;
  loading: boolean;
  error: string | null;
  onLoad: () => void;
};

/** The grouping saved in this browser; status for none or an unknown one. */
function todoGrouping(saved: string | null): TodoGrouping {
  return saved === "folder" || saved === "direction" || saved === "request" ? saved : "status";
}

/** The calendar's address: its mode, the day it shows, the to-do open beside it. */
function calendarRoute(mode: CalendarMode, day: number, id?: string, manager?: string): Route {
  return { name: "todos", view: "calendar", mode, date: dayKey(day), ...(id ? { id, manager } : {}) };
}

function boardRoute(id?: string, manager?: string): Route {
  return { name: "todos", view: "board", ...(id ? { id, manager } : {}) };
}

type TodosViewProps = {
  selectedId?: string;
  /** The calendar (#2029) or read-only progress board (#12713) rather than the list; calendar mode/day from the address. */
  view?: "list" | "calendar" | "board";
  mode?: CalendarMode;
  date?: string;
  onToggleSidebar?: () => void;
  manager?: string;
};

const DirectionDetail = lazyPage(() => import("../features/external-sources/DirectionDetail").then((m) => m.DirectionDetail), { listed: false });

export function TodosView({ directionId, ...props }: TodosViewProps & { directionId?: string }) {
  return directionId
    ? <PageBoundary page="direction-detail">
        <Suspense fallback={<Loading />}>
          <DirectionDetail id={directionId} manager={props.manager} onToggleSidebar={props.onToggleSidebar} />
        </Suspense>
      </PageBoundary>
    : <TodoListView {...props} />;
}

function TodoListView({
  selectedId,
  manager: selectedManager,
  view,
  mode: routeMode,
  date,
  onToggleSidebar,
}: TodosViewProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const repositoryManager = useShownManager();
  // with several assistants, the current one's to-dos (docs/assistant/managers.md "Clients"); a link to another assistant's
  // to-do still opens it, without switching
  const everyTodo = useStore((s) => s.todos);
  const scope = useScope();
  const assistant = useStore((s) => s.assistant);
  const todosV2 = assistant?.todos_v2 === true && sameManager(assistant.manager ?? repositoryManager, repositoryManager);
  const serverBoard = useTodoBoard(scope);
  const legacyNeeds = useOwnerNeeds(!serverBoard);
  const ownTodos = useMemo(() => scoped(everyTodo, scope), [everyTodo, scope]);
  const todos = useMemo(() => {
    if (selectedId && selectedManager) {
      const chosen = everyTodo.find((td) => td.id === selectedId && sameManager(td.manager, selectedManager));
      if (chosen && ownTodos.includes(chosen)) return ownTodos;
      const others = ownTodos.filter((td) => td.id !== selectedId);
      return chosen ? [...others, chosen] : others;
    }
    const linked = selectedId && !ownTodos.some((x) => x.id === selectedId) ? everyTodo.filter((x) => x.id === selectedId) : [];
    return linked.length ? [...ownTodos, ...linked] : ownTodos;
  }, [everyTodo, ownTodos, selectedId, selectedManager]);
  const todosLoaded = useStore((s) => s.todosLoaded);
  const todosError = useStore((s) => s.todosError);
  const todosSupported = useStore((s) => s.todosSupported);
  // the current assistant offline (several assistants): the hub's merged list leaves it out, so none here means it
  // couldn't answer; the page says so instead of the empty one
  const offline = useShownOffline();
  const machines = useStore((s) => s.machines);
  const interactions = useStore((s) => s.interactions);
  // its to-dos' Agents as the sidebar's badge reads them (lib/todo-owner-needs.ts): an open task's Agent outside the list's
  // window too, and a card answered here stops its agent's "Needs you" at once, not at the hub's next push (#4186)
  const lookup = useTodoLookup();

  const [activeId, setActiveId] = useState<string | undefined>(selectedId);
  const [search, setSearch] = useState("");
  const [newOpen, setNewOpen] = useState(false);
  const [handoverOpen, setHandoverOpen] = useState(false);
  const [deleteConfirm, setDeleteConfirm] = useState(false);
  const [reportingConcern, setReportingConcern] = useState<Todo>();
  // Which to-do the hand-over and delete dialogs are for: a row's whose menu chose them (#4429), or for hand-over
  // none, the open one, which it follows. Each stays set after its dialog closes, so the dialog leaves with the to-do
  // it showed.
  const [handoverId, setHandoverId] = useState<string>();
  const [deleteId, setDeleteId] = useState<string>();
  // A row's menu (#4429), where it opens and whether the row's checkbox showed the to-do open; the day picker it opens
  const [rowMenu, setRowMenu] = useState<{ id: string; at: MenuAt; open: boolean } | null>(null);
  const [dueFor, setDueFor] = useState<string>();
  const [rowDirectionFor, setRowDirectionFor] = useState<string>();
  const [rowParentFor, setRowParentFor] = useState<string>();
  const [deleting, setDeleting] = useState(false);
  const [retrying, setRetrying] = useState(false);
  const [showDone, setShowDone] = useState(false);
  const [doneDirectionFilter, setDoneDirectionFilter] = useTodoPreference(`persona.todos.doneDirection:${repositoryManager}`, (value) => value);
  const [doneDirectionOpen, setDoneDirectionOpen] = useTodoPreference(`persona.todos.doneDirectionOpen:${repositoryManager}`, (value) => value === "1" ? "1" : "0");
  const [doneScrollSeq, setDoneScrollSeq] = useState(0);
  const doneFoldRef = useRef<HTMLDivElement>(null);
  const [showCancelled, setShowCancelled] = useState(false);
  const [showReleased, setShowReleased] = useState(false);
  // The calendar (#2029): the address says which mode and day; a click on its empty axis opens New To-Do due there.
  const calendarOn = view === "calendar";
  // Direct view switches draw immediately; the address then becomes authoritative again (including browser Back).
  const [boardOverride, setBoardOverride] = useState<boolean>();
  const boardOn = view === "board" || (!view && boardOverride === true);
  useEffect(() => setBoardOverride(undefined), [view]);
  const storedMode = pref(MODE_KEY);
  const calendarMode: CalendarMode = routeMode ?? (isCalendarMode(storedMode) ? storedMode : "week");
  const preferredDay = (todosV2 ? parseDayKey(pref(CALENDAR_DAY_KEY) ?? undefined) : undefined) ?? startOfDay(Date.now());
  const anchor = parseDayKey(date) ?? preferredDay;
  const listRoute = useCallback((id?: string, manager?: string): Route => ({
    name: "todos", ...(todosV2 && { view: "list" }), ...(id && { id, manager }),
  }), [todosV2]);
  const [calendarDone, setCalendarDone] = useState(() => pref(DONE_KEY) !== "0");
  const [newSlot, setNewSlot] = useState<CalendarSlot | undefined>();
  // /todos with no view: the one this browser was last on
  useEffect(() => {
    if (view || selectedId) return;
    const saved = pref(VIEW_KEY);
    if (saved === "calendar") navigate(calendarRoute(calendarMode, preferredDay), true);
    else if (saved === "board") {
      setBoardOverride(true);
      navigate(boardRoute(), true);
    } else if (todosV2) navigate(listRoute(), true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view, selectedId, todosV2]);
  // on the calendar a new to-do is due on the day shown
  const openNew = () => {
    setNewSlot(calendarOn ? { day: anchor } : undefined);
    setNewOpen(true);
  };
  const showView = (next: "list" | "calendar" | "board") => {
    setBoardOverride(next === "board");
    setPref(VIEW_KEY, next);
    const manager = todosV2 ? selectedManager : undefined;
    navigate(next === "calendar" ? calendarRoute(calendarMode, preferredDay, selectedId, manager) : next === "board" ? boardRoute(selectedId, manager) : listRoute(selectedId, manager));
  };

  // Sync selectedId from URL; on Board, browser Back also closes the wide detail beside it.
  useEffect(() => {
    if (selectedId) setActiveId(selectedId);
    else if (boardOn) setActiveId(undefined);
  }, [selectedId, boardOn]);
  // A link to a to-do the list doesn't have (deleted, or an old link): said once, and the address loses it, so another
  // to-do is not shown under it (web usability audit item 42). Not while the list can't tell: the current assistant
  // offline (the merged list leaves its to-dos out) or a hub without to-dos (an empty list); the link is kept for later.
  const linkGone = todosLoaded && !todosError && todosSupported && !offline && Boolean(selectedId) && !todos.some((td) => td.id === selectedId);
  useEffect(() => {
    if (!linkGone) return;
    toast(t("not-found.todo_gone"));
    navigate(boardOn ? boardRoute() : calendarOn ? calendarRoute(calendarMode, anchor) : listRoute(), true);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per link that is gone
  }, [linkGone]);

  // a minute's tick moves to-dos across the 24 h and 48 h lines (and today's end) while nothing else changes: the
  // badge's clock, so the sections and the badge's marks move together
  const tick = useTodoMinute();
  const [restored, restoreTodo] = useRestoredTodos();
  // whether a failed start was superseded by finished work (#3713) is decided on every to-do: a search or a filter that
  // leaves the finished one out must not put it back in Needs you
  const superseded = useMemo(() => serverBoard ? new Set<string>() : supersededFailedStarts(todos), [serverBoard, todos]);
  const foldChildren = todosV2 && assistant?.todos_v2_fold_children !== false;
  const todosById = useMemo(() => new Map(todos.map((td) => [td.id, td])), [todos]);
  const olderClosed = useStore((s) => s.olderClosedTodos);
  const olderClosedIds = useMemo(() => new Set(olderClosed.map((td) => td.id)), [olderClosed]);
  const { windowTodos, historyTodos } = useMemo(() => {
    if (!serverBoard || !olderClosedIds.size) return { windowTodos: todos, historyTodos: [] };
    const windowTodos: Todo[] = [];
    const historyTodos: Todo[] = [];
    for (const td of todos) (olderClosedIds.has(td.id) ? historyTodos : windowTodos).push(td);
    return { windowTodos, historyTodos };
  }, [serverBoard, todos, olderClosedIds]);
  // Each to-do's own status section (docs/assistant/todo-status-sop.md), whatever the list is grouped by: its checkbox
  // and its page read a failed start waiting on the owner as open (audit item 13).
  const sectionOf = useMemo(() => {
    if (serverBoard) return boardSectionMap(serverBoard, todosById, historyTodos);
    return new Map(todos.map((td) => [td.id, triage(td, lookup, Date.now(), restored.get(td.id) ?? 0, superseded.has(td.id)).section]));
  }, [serverBoard, todosById, historyTodos, todos, lookup, restored, superseded, tick]);
  const projectedNeeds = useMemo(() => serverBoard ? boardAttention(serverBoard, todosById) : undefined, [serverBoard, todosById]);
  const needs = projectedNeeds ?? legacyNeeds;
  // open todos under the knowledge-base project they are in (#2581), else the one their agents work in (#2526)
  const kbProjects = useTodoProjects();
  const projectName = useMemo(() => projectNames(kbProjects), [kbProjects]);
  // Direction metadata shared by the direction grouping, batch reorganize, and todos_v2 slim row meta (#14830).
  const directionTree = useDirectionTree();
  const leaderTitles = useStore((s) => s.assistant?.conversations);
  const directionMenu = useMenu();
  const cachedDirectionNames = useCachedDirectionNames();
  const reorganizeDirections = useMemo(
    () => (todosV2 ? reorganizeDirectionOptions(directionTree, leaderTitles, assistant?.leaders) : []),
    [todosV2, directionTree, leaderTitles, assistant?.leaders],
  );
  const directionLabel = useCallback(
    (id: string) =>
      reorganizeDirections.find((d) => d.id === id)?.label ||
      cachedDirectionNames.get(id) ||
      leaderTitles?.find((c) => c.session_id === id)?.title ||
      undefined,
    [reorganizeDirections, cachedDirectionNames, leaderTitles],
  );
  const knownDirectionIds = useMemo(() => {
    if (!todosV2) return new Set<string>();
    const ids = new Set<string>();
    for (const d of reorganizeDirections) {
      const id = d.id.trim();
      if (id) ids.add(id);
    }
    for (const g of serverBoard?.direction_groups ?? []) {
      const id = g.direction_id?.trim();
      if (id) ids.add(id);
    }
    return ids;
  }, [todosV2, reorganizeDirections, serverBoard]);
  const resolveDirection = useMemo(
    () =>
      todosV2
        ? createEffectiveDirectionResolver({
            todosById,
            board: serverBoard,
            knownDirectionIds,
            directionLabel,
          })
        : undefined,
    [todosV2, todosById, serverBoard, knownDirectionIds, directionLabel],
  );
  // A sessions push builds a new lookup: what it leaves in the same order stays the same list (and the same groups,
  // the same row views below), so the rows and sections it did not touch skip their render.
  const views = useSteady(
    useMemo(
      () => todoRowViews(todos, lookup, interactions, sectionOf, needs, todosV2 ? projectName : undefined, resolveDirection),
      [todos, lookup, interactions, sectionOf, needs, todosV2, projectName, resolveDirection],
    ),
    steadyViews,
  );

  // The filter by due date and the order inside each section (#3740): this browser's, in both groupings
  const [listFilter, setListFilter] = useState<TodoListFilter>(() => {
    const v = pref(FILTER_KEY);
    return isTodoListFilter(v) ? v : "all";
  });
  const [listSort, setListSort] = useState<TodoListSort>(() => {
    const v = pref(SORT_KEY);
    return isTodoListSort(v) ? v : "recent";
  });
  // Lightweight All / To-dos / Tasks filter gated behind todos_v2 (#14642); turning todos_v2 off reverts immediately.
  const [kindFilter, setKindFilter] = useTodoPreference<TodoKindFilter>("persona.todos.kindFilter", (value) => isTodoKindFilter(value) ? value : "all");
  const effectiveKindFilter: TodoKindFilter = todosV2 ? kindFilter : "all";
  // Shared blockers summary strip gated behind todos_v2 (#14728, #17938, #18345).
  const rawSharedBlockers = useStore((s) => s.sharedBlockers);
  const visibleTodoIds = useMemo(() => new Set(todos.map((td) => td.id)), [todos]);
  const needsYouIdSet = useMemo(() => new Set(needs.keys()), [needs]);
  const sharedBlockers = useMemo(
    () => (todosV2 ? parseSharedBlockers(rawSharedBlockers, visibleTodoIds, todosById, needsYouIdSet) : []),
    [todosV2, rawSharedBlockers, visibleTodoIds, todosById, needsYouIdSet],
  );
  const closedCursors = useStore((s) => s.closedCursors);
  const closedLoading = useStore((s) => s.closedLoading);
  const closedError = useStore((s) => s.closedError);
  const hasOlderClosed = useMemo(
    () => Object.entries(closedCursors).some(([manager, cursor]) => cursor.has_more && sameManager(manager, repositoryManager)),
    [closedCursors, repositoryManager],
  );
  const closedHistory = useMemo<ClosedHistory>(() => ({
    hasMore: hasOlderClosed,
    loading: closedLoading,
    error: closedError,
    onLoad: () => { void loadOlderClosed(repositoryManager); },
  }), [hasOlderClosed, closedLoading, closedError, repositoryManager]);
  const [selectedBlockerKey, setSelectedBlockerKey] = useTodoPreference(`persona.todos.sharedBlocker:${repositoryManager}`, (value) => value);
  const activeBlocker = useMemo(
    () => (todosV2 ? findSelectedBlocker(selectedBlockerKey, sharedBlockers) : undefined),
    [todosV2, selectedBlockerKey, sharedBlockers],
  );
  // Batch reorganize mode strictly gated behind todos_v2 (#14758); turning todos_v2 off or leaving list mode resets immediately.
  const [reorganizeMode, setReorganizeMode] = useState(false);
  const [reorganizeSelected, setReorganizeSelected] = useState<ReadonlySet<string>>(() => new Set());
  const [reorganizeSubmitting, setReorganizeSubmitting] = useState(false);
  const [reorganizeError, setReorganizeError] = useState<string | null>(null);
  const [reorganizeFeedback, setReorganizeFeedback] = useState<string | null>(null);
  // Decision Queue modal strictly gated behind todos_v2 (#15757).
  const [decisionQueueOpen, setDecisionQueueOpen] = useState(false);
  // Same-repo merge-train queue positions strictly gated behind todos_v2 (#16433); fires zero requests when off.
  const [mergeTrain, setMergeTrain] = useState<{ manager: string; owner: string; badges: Record<string, MergeTrainTodoBadge> }>();
  const mergeTrainFetchKey = useMemo(
    () => todosV2 ? mergeTrainKey(todos, repositoryManager) : "",
    [todosV2, repositoryManager, todos],
  );
  const mergeTrainByTodo = mergeTrainFetchKey && mergeTrain?.manager === repositoryManager && mergeTrain.owner === owner
    ? mergeTrain.badges : undefined;
  useEffect(() => {
    if (!mergeTrainFetchKey) {
      setMergeTrain(undefined);
      return;
    }
    const ac = new AbortController();
    void fetchTodoMergeTrain(ac.signal)
      .then((res) => {
        if (!ac.signal.aborted) setMergeTrain({ manager: repositoryManager, owner, badges: res.by_todo });
      })
      .catch(() => {}); // Keep the last queue positions if a follow-up read fails.
    return () => ac.abort();
  }, [mergeTrainFetchKey, owner, repositoryManager]);

  const exitReorganizeMode = useCallback(() => {
    setReorganizeMode(false);
    setReorganizeSelected(new Set());
    setReorganizeError(null);
    setReorganizeFeedback(null);
  }, []);

  const toggleReorganizeMode = useCallback(() => {
    setReorganizeMode((on) => {
      if (on) {
        setReorganizeSelected(new Set());
        setReorganizeError(null);
        setReorganizeFeedback(null);
        return false;
      }
      setReorganizeError(null);
      setReorganizeFeedback(null);
      return true;
    });
  }, []);

  const toggleReorganizeSelect = useCallback((id: string) => {
    setReorganizeSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
    setReorganizeError(null);
  }, []);

  const clearReorganizeSelection = useCallback(() => {
    setReorganizeSelected(new Set());
    setReorganizeError(null);
  }, []);

  // Prune deleted to-dos from selection.
  useEffect(() => {
    if (reorganizeSelected.size === 0) return;
    let changed = false;
    const next = new Set<string>();
    for (const id of reorganizeSelected) {
      if (visibleTodoIds.has(id)) next.add(id);
      else changed = true;
    }
    if (changed) setReorganizeSelected(next);
  }, [reorganizeSelected, visibleTodoIds]);

  const applyReorganize = useCallback(async (req: TodoReorganizeRequest): Promise<boolean> => {
    setReorganizeSubmitting(true);
    setReorganizeError(null);
    setReorganizeFeedback(null);
    try {
      const res = await reorganizeTodos(req);
      await refreshTodos();
      if (req.direction_id !== undefined) {
        void refreshDirectionTree().catch(() => {});
      }
      setReorganizeSelected(new Set());
      const updatedCount = res.updated?.length ?? req.ids.length;
      const transferredCount = res.transferred_ids?.length ?? 0;
      setReorganizeFeedback(
        transferredCount > 0
          ? t("todos.reorganize_success_transferred", { count: updatedCount, transferred: transferredCount })
          : t("todos.reorganize_success", { count: updatedCount }),
      );
      return true;
    } catch (e) {
      setReorganizeError(errorText(e));
      return false;
    } finally {
      setReorganizeSubmitting(false);
    }
  }, []);

  // Single-item direction change from TodoDetail under todos_v2 (#15653).
  const applyDetailReorganize = useCallback(async (req: TodoReorganizeRequest): Promise<void> => {
    const res = await reorganizeTodos(req);
    await refreshTodos();
    if (req.direction_id !== undefined) {
      void refreshDirectionTree().catch(() => {});
    }
    const updatedCount = res.updated?.length ?? req.ids.length;
    const transferredCount = res.transferred_ids?.length ?? 0;
    toast(
      transferredCount > 0
        ? t("todos.reorganize_success_transferred", { count: updatedCount, transferred: transferredCount })
        : t("todos.reorganize_success", { count: updatedCount }),
      "ok",
    );
  }, []);

  const chooseFilter = (f: TodoListFilter) => {
    setPref(FILTER_KEY, f);
    setListFilter(f);
  };
  const chooseSort = (s: TodoListSort) => {
    setPref(SORT_KEY, s);
    setListSort(s);
  };
  const inFilter = (td: Todo) =>
    matchesListFilter(td, listFilter, tick) &&
    matchesKindFilter(td, effectiveKindFilter) &&
    matchesSharedBlocker(td, activeBlocker);
  // Filter by search query (including PR numbers, direction/project names, repo names/aliases, and blocker/wait targets)
  const matchesSearch = (td: Todo) => {
    const q = search.trim().toLowerCase();
    if (!q) return true;
    if (
      td.title.toLowerCase().includes(q) ||
      (td.notes ?? "").toLowerCase().includes(q) ||
      (responsibleOf(td)?.name.toLowerCase().includes(q) ?? false)
    ) {
      return true;
    }
    const qPrDigits = /^#?(\d+)$/.exec(q)?.[1];
    const matchText = (value?: string | null) => {
      if (!value) return false;
      const lower = value.toLowerCase();
      if (lower.includes(q)) return true;
      if (qPrDigits) {
        return new RegExp(`(?:#|!|\\/(?:pull|merge_requests)\\/)${qPrDigits}\\b`, "i").test(lower);
      }
      return false;
    };
    if (
      matchText(td.pr_url) ||
      matchText(td.pr_status?.url) ||
      matchText(td.pr_status?.title) ||
      matchText(td.repo_gate?.blocking_pr) ||
      matchText(td.repo_gate?.blocking_repo) ||
      matchText(td.effective_direction_name) ||
      matchText(td.direction_id ? directionLabel(td.direction_id) : undefined) ||
      matchText(resolveDirection?.(td)?.label) ||
      matchText(td.project) ||
      matchText(td.project ? projectName(td.project) : undefined) ||
      matchText(td.wait?.waiting_on) ||
      matchText(td.wait?.reason) ||
      matchText(td.wait?.handoff_todo_id ? todosById.get(td.wait.handoff_todo_id)?.title : undefined)
    ) {
      return true;
    }
    if (td.other_prs?.some((pr) => matchText(pr.url) || matchText(pr.title))) return true;
    if (
      td.active_blockers?.some(
        (b) =>
          matchText(b.target_title) ||
          matchText(b.target_ref) ||
          matchText(todosById.get(b.target_ref)?.title),
      )
    ) {
      return true;
    }
    if (td.prerequisite_blockers?.some((id) => matchText(id) || matchText(todosById.get(id)?.title))) {
      return true;
    }
    if (td.spaces?.some((sp) => matchText(sp.space) || matchText(sp.machine_id))) return true;
    const repos = (td as Todo & { repositories?: readonly { repo_id?: string; directory_alias?: string; name?: string; full_name?: string; source_snapshot?: { identity?: { full_name?: string; name?: string; owner?: string; canonical_url?: string } } }[] }).repositories;
    if (
      Array.isArray(repos) &&
      repos.some(
        (r) =>
          matchText(r.repo_id) ||
          matchText(r.directory_alias) ||
          matchText(r.name) ||
          matchText(r.full_name) ||
          matchText(r.source_snapshot?.identity?.full_name) ||
          matchText(r.source_snapshot?.identity?.name) ||
          matchText(r.source_snapshot?.identity?.owner) ||
          matchText(r.source_snapshot?.identity?.canonical_url),
      )
    ) {
      return true;
    }
    return false;
  };
  // a search and the filter narrow the to-dos first; the sections (or the folders) place what is left
  const filterTodo = (t: Todo) => matchesSearch(t) && inFilter(t);

  // Hub to-do view projection (#14583, docs/web/web.md "Developing Persona"): preferred by default when the hub lists
  // `todo_view` (with `persona.todos.viewDraw=0` as browser rollback); a row without a readable view keeps today's place.
  const features = useStore((s) => s.features);
  const fromView = useMemo(() => viewDrawOn(features), [features]);
  const hasSearch = search.trim() !== "";
  const hasNonSearchFilter = listFilter !== "all" || effectiveKindFilter !== "all" || Boolean(activeBlocker);
  const hasAnyFilter = hasSearch || hasNonSearchFilter;
  // Under todos_v2 === true with server `board` (#15800), thinly consume `board.status_groups` & `board.counts`
  // directly without re-running client triage, wait-group ordering, or goal-folding heuristics.
  const boardStatus = useMemo(
    () => (serverBoard ? consumeBoardStatusGroups(windowTodos, serverBoard, hasAnyFilter ? filterTodo : undefined, historyTodos, sectionOf) : undefined),
    [serverBoard, windowTodos, historyTodos, sectionOf, hasAnyFilter, search, listFilter, effectiveKindFilter, activeBlocker, tick],
  );
  const triaged = useMemo(
    () => {
      if (boardStatus) return boardStatus.goalFold.triaged;
      const r = orderWaitGroups(triageTodos(todos.filter(filterTodo), lookup, Date.now(), restored, { superseded }), Date.now());
      return fromView ? drawnFromView(r, Date.now(), restored) : r;
    },
    [boardStatus, todos, lookup, restored, search, listFilter, effectiveKindFilter, activeBlocker, superseded, tick, fromView],
  );
  // Under todos_v2 (#14661), fold non-urgent `part_of` child tasks under their top-level parent goal while surfacing
  // `needs_you` / active-ask child blockers in `waiting`; when server `board` is present, reuse its folding directly.
  const goalFold = useMemo(
    () => (boardStatus ? boardStatus.goalFold : foldChildren ? foldGoalTasks(triaged) : undefined),
    [boardStatus, foldChildren, triaged],
  );
  const displayTriaged = goalFold ? goalFold.triaged : triaged;
  const statusSectionOrder = boardStatus ? boardStatus.sectionOrder : TRIAGE_SECTIONS;
  // The legacy header follows the filter but ignores search. The v2 attention total is for the whole board.
  const triageAll = useMemo(
    () => {
      if (serverBoard || !hasSearch) return triaged;
      const r = orderWaitGroups(triageTodos(todos.filter(inFilter), lookup, Date.now(), restored, { superseded }), Date.now());
      return fromView ? drawnFromView(r, Date.now(), restored) : r;
    },
    [serverBoard, todos, lookup, restored, hasSearch, listFilter, effectiveKindFilter, activeBlocker, superseded, triaged, tick, fromView],
  );
  const headerNeedsYouCount = serverBoard?.counts.needs_you ?? sectionSize(triageAll, "waiting");
  // Where the status sections place each to-do the search and the filter leave: its row's section (a merged row takes
  // its most urgent member's), and whether it counts as open (countsAsOpen, the header's Not done, its own reading).
  // Folders and directions share this placement and one number for it; cancelled stays out of both open and Done (#5732).
  const placed = useMemo(() => {
    const row = new Map<string, TriageSection>();
    const open = new Set<string>();
    if (boardStatus) {
      for (const sec of statusSectionOrder) {
        for (const g of boardStatus.goalFold.triaged.sections[sec]) {
          for (const m of g.members) {
            row.set(m.id, sec);
            if (isBoardOpen(sec)) open.add(m.id);
          }
        }
      }
      for (const summary of boardStatus.goalFold.goals.values()) {
        for (const child of summary.children) {
          if (!row.has(child.todo.id)) row.set(child.todo.id, child.section);
          if (isBoardOpen(child.section)) open.add(child.todo.id);
        }
      }
      return { row, open };
    }
    for (const sec of TRIAGE_SECTIONS)
      for (const g of triaged.sections[sec])
        for (const m of g.members) {
          row.set(m.id, sec);
          if ((fromView ? openAsDrawn : countsAsOpen)(m, g.triage.get(m.id)!)) open.add(m.id);
        }
    return { row, open };
  }, [boardStatus, statusSectionOrder, triaged, fromView]);

  // The progress board always shows the open projection, independently of the List's filters.
  const boardProjection = useMemo(() => {
    if (!boardOn) return undefined;
    if (serverBoard) {
      const open = [...sectionOf].flatMap(([id, section]) => {
        const todo = todosById.get(id);
        return todo && isBoardOpen(section) ? [todo] : [];
      });
      return { todos: open };
    }
    const triaged = orderWaitGroups(triageTodos(todos, lookup, Date.now(), restored, { superseded }), Date.now());
    const result = fromView ? drawnFromView(triaged, Date.now()) : triaged;
    const triages = new Map<string, Triage>();
    const open = new Set<string>();
    for (const sec of TRIAGE_SECTIONS) {
      for (const group of result.sections[sec]) {
        for (const member of group.members) {
          const placement = group.triage.get(member.id)!;
          triages.set(member.id, placement);
          if ((fromView ? openAsDrawn : countsAsOpen)(member, placement)) open.add(member.id);
        }
      }
    }
    return { todos: sortTodos(todos.filter((todo) => open.has(todo.id)), lookup), triages };
  }, [boardOn, serverBoard, sectionOf, todosById, todos, lookup, restored, superseded, tick, fromView]);

  const filteredUncompleted = useSteady(
    useMemo(() => sortTodos(todos.filter((td) => {
      const sec = placed.row.get(td.id);
      return placed.row.has(td.id) && sec !== "done" && sec !== "cancelled";
    }), lookup), [todos, placed, lookup]),
    sameList,
  );
  const filteredCompleted = useSteady(
    useMemo(() => sortTodos(todos.filter((td) => placed.row.get(td.id) === "done"), lookup), [todos, placed, lookup]),
    sameList,
  );
  const filteredCancelled = useSteady(
    useMemo(() => sortTodos(todos.filter((td) => placed.row.get(td.id) === "cancelled"), lookup), [todos, placed, lookup]),
    sameList,
  );
  const cancelledCount = boardStatus?.goalFold.triaged.cancelled ?? filteredCancelled.length;
  const projectGroups = useSteady(
    // a folder holding a to-do in Needs you says so, a failed start waiting on the owner too (audit item 13)
    useMemo(() => {
      const grouped = groupTodosByProject(filteredUncompleted, lookup, Date.now(), projectName, (td) => sectionOf.get(td.id) === "waiting");
      if (!todosV2 || listSort === "recent") return grouped;
      return grouped.map((g) => ({ ...g, todos: sortTodosForList(g.todos, listSort) }));
    }, [filteredUncompleted, lookup, projectName, sectionOf, todosV2, listSort]),
    steadyGroups,
  );
  // each section gets only its own rows' views, so one row's change re-renders that row's section alone
  const sectionViews = useSteady(
    useMemo((): ReadonlyMap<string, TodoRowView[]> => new Map(projectGroups.map((g) => [g.key, g.todos.map((td) => views.get(td.id)!)])), [projectGroups, views]),
    steadyLists,
  );

  // The list by status sections (#3156, docs/assistant/todo-status-sop.md), or by folder as before
  const [chosenGrouping, setGrouping] = useState<TodoGrouping>(() => todoGrouping(pref(GROUPING_KEY)));
  // "Pinned" (#4352): the hub's direction tree, offered while there is a leader; else the list goes by status and the
  // choice is kept for when there is one. Before the first read lands (undefined) a saved 常驻 choice stays and the list
  // shows its loading state, as the sidebar's Agents block does, rather than flashing the status grouping.
  const hasTreeDirections = groupsByDirection(directionTree);
  const hasBoardDirections = Boolean(serverBoard && serverBoard.direction_groups.length > 0);
  const byDirection = hasTreeDirections || hasBoardDirections;
  const directionPending = chosenGrouping === "direction" && directionTree === undefined && !hasBoardDirections;
  // "By request" is offered while some request is in pieces; else the list goes by status and the choice is kept, as
  // for Pinned. Until the to-dos are read a saved choice stays.
  const byRequest = useMemo(() => hasRequestPieces(todos), [todos]);
  const requestGone = chosenGrouping === "request" && todosLoaded && !byRequest;
  const grouping: TodoGrouping = (chosenGrouping === "direction" && !byDirection && !directionPending) || requestGone ? "status" : chosenGrouping;
  const byStatus = grouping === "status";
  // "By request": the requests graph takes the page's width, and the detail opens beside it only once a piece is picked
  const requestMode = grouping === "request";
  const [renderedReorganizeIds, setRenderedReorganizeIds] = useState<string[]>([]);
  const mountedReorganizeCounts = useRef(new Map<string, number>());
  const reorganizeRegistry = useMemo<ReorganizeVisibilityRegistry | null>(() => {
    if (!reorganizeMode) return null;
    const sync = () => {
      const next = [...mountedReorganizeCounts.current.keys()];
      setRenderedReorganizeIds((prev) =>
        prev.length === next.length && prev.every((id, i) => id === next[i]) ? prev : next,
      );
    };
    return {
      register: (id: string) => {
        const counts = mountedReorganizeCounts.current;
        counts.set(id, (counts.get(id) ?? 0) + 1);
        sync();
        return () => {
          const n = (counts.get(id) ?? 0) - 1;
          if (n <= 0) counts.delete(id);
          else counts.set(id, n);
          sync();
        };
      },
      currentIds: () => [...mountedReorganizeCounts.current.keys()],
    };
  }, [reorganizeMode]);
  useEffect(() => {
    if (!reorganizeMode) {
      mountedReorganizeCounts.current.clear();
      setRenderedReorganizeIds((prev) => (prev.length === 0 ? prev : []));
    }
  }, [reorganizeMode]);
  const visibleReorganizeIds = reorganizeMode ? renderedReorganizeIds : [];
  const selectAllReorganize = useCallback(() => {
    const ids = reorganizeRegistry ? reorganizeRegistry.currentIds() : [];
    setReorganizeSelected(new Set(ids));
    setReorganizeError(null);
  }, [reorganizeRegistry]);

  // Immediately exit organize mode and clear selection if todos_v2 turns off or user leaves list view.
  useEffect(() => {
    if (reorganizeMode && (!todosV2 || calendarOn || requestMode)) {
      exitReorganizeMode();
    }
  }, [reorganizeMode, todosV2, calendarOn, requestMode, exitReorganizeMode]);

  const decisionQueueItems = useMemo(() => {
    if (!todosV2) return [];
    const pending = projectedNeeds
      ? [...projectedNeeds.keys()].map((id) => todosById.get(id)!)
      : triageAll.sections.waiting.flatMap((g) => g.members);
    return decisionQueueCandidates(pending);
  }, [todosV2, projectedNeeds, todosById, triageAll.sections.waiting]);
  useEffect(() => {
    if (decisionQueueOpen && (!todosV2 || boardOn || calendarOn || requestMode)) {
      setDecisionQueueOpen(false);
    }
  }, [decisionQueueOpen, todosV2, boardOn, calendarOn, requestMode]);

  const reorganizeProps = useMemo(
    () =>
      todosV2 && !calendarOn && !requestMode && reorganizeMode
        ? { selectedIds: reorganizeSelected, onToggle: toggleReorganizeSelect }
        : undefined,
    [todosV2, calendarOn, requestMode, reorganizeMode, reorganizeSelected, toggleReorganizeSelect],
  );
  // The tree lists only open to-dos (server/internal/assistant/direction_tree.go, the same countsAsOpen rule), so a
  // direction holds the open ones it lists: one ticked here leaves at once, not when the tree's push comes.
  // Under todos_v2 (#15653), explicit `todo.direction_id` takes precedence over runtime supervision membership so
  // reorganizing updates the direction grouping immediately without interrupting running Agents.
  const directionSections = useMemo(() => {
    if (grouping !== "direction" || !byDirection) return [];
    let sections: ReturnType<typeof consumeBoardDirectionGroups>;
    if (serverBoard) {
      sections = consumeBoardDirectionGroups({
        todos: windowTodos,
        board: serverBoard,
        matchesFilter: hasAnyFilter ? filterTodo : undefined,
        resolveFallbackName: directionLabel,
        ungroupedLabel: t("todos.direction_uncategorized"),
      });
    } else {
      if (!hasTreeDirections) return [];
      const openTodos = filteredUncompleted.filter((td) => placed.open.has(td.id));
      sections = resolveDirectionSections({
        tree: directionTree,
        openTodos,
        todosV2,
        resolveDirectionName: (d) =>
          todosV2 && d.secretary
            ? t("todos.direction_uncategorized")
            : directionTitle(d, leaderTitles?.find((c) => c.session_id === d.id)?.title),
        resolveFallbackName: directionLabel,
      });
    }
    if (!todosV2 || listSort === "recent") return sections;
    return sections.map((sec) => ({ ...sec, todos: sortTodosForList(sec.todos, listSort) }));
  }, [grouping, byDirection, serverBoard, windowTodos, hasAnyFilter, search, listFilter, effectiveKindFilter, activeBlocker, tick, hasTreeDirections, directionTree, filteredUncompleted, placed, todosV2, leaderTitles, directionLabel, listSort]);
  // Group completed to-dos by effective direction under todos_v2 By-direction view (#17181).
  const completedDirectionBuckets = useMemo((): CompletedDirectionBucket[] => {
    if (!todosV2 || grouping !== "direction") return [];
    const buckets = new Map<string, CompletedDirectionBucket>();
    const serverCounts = new Map<string, number>();
    // The board counts the full history. A local search or filter can only count its loaded matches.
    for (const group of hasAnyFilter ? [] : serverBoard?.direction_groups ?? []) {
      const id = group.direction_id || DONE_UNCATEGORIZED_ID;
      const uncategorized = id === DONE_UNCATEGORIZED_ID;
      const nextCount = (serverCounts.get(id) ?? 0) + group.counts.done;
      serverCounts.set(id, nextCount);
      if (nextCount === 0) continue;
      const existing = buckets.get(id);
      if (existing) {
        existing.count = nextCount;
      } else {
        const label = uncategorized ? t("todos.direction_uncategorized") : group.label?.trim() || directionLabel(id) || id;
        buckets.set(id, { id, label, uncategorized, count: nextCount, todos: [] });
      }
    }
    for (const td of filteredCompleted) {
      const dir = resolveDirection?.(td);
      const id = dir?.id || DONE_UNCATEGORIZED_ID;
      const uncategorized = id === DONE_UNCATEGORIZED_ID;
      let bucket = buckets.get(id);
      if (!bucket) {
        bucket = {
          id,
          label: uncategorized ? t("todos.direction_uncategorized") : dir!.label,
          uncategorized,
          todos: [],
          count: 0,
        };
        buckets.set(id, bucket);
      }
      bucket.todos.push(td);
      bucket.count = Math.max(serverCounts.get(id) ?? 0, bucket.todos.length);
    }
    const activeOrder = new Map<string, number>();
    directionSections.forEach((sec, idx) => {
      if (!sec.d.secretary && !activeOrder.has(sec.d.id)) {
        activeOrder.set(sec.d.id, idx);
      }
    });
    return [...buckets.values()].sort((a, b) => {
      if (a.uncategorized !== b.uncategorized) return a.uncategorized ? 1 : -1;
      const rankA = activeOrder.get(a.id);
      const rankB = activeOrder.get(b.id);
      if (rankA !== undefined && rankB !== undefined) return rankA - rankB;
      if (rankA !== undefined) return -1;
      if (rankB !== undefined) return 1;
      return a.label.localeCompare(b.label);
    });
  }, [todosV2, grouping, filteredCompleted, resolveDirection, directionSections, hasAnyFilter, serverBoard, directionLabel]);

  const completedCountByDirection = useMemo(() => {
    const counts = new Map<string, number>();
    for (const bucket of completedDirectionBuckets) {
      counts.set(bucket.id, bucket.count);
    }
    return counts;
  }, [completedDirectionBuckets]);
  const completedCount = todosV2 && grouping === "direction"
    ? completedDirectionBuckets.reduce((total, bucket) => total + bucket.count, 0)
    : boardStatus?.goalFold.triaged.finished ?? filteredCompleted.length;
  const hasCompleted = completedCount > 0 || filteredCompleted.length > 0;

  const activeDoneDirection = useMemo(
    () =>
      todosV2 &&
      grouping === "direction" &&
      doneDirectionFilter !== null &&
      completedDirectionBuckets.some((b) => b.id === doneDirectionFilter)
        ? doneDirectionFilter
        : null,
    [todosV2, grouping, doneDirectionFilter, completedDirectionBuckets],
  );

  const directionDoneFold = todosV2 && grouping === "direction";
  const selectedInCompleted = Boolean(selectedId && filteredCompleted.some((td) => td.id === selectedId));
  const selectedInCancelled = Boolean(selectedId && filteredCancelled.some((td) => td.id === selectedId));
  const storedDoneOpen = directionDoneFold ? doneDirectionOpen === "1" : showDone;
  const doneOpen = storedDoneOpen || (hasSearch && filteredCompleted.length > 0) || selectedInCompleted;
  const cancelledOpen = showCancelled || (hasSearch && filteredCancelled.length > 0) || selectedInCancelled;
  const reviewDirectionCompleted = useCallback((directionKey: string) => {
    setDoneDirectionFilter(directionKey);
    setDoneDirectionOpen("1");
    if (closedHistory.hasMore && !closedHistory.loading) closedHistory.onLoad();
    setDoneScrollSeq((n) => n + 1);
  }, [setDoneDirectionFilter, setDoneDirectionOpen, closedHistory]);
  useEffect(() => {
    if (!selectedInCompleted || activeDoneDirection === null || !selectedId) return;
    const selectedBucket = completedDirectionBuckets.find((b) => b.id === activeDoneDirection);
    if (selectedBucket && !selectedBucket.todos.some((td) => td.id === selectedId)) {
      setDoneDirectionFilter(null);
    }
  }, [selectedInCompleted, activeDoneDirection, selectedId, completedDirectionBuckets, setDoneDirectionFilter]);

  useEffect(() => {
    if (doneScrollSeq === 0) return;
    doneFoldRef.current?.scrollIntoView?.({ behavior: scrollBehavior(), block: "nearest" });
  }, [doneScrollSeq]);

  // open to-dos no 常驻 section lists: the hub nests a worker's to-do under its leader's Agent instead of listing it
  // (server/internal/assistant/direction_tree.go), so the page says how many and where to see them rather than hide them
  const directionUnlisted = useMemo(() => {
    if (grouping !== "direction" || !byDirection || serverBoard) return 0;
    const listed = new Set(directionSections.flatMap((g) => g.todos.map((td) => td.id)));
    return filteredUncompleted.filter((td) => placed.open.has(td.id) && !listed.has(td.id)).length;
  }, [grouping, byDirection, serverBoard, directionSections, filteredUncompleted, placed]);
  // What 常驻 shows below the directions besides Done: the to-dos outside Done that do not count as open (closed in the
  // last day, accepted, deployed, inactive), which the tree never lists, in their status sections, as Android does
  // (`DirectionTree.todoRows`), so a to-do ticked here moves to Just finished rather than out of the list.
  const directionRest = useMemo(() => {
    if (grouping !== "direction" || !byDirection) return [];
    if (serverBoard) {
      const shelved = sortTriageGroups(displayTriaged.sections.shelved, listSort);
      return shelved.length > 0 ? [{ sec: "shelved" as const, groups: shelved }] : [];
    }
    return TRIAGE_SECTIONS.filter((sec) => sec !== "done" && sec !== "cancelled")
      .map((sec) => ({
        sec,
        groups: sortTriageGroups(
          triaged.sections[sec].flatMap((g): TriageGroup[] => {
            const members = g.members.filter((m) => !placed.open.has(m.id));
            return members.length ? [{ ...g, lead: members[0], members }] : [];
          }),
          listSort,
        ),
      }))
      .filter((s) => s.groups.length > 0);
  }, [grouping, byDirection, serverBoard, displayTriaged, triaged, placed, listSort]);
  // what waits on the user that any active filter leaves out: the line over the list says how many (#3740, #18345)
  const hiddenWaitingCount = useMemo(
    () => {
      if (!hasNonSearchFilter) return 0;
      const searched = todos.filter(matchesSearch);
      const shown = (td: Todo) => inFilter(td);
      return projectedNeeds
        ? searched.filter((td) => projectedNeeds.has(td.id) && !shown(td)).length
        : hiddenWaiting(searched, shown, lookup, Date.now(), restored, superseded);
    },
    [todos, lookup, restored, search, listFilter, effectiveKindFilter, superseded, tick, projectedNeeds, activeBlocker, hasNonSearchFilter],
  );
  const activeFilterSummary = useMemo(
    () =>
      [
        effectiveKindFilter !== "all" ? kindFilterLabel(effectiveKindFilter) : "",
        listFilter !== "all" ? filterLabel(listFilter) : "",
        activeBlocker?.label ?? "",
      ]
        .filter(Boolean)
        .join(" · "),
    [effectiveKindFilter, listFilter, activeBlocker],
  );
  const clearAllFilters = useCallback(() => {
    chooseFilter("all");
    if (effectiveKindFilter !== "all") setKindFilter("all");
    if (selectedBlockerKey !== null) setSelectedBlockerKey(null);
  }, [effectiveKindFilter, selectedBlockerKey, setKindFilter, setSelectedBlockerKey]);
  const clearSearchAndFilters = useCallback(() => {
    setSearch("");
    clearAllFilters();
  }, [clearAllFilters]);
  const filterCounts = useMemo(() => listFilterCounts(todos.filter((td) => matchesSearch(td) && matchesKindFilter(td, effectiveKindFilter)), tick), [todos, search, effectiveKindFilter, tick]);
  const onRestore = useCallback(
    (id: string) => {
      restoreTodo(id);
      toast(t("todos.restored"), "ok");
    },
    [restoreTodo],
  );
  // Got it on a Just finished row (#5707, docs/assistant/todo-status-sop.md "Seen"): filed under Done at once, the hub
  // keeps the mark for every device, and the toast's Undo takes it off. Only while the hub keeps seen marks.
  const seenOn = useStore((s) => todoSeenOn(s.features));
  // Opening a Just finished to-do is seeing it too: it is filed under Done once the page leaves it (another to-do, the
  // list, another page), so its row does not move while it is read. Nothing is said: the user did not ask for it.
  const seenOnLeave = useRef<string | undefined>(undefined);
  // to-dos the user pressed Got it on here: their own choice (and its Undo) stands, leaving one marks nothing
  const decided = useRef(new Set<string>());
  // what the rows' callback reads when it runs, so it stays the same function and a push re-renders no row
  const seenInputs = useRef({ todos, lookup, restored, superseded });
  seenInputs.current = { todos, lookup, restored, superseded };
  const onSeen = useCallback(async (id: string) => {
    const failed = (error: unknown) => {
      if (owner === credentialOwner()) toast(t("todos.action_failed", { error: errorText(error) }), "error");
    };
    const { todos: list, lookup: look, restored: back, superseded: sup } = seenInputs.current;
    const td = list.find((x) => x.id === id);
    const after = td ? timeMs(td.view?.since) || triage(td, look, Date.now(), back.get(id) ?? 0, sup.has(id)).last : 0;
    decided.current.add(id);
    if (seenOnLeave.current === id) seenOnLeave.current = undefined;
    try {
      if (await setTodoSeen(id, true, after, td?.manager)) {
        toast(t(td?.view ? "todos.seen_acknowledged" : "todos.seen_moved"), "ok", {
          label: t("lib-agents.undo"), run: () => {
            if (owner === credentialOwner()) void setTodoSeen(id, false, 0, td?.manager).catch(failed);
          },
        });
      }
    } catch (error) {
      failed(error);
    }
  }, [owner]);
  const markDecidedUnseen = useCallback((id: string) => {
    decided.current.add(id);
    if (seenOnLeave.current === id) seenOnLeave.current = undefined;
  }, []);
  // Board is read-only: track a to-do opened while on Board so closing it (even via a URL change that drops
  // view=board before selectedId clears) never arms or fires the automatic seen-on-leave write.
  const boardOpenedId = useRef<string | undefined>(undefined);
  if (boardOn && selectedId !== undefined) {
    boardOpenedId.current = selectedId;
    if (seenOnLeave.current === selectedId) seenOnLeave.current = undefined;
  } else if (!boardOn && selectedId !== boardOpenedId.current) {
    boardOpenedId.current = undefined;
  }
  const openedFromBoard = boardOn || (selectedId !== undefined && boardOpenedId.current === selectedId);
  const openedJustDone = seenOn && !openedFromBoard && selectedId !== undefined &&
    sectionOf.get(selectedId) === "just_done" && !todosById.get(selectedId)?.view?.seen;
  useEffect(() => {
    if (openedJustDone && !decided.current.has(selectedId!)) seenOnLeave.current = selectedId;
  }, [openedJustDone, selectedId]);
  useEffect(() => {
    const id = selectedId;
    return () => {
      if (id === undefined || seenOnLeave.current !== id || boardOpenedId.current === id) return;
      seenOnLeave.current = undefined;
      void setTodoSeen(id, true).catch(() => {}); // it stays in Just finished, as if never opened
    };
  }, [selectedId]);

  // List and detail side by side (md and up, Tailwind's max-md: below it they take turns, as on a phone)
  const split = !useMedia(ONE_PANE);
  // Active selected todo
  const activeTodo = useMemo(() => {
    // taking turns, the open to-do is the address's: one left by Back stays closed, and a link opens its own at once
    const id = split ? activeId : selectedId;
    if (id) {
      const found = todos.find((t) => t.id === id);
      if (found) return found;
    }
    // taking turns, nothing is open until a row is: no first row stands in, marked current with its detail loading unseen
    if (requestMode || boardOn || !split) return undefined;
    if (byStatus) {
      // the first row of an open section; none rather than one that would unfold a folded section (Shelved, Done)
      for (const sec of statusSectionOrder) if (!(todosV2 ? sectionStartsFoldedV2(sec) : sectionStartsFolded(sec, displayTriaged.sections[sec], tick)) && displayTriaged.sections[sec].length) return displayTriaged.sections[sec][0].lead;
      return undefined;
    }
    // by 常驻: the first row shown (a direction's, else an unfolded status section's below them), else history
    if (grouping === "direction") return directionSections[0]?.todos[0] ?? directionRest.find((s) => !FOLDED_SECTIONS.has(s.sec))?.groups[0].lead ?? filteredCompleted[0] ?? filteredCancelled[0];
    return filteredUncompleted[0] ?? filteredCompleted[0] ?? filteredCancelled[0];
  }, [activeId, selectedId, todos, filteredUncompleted, filteredCompleted, filteredCancelled, byStatus, requestMode, boardOn, split, statusSectionOrder, todosV2, displayTriaged, grouping, directionSections, directionRest, tick]);

  // The to-do open beside the calendar: the address's, while it is there.
  const selectedTodo = calendarOn && selectedId ? todos.find((td) => td.id === selectedId) : undefined;
  const calendarTodos = useMemo(
    () => (todosV2 ? todos.filter((td) => matchesKindFilter(td, effectiveKindFilter) && matchesSearch(td)) : todos),
    [todosV2, todos, effectiveKindFilter, search, todosById, directionLabel, resolveDirection, projectName],
  );
  const calendarPaneRef = useRef<HTMLDivElement>(null);
  const calendarDetailRef = useRef<HTMLDivElement>(null);
  const pushedCalendarId = useRef<string | undefined>(undefined);
  const calendarReturnId = useRef<string | undefined>(undefined);
  const openFromCalendar = useCallback(
    (id: string) => {
      pushedCalendarId.current = id;
      calendarReturnId.current = id;
      navigate(calendarRoute(calendarMode, anchor, id, todosV2 ? selectedManager : undefined));
    },
    [calendarMode, anchor, todosV2, selectedManager],
  );
  const backToCalendar = useCallback(() => {
    if (selectedId && pushedCalendarId.current === selectedId) {
      pushedCalendarId.current = undefined;
      history.back();
    } else {
      navigate(calendarRoute(calendarMode, anchor, undefined, todosV2 ? selectedManager : undefined), true);
    }
  }, [selectedId, calendarMode, anchor, todosV2, selectedManager]);
  const backCalendarRef = useRef(backToCalendar);
  backCalendarRef.current = backToCalendar;
  useLayoutEffect(() => {
    if (!calendarOn) return;
    const pane = calendarPaneRef.current;
    if (!pane) return;
    if (selectedTodo) {
      const hidden = !pane.getClientRects().length;
      if (hidden) {
        calendarReturnId.current = selectedTodo.id;
        calendarDetailRef.current?.querySelector<HTMLElement>('[data-testid="todo-calendar-back"]')?.focus();
      }
      return;
    }
    const id = calendarReturnId.current;
    calendarReturnId.current = undefined;
    if (id) {
      const entry = [...pane.querySelectorAll<HTMLElement>('[data-testid="todo-calendar-entry"]')].find((el) => el.dataset.todoId === id);
      entry?.focus();
    }
  }, [calendarOn, selectedTodo]);
  useEffect(() => {
    if (!calendarOn || !selectedTodo) return;
    const onKey = (e: KeyboardEvent) => {
      const pane = calendarPaneRef.current;
      if (e.key !== "Escape" || e.defaultPrevented || e.isComposing || e.keyCode === 229 || !pane || pane.getClientRects().length) return;
      if (hasOpenOverlayModal() || isEditableTarget(e.target)) return;
      e.preventDefault();
      backCalendarRef.current();
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, [calendarOn, selectedTodo]);

  // Active agents of current selected todo
  const activeAgents = useMemo(() => {
    return (activeTodo?.agents ?? []).filter((a) => !a.released_at);
  }, [activeTodo]);

  const releasedAgents = useMemo(() => {
    return (activeTodo?.agents ?? []).filter((a) => a.released_at);
  }, [activeTodo]);

  // Narrow (< md): the list and a todo's detail take turns, as on a phone (iOS pushes TodoDetailView). The URL's ?id=
  // says a todo was opened; back goes to the list.
  const detailOnNarrow = Boolean(selectedId && todos.some((t) => t.id === selectedId));
  // The id a row click in this page pushed (/todos → /todos?id=…). Back from that detail pops the entry, as iOS pops
  // its NavigationStack, so the browser's Back does not return to the detail just left; a deep link replaces instead.
  const pushedId = useRef<string | undefined>(undefined);
  const listColumn = useRef<HTMLDivElement>(null);
  const listBox = useRef<HTMLDivElement>(null);
  const detailColumn = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (detailColumn.current) detailColumn.current.scrollTop = 0;
  }, [activeTodo?.id, activeTodo?.manager]);
  // The to-do a row opened and where the list was scrolled then: on a phone's width the list is hidden under the
  // detail, and the focus on its row goes with it (audit item 74).
  const fromList = useRef<{ id: string; top: number } | undefined>(undefined);
  // stable across pushes, so the memoized rows keep the same props
  const openFromList = useCallback(
    (id: string) => {
      setActiveId(id);
      if (id === selectedId) return; // already this entry (a deep link stays a deep link)
      pushedId.current = id;
      fromList.current = { id, top: listBox.current?.scrollTop ?? 0 };
      navigate(boardOn ? boardRoute(id) : listRoute(id));
    },
    [selectedId, boardOn, listRoute],
  );
  const scrollRowIntoView = useCallback((id: string) => {
    const run = () => {
      const box = listBox.current;
      if (!box) return;
      const target = [...box.querySelectorAll<HTMLElement>("[data-todo]")].find((el) => el.dataset.todo === id);
      target?.scrollIntoView?.({ behavior: scrollBehavior(), block: "nearest" });
    };
    if (typeof requestAnimationFrame === "function") requestAnimationFrame(run);
    else run();
  }, []);
  // Ensure deep-linked todos (e.g. from Overview into a folded child or folded group) scroll into view once expanded.
  useEffect(() => {
    if (!selectedId || calendarOn || boardOn || requestMode) return;
    if (pushedId.current === selectedId) return;
    scrollRowIntoView(selectedId);
  }, [selectedId, calendarOn, boardOn, requestMode, scrollRowIntoView]);
  const openPrerequisiteTodo = useCallback(
    (todoId: string) => {
      if (activeBlocker && !activeBlocker.todo_ids.includes(todoId)) {
        setSelectedBlockerKey(null);
        toast(t("todos.v2_shared_blocker_filter_cleared"), "ok");
      }
      openFromList(todoId);
      scrollRowIntoView(todoId);
    },
    [activeBlocker, setSelectedBlockerKey, openFromList, scrollRowIntoView],
  );
  const focusDetailPane = useCallback(
    (id: string) => {
      openFromList(id);
      const focusTarget = () => {
        const col = detailColumn.current;
        if (!col) return;
        const target =
          col.querySelector<HTMLElement>('[data-testid="todo-detail-title"]') ??
          col.querySelector<HTMLElement>('input[type="text"], textarea, button:not([disabled])');
        target?.focus();
      };
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(focusTarget);
      else focusTarget();
    },
    [openFromList],
  );
  const backToList = () => {
    if (selectedId && pushedId.current === selectedId) {
      pushedId.current = undefined;
      history.back();
    } else navigate(boardOn ? boardRoute() : listRoute(), true);
  };
  const back = useRef(backToList);
  back.current = backToList;
  // On a phone's width a to-do opened from the list takes the focus to the detail's Back, as a page pushed on iOS
  // does; back on the list (Back, Esc, the browser's Back), the list is scrolled where it was and the focus is on that
  // to-do's row again. Side by side, the focus stays on the row and nothing moves.
  // A to-do shown over the hidden list, a deep link's too: back on the list, the focus goes to its row, not the page.
  const shownOverList = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const list = listColumn.current;
    if (!list) return;
    const from = fromList.current;
    if (detailOnNarrow) {
      const hidden = !list.getClientRects().length;
      shownOverList.current = hidden ? selectedId : undefined;
      if (!from || selectedId !== from.id) return;
      if (!hidden) fromList.current = undefined;
      else detailColumn.current?.querySelector<HTMLElement>("[data-testid=todos-back] button")?.focus();
      return;
    }
    const id = from?.id ?? shownOverList.current;
    fromList.current = undefined;
    shownOverList.current = undefined;
    if (from && listBox.current) listBox.current.scrollTop = from.top;
    if (id) {
      const row = [...list.querySelectorAll<HTMLElement>("[data-todo]")].find((el) => el.dataset.todo === id);
      (row?.querySelector<HTMLElement>("[data-testid=todo-row-open]") ?? row)?.focus();
    }
  }, [detailOnNarrow, selectedId]);
  // Esc on a phone's width goes back to the list, as Back does; a dialog or a menu over the page and a field being
  // edited keep it.
  useEffect(() => {
    if (!detailOnNarrow) return;
    const onKey = (e: KeyboardEvent) => {
      const list = listColumn.current;
      if (e.key !== "Escape" || e.defaultPrevented || e.isComposing || e.keyCode === 229 || !list || list.getClientRects().length) return;
      if ([...document.querySelectorAll("[role=menu],[role=dialog],[role=alertdialog]")].some((el) => !el.closest("[data-closing],[inert]")) || (e.target as Element | null)?.closest?.("input,textarea,select,[contenteditable=true]")) return;
      e.preventDefault();
      back.current();
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, [detailOnNarrow]);

  // "By request" and Board: the detail closes and the graph or board has the page again
  const closeDetail = () => {
    setActiveId(undefined);
    navigate(boardOn ? boardRoute() : listRoute(), true);
  };

  // `open`: the row's checkbox shows it open (`checksAsOpen`): a failed start waiting on the owner is ticked to close it
  const completing = useRef(new Set<string>());
  const toggleDone = useCallback(async function toggle(todo: Todo, open = !todo.done_at, offerUndo = true) {
    if (open && todo.kind === "concern") {
      setReportingConcern(todo);
      return;
    }
    const key = JSON.stringify([todo.manager, todo.id]);
    if (completing.current.has(key) || owner !== credentialOwner()) return;
    completing.current.add(key);
    let saved: Todo;
    try {
      saved = await updateTodo(todo.id, { done: open }, todo.manager);
    } catch (error) {
      if (owner === credentialOwner()) toast(t("todos.action_failed", { error: errorText(error) }), "error");
      return;
    } finally {
      completing.current.delete(key);
    }
    if (owner !== credentialOwner()) return;
    if (saved) putTodo({ ...saved, manager: todo.manager, view: saved.view, done_at: saved.done_at ?? null,
      seen_at: saved.seen_at ?? null, cancelled_at: saved.cancelled_at, done_by: saved.done_by, start_error: saved.start_error });
    if (offerUndo && saved) toast(open ? t("todos.completed") : t("todos.reopened"), "ok", {
      label: t("lib-agents.undo"), durationMs: 4000,
      run: () => {
        const current = getState().todos.find((td) => td.id === todo.id && sameManager(td.manager, todo.manager));
        if (current && (current.done_at ?? null) === (saved?.done_at ?? null) &&
            (current.reopened_at ?? null) === (saved?.reopened_at ?? null)) void toggle(current, !open, false);
      },
    });
    void refreshTodos().catch(() => {});
  }, [owner]);

  // a to-do dragged to another time or day on the calendar (#2045): saved at once, said when it fails (it goes back)
  const moveTodo = useCallback(async (id: string, patch: TodoPatch) => {
    try {
      await updateTodo(id, patch);
      await refreshTodos();
    } catch (e) {
      toast(t("todos.calendar_move_failed", { error: errorText(e) }), "error");
    }
  }, []);

  // a priority, due date or reminder chosen in a row's menu: saved at once, as the to-do's page saves its fields; false
  // when it failed (said in a toast)
  const savePlan = async (id: string, patch: TodoPatch): Promise<boolean> => {
    try {
      await updateTodo(id, patch);
      await refreshTodos();
      return true;
    } catch (e) {
      toast(t("todos.save_plan_failed", { error: errorText(e) }), "error");
      return false;
    }
  };
  // `id`: a row's to-do; none: the open one, as the page's Hand to agent
  const openHandover = (id?: string) => {
    setHandoverId(id);
    setHandoverOpen(true);
  };
  const askDelete = (id: string) => {
    setDeleteId(id);
    setDeleteConfirm(true);
  };
  // stable, so the memoized rows keep the same props
  const openRowMenu = useCallback((todo: Todo, at: MenuAt, open: boolean) => setRowMenu({ id: todo.id, at, open }), []);
  const menuTodo = rowMenu ? todos.find((x) => x.id === rowMenu.id) : undefined;
  const handoverTodo = handoverId ? todos.find((x) => x.id === handoverId) : activeTodo;
  const deleteTodoShown = todos.find((x) => x.id === deleteId);
  const dueTodo = todos.find((x) => x.id === dueFor);
  const rowDirectionTodo = todos.find((x) => x.id === rowDirectionFor);
  const rowParentTodo = todos.find((x) => x.id === rowParentFor);
  // the to-do went (deleted elsewhere, another assistant): its menu and the dialogs opened for it go with it, and do
  // not come back with it
  useEffect(() => {
    if (rowMenu && !menuTodo) setRowMenu(null);
    if (handoverId && !handoverTodo) setHandoverOpen(false);
    if (deleteId && !deleteTodoShown) setDeleteConfirm(false);
    if (dueFor && !dueTodo) setDueFor(undefined);
    if (rowDirectionFor && !rowDirectionTodo) setRowDirectionFor(undefined);
    if (rowParentFor && !rowParentTodo) setRowParentFor(undefined);
  }, [rowMenu, menuTodo, handoverId, handoverTodo, deleteId, deleteTodoShown, dueFor, dueTodo, rowDirectionFor, rowDirectionTodo, rowParentFor, rowParentTodo]);

  const retryTodos = async () => {
    if (retrying) return;
    setRetrying(true);
    try {
      await refreshTodos();
    } finally {
      setRetrying(false);
    }
  };

  const handleDelete = async () => {
    if (!deleteTodoShown || deleting) return;
    const id = deleteTodoShown.id;
    setDeleting(true);
    try {
      await deleteTodo(id, deleteTodoShown.manager);
    } catch (e) {
      toast(t("todos.delete_failed", { error: errorText(e) }), "error");
      return;
    } finally {
      setDeleting(false);
    }
    // The todo is gone on the hub: close and drop it now, not after refresh() (seconds on a busy hub), so it cannot
    // be deleted a second time (the hub answers 404 for it).
    if (owner !== credentialOwner()) return;
    dropTodo(id, deleteTodoShown.manager);
    setDeleteConfirm(false);
    // a row's menu can delete another to-do than the one open: that one stays open
    if (id === activeTodo?.id || id === selectedId) {
      setActiveId(undefined);
      pushedId.current = undefined;
      // replace: Back must not land on ?id=<the deleted todo>
      navigate(boardOn ? boardRoute() : calendarOn ? calendarRoute(calendarMode, anchor) : listRoute(), true);
    }
    toast(t("todos.deleted"), "ok");
    void refreshTodos().catch(() => {});
  };

  return (
    <div className="flex h-full flex-col bg-surface">
      {/* Top Header: every page's height and side padding (#16462), so the title and its line stay put between pages */}
      <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line bg-surface px-3 sm:px-4">
        <div className="flex min-w-0 items-center gap-2">
          {onToggleSidebar && <IconButton icon="sidebar" label={t("agents-agentsview.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
          <div className={cx("flex min-w-0 gap-2", todosV2 ? "items-center" : "items-baseline")}>
            <h1 className="truncate text-[16px] font-semibold whitespace-nowrap text-ink">{t("todos.title")}</h1>
            {/* the counts once the list has its to-dos (audit item 83): not while it loads, nor after an empty failed read */}
            {(!boardOn || serverBoard) && (todosLoaded || todos.length > 0) && !(todos.length === 0 && todosError) && (
              todosV2 ? (
                headerNeedsYouCount > 0 ? (
                  <span
                    data-testid="todos-header-attention"
                    data-count={headerNeedsYouCount}
                    className="inline-flex h-6 shrink-0 items-center gap-1.5 rounded-full bg-field px-2.5 text-submeta font-medium whitespace-nowrap text-attention tabular-nums shadow-hairline max-sm:hidden"
                  >
                    <span className="size-1.5 shrink-0 rounded-full bg-attention" aria-hidden />
                    {t("todos.v2_header_needs_you", { count: headerNeedsYouCount })}
                  </span>
                ) : null
              ) : (
                // a phone's header has the List | Calendar switch to fit (#2029): the counts stay on wider screens
                <span className="truncate text-[12px] whitespace-nowrap text-ink-3 max-sm:hidden" data-testid="todos-summary">
                  {/* one count in every grouping (audit item 12): open as countsAsOpen counts it, section counts as their
                      titles do, with Cancelled always separate from Done (#11085, #5732) */}
                  {t(listFilter === "all" && effectiveKindFilter === "all" && !activeBlocker ? "todos.summary_triage" : "todos.summary_filtered", {
                    filter: [effectiveKindFilter !== "all" ? kindFilterLabel(effectiveKindFilter) : "", listFilter !== "all" ? filterLabel(listFilter) : "", activeBlocker?.label ?? ""].filter(Boolean).join(" · "),
                    open: triageAll.open,
                    parked: sectionSize(triageAll, "parked"),
                    shelved: sectionSize(triageAll, "shelved"),
                    done: sectionSize(triageAll, "done"),
                    cancelled: sectionSize(triageAll, "cancelled"),
                  })}
                </span>
              )
            )}
          </div>
        </div>
        <div className="flex min-w-0 shrink-0 items-center gap-1.5 sm:gap-2">
          {hasTreeDirections && (todosV2 ? (
            <button
              type="button"
              data-testid="todos-direction-details-trigger"
              aria-label={t("external-sources.direction_details")}
              aria-haspopup="menu"
              aria-expanded={Boolean(directionMenu.anchor)}
              title={t("external-sources.direction_details")}
              onClick={directionMenu.open}
              className={cx(
                "touch-hit inline-flex h-7 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full border border-line bg-inset px-2 text-submeta font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent lg:px-2.5",
                Boolean(directionMenu.anchor) && "bg-hover text-ink",
              )}
            >
              <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
              <span className="hidden lg:inline">{t("todos.header_directions")}</span>
              <Icon name="chevron" size={10} stroke={2.2} className="hidden shrink-0 text-ink-3 lg:inline-block" />
            </button>
          ) : (
            <IconButton icon="target" label={t("external-sources.direction_details")}
              onClick={directionMenu.open} active={Boolean(directionMenu.anchor)} />
          ))}
          {hasTreeDirections && directionMenu.anchor && <Menu anchor={directionMenu.anchor} onClose={directionMenu.close} align="right"
            items={directionTree.directions.filter((direction) => !direction.secretary).map((direction) => ({
              key: direction.id,
              label: direction.name || leaderTitles?.find((row) => row.session_id === direction.id)?.title || t("external-sources.untitled"),
              onSelect: () => navigate({ name: "todos", direction: direction.id, manager: repositoryManager }, false, { fromTodos: true }),
            }))} />}
          {todosV2 && (
            <a
              href={settingsHref("labs", null, false)}
              data-testid="todos-v2-labs-link"
              title={t("todos.v2_labs_badge_hint")}
              onClick={(e) => {
                e.preventDefault();
                navigate(settingsHref("labs", null, false));
              }}
              className="touch-hit hidden h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-full border border-line bg-inset px-2.5 text-submeta font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent xl:inline-flex"
            >
              <Icon name="sparkles" size={12} className="shrink-0 text-accent-ink" />
              <span>{t("todos.v2_labs_badge")}</span>
            </a>
          )}
          <Segmented
            label={t("todos.view_label")}
            value={boardOn ? "board" : calendarOn ? "calendar" : "list"}
            options={[
              { v: "list", label: t("todos.view_list") },
              { v: "calendar", label: t("todos.view_calendar") },
              { v: "board", label: t("todos.view_board") },
            ]}
            onChange={showView}
            compact
          />
          {/* on a phone the plus alone, so the label never wraps beside the switch */}
          <IconButton icon="plus" label={t("todos.new_todo")} onClick={openNew} className="sm:hidden" />
          <Button tone="secondary" icon="plus" onClick={openNew} className="h-8 text-[12.5px] max-sm:hidden">
            {t("todos.new_todo")}
          </Button>
        </div>
      </header>

      {calendarOn && offline && todosLoaded && todos.length === 0 ? (
        <div className="flex min-h-0 flex-1 items-start justify-center bg-page">
          <OfflineState offline={offline} className="py-14" />
        </div>
      ) : calendarOn ? (
        <div className="@container relative flex min-h-0 flex-1">
          <div ref={calendarPaneRef} className={cx("flex min-h-0 min-w-0 flex-1 flex-col bg-page", selectedTodo && "@max-[60rem]:hidden")}>
            <TodoCalendar
              todos={calendarTodos}
              lookup={lookup}
              mode={calendarMode}
              anchor={anchor}
              showDone={calendarDone}
              todosV2={todosV2}
              selectedId={selectedId}
              onMode={(m, day) => {
                setPref(MODE_KEY, m);
                if (todosV2) setPref(CALENDAR_DAY_KEY, dayKey(day ?? anchor));
                navigate(calendarRoute(m, day ?? anchor, selectedId, todosV2 ? selectedManager : undefined));
              }}
              onAnchor={(day) => {
                if (todosV2) setPref(CALENDAR_DAY_KEY, dayKey(day));
                navigate(calendarRoute(calendarMode, day, selectedId, todosV2 ? selectedManager : undefined), true);
              }}
              onShowDone={(on) => {
                setPref(DONE_KEY, on ? "1" : "0");
                setCalendarDone(on);
              }}
              onOpen={openFromCalendar}
              onAdd={(slot) => {
                setNewSlot(slot);
                setNewOpen(true);
              }}
              onShowList={() => showView("list")}
              onMove={moveTodo}
            />
          </div>
          {selectedTodo && (
            <div ref={calendarDetailRef} data-testid="todo-calendar-detail" className="flex min-h-0 w-full flex-col overflow-y-auto border-line @min-[60rem]:w-[440px] @min-[60rem]:shrink-0 @min-[60rem]:border-l">
              <div className="flex shrink-0 items-center justify-between px-2 pt-2">
                <Button tone="quiet" icon="chevronLeft" testId="todo-calendar-back" onClick={backToCalendar} className="@min-[60rem]:hidden">
                  {t("todos.calendar_back")}
                </Button>
                <IconButton icon="x" label={t("todos.calendar_close")} onClick={() => navigate(calendarRoute(calendarMode, anchor, undefined, todosV2 ? selectedManager : undefined))} className="ml-auto hidden @min-[60rem]:inline-flex" />
              </div>
              <TodoDetail
                key={`${owner}/${selectedTodo.manager}/${selectedTodo.id}`}
                owner={owner}
                todo={selectedTodo}
                activeAgents={(selectedTodo.agents ?? []).filter((a) => !a.released_at)}
                releasedAgents={(selectedTodo.agents ?? []).filter((a) => a.released_at)}
                lookup={lookup}
                machines={machines}
                interactions={interactions}
                showReleased={showReleased}
                onToggleReleased={() => setShowReleased((v) => !v)}
                open={checksAsOpen(selectedTodo, sectionOf.get(selectedTodo.id))}
                onToggleDone={(open) => toggleDone(selectedTodo, open)}
                onToggleSubtaskDone={(child, open) => toggleDone(child, open)}
                onOpenHandover={() => openHandover()}
                onOpenTodo={openFromCalendar}
                onDeleteClick={() => askDelete(selectedTodo.id)}
                todosV2={todosV2}
                allTodos={todosV2 ? todos : undefined}
                parentTodo={todosV2 && selectedTodo.part_of ? todosById.get(selectedTodo.part_of) : undefined}
                childTodos={todosV2 ? todos.filter((td) => td.part_of === selectedTodo.id) : undefined}
                effectiveDirection={todosV2 ? resolveDirection?.(selectedTodo) : undefined}
                resolveChildDirection={resolveDirection}
                directions={todosV2 ? reorganizeDirections : undefined}
                onReorganizeDirection={todosV2 ? applyDetailReorganize : undefined}
                onUnseen={todosV2 ? markDecidedUnseen : undefined}
                mergeTrainBadge={mergeTrainByTodo?.[selectedTodo.id]}
              />
            </div>
          )}
        </div>
      ) : (
      // Main Split Layout: Left List & Right Detail
      <div className={cx("flex min-h-0 flex-1", boardOn && "@container relative")}>
        {/* Left Column: Todo List */}
        <div
          ref={listColumn}
          data-testid="todos-list-column"
          data-narrow-hidden={detailOnNarrow || undefined}
          // the edge parts the list from the detail beside it; on a phone the list is the whole page and has none
          className={cx(
            "flex w-full flex-col border-line",
            boardOn
              ? cx("min-w-0 flex-1", activeTodo && "@max-[60rem]:hidden @min-[60rem]:border-r")
              : requestMode
                ? cx("min-w-0 md:flex-1", activeTodo && "md:border-r")
                : todosV2
                  ? "shrink-0 md:w-[clamp(280px,34%,368px)] md:border-r"
                  : "shrink-0 md:w-[380px] lg:w-[400px] md:border-r",
            !boardOn && detailOnNarrow && "max-md:hidden",
          )}
        >
          {!boardOn && !requestMode && (
            <div className="sr-only" role="status" aria-live="polite" aria-atomic="true" data-testid="todos-live-count">
              {hasAnyFilter
                ? t("todos.v2_live_filtered_count", {
                    count: filteredUncompleted.length + filteredCompleted.length + filteredCancelled.length,
                  })
                : ""}
            </div>
          )}
          {/* Search Bar / Compact Toolbar (List only; Board has no hidden filter) */}
          {!boardOn && (todosV2 ? (
            <div className="flex flex-col gap-1.5 px-2.5 py-2" data-testid="todos-v2-toolbar">
              {!requestMode && (
                <div className="flex items-center gap-1.5">
                  <div className="min-w-0 flex-1">
                    <SearchField tone="inset" value={search} onChange={setSearch} placeholder={t("todos.search_placeholder")} />
                  </div>
                  <TodoListControls filter={listFilter} sort={listSort} counts={filterCounts} todosV2={todosV2} onFilter={chooseFilter} onSort={chooseSort} />
                  <button
                    type="button"
                    aria-label={reorganizeMode ? t("todos.reorganize_done") : t("todos.reorganize_toggle")}
                    title={reorganizeMode ? t("todos.reorganize_done") : t("todos.reorganize_toggle")}
                    aria-pressed={reorganizeMode}
                    data-testid="todos-reorganize-toggle"
                    onClick={toggleReorganizeMode}
                    className={cx(
                      "touch-hit flex size-7 shrink-0 items-center justify-center rounded-control transition-colors focus-visible:outline-2 focus-visible:outline-accent",
                      reorganizeMode
                        ? "bg-accent-ink text-surface hover:brightness-105"
                        : "text-ink-3 hover:bg-hover hover:text-ink",
                    )}
                  >
                    <Icon name="layers" size={14} />
                  </button>
                </div>
              )}
              <div className="flex flex-wrap items-center gap-1.5">
                {!requestMode && (
                  <div
                    role="radiogroup"
                    aria-label={t("todos.kind_filter_label")}
                    data-testid="todos-kind-filter"
                    className="inline-flex h-8 shrink-0 items-center gap-0.5 rounded-control bg-inset p-0.5 shadow-hairline"
                  >
                    {(["all", "todos", "tasks"] as const).map((k, idx, arr) => {
                      const active = effectiveKindFilter === k;
                      return (
                        <button
                          key={k}
                          type="button"
                          role="radio"
                          tabIndex={active ? 0 : -1}
                          aria-checked={active}
                          data-selected={active}
                          data-kind={k}
                          onClick={() => setKindFilter(k)}
                          onKeyDown={(e) => {
                            const key = e.key;
                            const nextIdx =
                              key === "ArrowRight" || key === "ArrowDown"
                                ? (idx + 1) % arr.length
                                : key === "ArrowLeft" || key === "ArrowUp"
                                  ? (idx - 1 + arr.length) % arr.length
                                  : key === "Home"
                                    ? 0
                                    : key === "End"
                                      ? arr.length - 1
                                      : -1;
                            if (nextIdx < 0) return;
                            e.preventDefault();
                            setKindFilter(arr[nextIdx]);
                            e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="radio"]')[nextIdx]?.focus();
                          }}
                          className={cx(
                            "touch-hit h-7 rounded-chip px-2 text-submeta whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent",
                            active ? "bg-surface font-medium text-ink shadow-btn" : "text-ink-3 hover:text-ink-2",
                          )}
                        >
                          {kindFilterLabel(k)}
                        </button>
                      );
                    })}
                  </div>
                )}
                <div className={cx("flex shrink-0 items-center", !requestMode && "ml-auto")}>
                  <TodoGroupingMenu
                    grouping={grouping}
                    showDirection={byDirection || directionPending}
                    showRequest={byRequest || (chosenGrouping === "request" && !todosLoaded)}
                    onChange={(next) => {
                      setPref(GROUPING_KEY, next);
                      setGrouping(next);
                    }}
                  />
                </div>
              </div>
            </div>
          ) : (
            <div className="flex items-center gap-2 p-3">
              {/* the graph shows every request: a search or a due-date filter has nothing to narrow there */}
              {!requestMode && (
                <>
                  <div className="min-w-0 flex-1">
                    <SearchField tone="inset" value={search} onChange={setSearch} placeholder={t("todos.search_placeholder")} />
                  </div>
                  <TodoListControls filter={listFilter} sort={listSort} counts={filterCounts} todosV2={todosV2} onFilter={chooseFilter} onSort={chooseSort} />
                </>
              )}
              <Segmented
                label={t("todos.grouping_label")}
                value={grouping}
                options={[
                  { v: "status", label: t("todos.grouping_status") },
                  { v: "folder", label: t("todos.grouping_folder") },
                  ...(byDirection || directionPending ? [{ v: "direction" as const, label: t("todos.grouping_direction") }] : []),
                  ...(byRequest || chosenGrouping === "request" && !todosLoaded ? [{ v: "request" as const, label: t("todos.grouping_request") }] : []),
                ]}
                onChange={(next) => {
                  setPref(GROUPING_KEY, next);
                  setGrouping(next);
                }}
                compact
              />
            </div>
          ))}
          {!boardOn && todosV2 && !requestMode && decisionQueueItems.length >= 2 && (
            <div className="px-3 pb-2" data-testid="todos-decision-queue-strip">
              <button
                type="button"
                data-testid="todos-decision-queue-open"
                onClick={() => setDecisionQueueOpen(true)}
                className="touch-hit flex w-full items-center justify-between gap-2 rounded-control border border-attention/30 bg-field px-2.5 py-1.5 text-left text-submeta font-medium text-attention shadow-hairline transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
              >
                <span className="inline-flex min-w-0 items-center gap-1.5">
                  <Icon name="hand" size={12} stroke={2.2} className="shrink-0" />
                  <span className="truncate whitespace-nowrap">
                    {t("todos.decision_queue_open", { count: decisionQueueItems.length })}
                  </span>
                </span>
                <Icon name="chevron" size={11} className="shrink-0 -rotate-90" />
              </button>
            </div>
          )}
          {!boardOn && todosV2 && !requestMode && sharedBlockers.length > 0 && (
            <SharedBlockersStrip
              blockers={sharedBlockers}
              selectedKey={activeBlocker?.key ?? null}
              onSelect={setSelectedBlockerKey}
              onOpenTodo={openPrerequisiteTodo}
              openableTodoIds={visibleTodoIds}
            />
          )}
          {!boardOn && todosV2 && !requestMode && reorganizeMode && (
            <BatchReorganizeBar
              todos={todos}
              visibleIds={visibleReorganizeIds}
              selectedIds={reorganizeSelected}
              directions={reorganizeDirections}
              submitting={reorganizeSubmitting}
              error={reorganizeError}
              feedback={reorganizeFeedback}
              onSelectAll={selectAllReorganize}
              onClearSelection={clearReorganizeSelection}
              onApply={applyReorganize}
              onExit={exitReorganizeMode}
            />
          )}

          {/* List Content */}
          {boardOn ? (
            <TodoListScroller box={listBox}>
              {!todosLoaded && todos.length === 0 ? (
                <div className="flex justify-center py-16" data-testid="todos-loading"><Loading /></div>
              ) : todos.length === 0 && todosError ? (
                <Empty
                  icon="todo"
                  title={t("todos.load_failed")}
                  action={<Button tone="secondary" icon="retry" busy={retrying} onClick={() => void retryTodos()}>{t("todos.retry")}</Button>}
                >
                  {todosError}
                </Empty>
              ) : offline && todos.length === 0 ? (
                <OfflineState offline={offline} ring="ring-surface" className="py-14" />
              ) : boardProjection && (
                <TodoBoard
                  todos={boardProjection.todos}
                  lookup={lookup}
                  triages={boardProjection.triages}
                  serverBoard={serverBoard}
                  projectedNeeds={projectedNeeds}
                  projectName={projectName}
                  tick={tick}
                  selectedId={activeTodo?.id}
                  onOpen={openFromList}
                  todosV2={todosV2}
                  allTodos={todosV2 ? todos : undefined}
                  effectiveDirectionOf={todosV2 ? resolveDirection : undefined}
                />
              )}
            </TodoListScroller>
          ) : requestMode ? (
            <Suspense fallback={<div className="flex justify-center py-16"><Loading /></div>}>
              <TodoRequestGraph todos={todos} lookup={lookup} machines={machines} selectedId={activeTodo?.id} onOpenTodo={openFromList} />
            </Suspense>
          ) : (
          <ReorganizeVisibilityContext.Provider value={reorganizeRegistry}>
          <TodoListScroller
            box={listBox}
            activeId={activeTodo?.id}
            syncOnMove={split}
            enableKeyboardTriage={!calendarOn && !boardOn && !requestMode}
            onNavigate={openFromList}
            onFocusDetail={focusDetailPane}
          >
            {(!todosLoaded && todos.length === 0) || (grouping === "direction" && directionPending) ? (
              <div className="flex justify-center py-16" data-testid="todos-loading">
                <Loading />
              </div>
            ) : todos.length === 0 && todosError ? (
              <Empty
                icon="todo"
                title={t("todos.load_failed")}
                action={
                  <Button tone="secondary" icon="retry" busy={retrying} onClick={() => void retryTodos()}>
                    {t("todos.retry")}
                  </Button>
                }
              >
                {todosError}
              </Empty>
            ) : (filteredUncompleted.length === 0 || (grouping === "direction" && directionSections.length === 0 && directionUnlisted === 0 && directionRest.length === 0)) && !hasCompleted && filteredCancelled.length === 0 && !hasOlderClosed ? (
              offline && todos.length === 0 ? (
                <OfflineState offline={offline} ring="ring-surface" className="py-14" />
              ) : search.trim() ? (
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon="search"
                    title={t("todos.no_match_title")}
                    action={
                      <Button tone="secondary" testId="todos-clear-search-filters" onClick={clearSearchAndFilters}>
                        {hasNonSearchFilter ? t("todos.v2_clear_search_and_filters") : t("todos.v2_clear_search")}
                      </Button>
                    }
                  >
                    {t("todos.no_match_body")}
                  </Empty>
                </>
              ) : listFilter !== "all" ? (
                // the filter left nothing (#3740): which, and the way back to every to-do
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon="calendar"
                    title={t(`todos.filter_empty_${listFilter}`)}
                    action={
                      <Button tone="secondary" onClick={clearAllFilters}>
                        {t("todos.filter_show_all")}
                      </Button>
                    }
                  >
                    {t("todos.filter_empty_body")}
                  </Empty>
                </>
              ) : activeBlocker ? (
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon="alertCircle"
                    title={t("todos.shared_blockers_empty")}
                    action={
                      <Button tone="secondary" onClick={() => setSelectedBlockerKey(null)}>
                        {t("todos.shared_blockers_clear")}
                      </Button>
                    }
                  >
                    {t("todos.filter_empty_body")}
                  </Empty>
                </>
              ) : effectiveKindFilter !== "all" ? (
                <>
                  {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                  <Empty
                    icon="todo"
                    title={t(`todos.kind_empty_${effectiveKindFilter}`)}
                    action={
                      <Button tone="secondary" onClick={clearAllFilters}>
                        {t("todos.filter_show_all")}
                      </Button>
                    }
                  >
                    {t("todos.filter_empty_body")}
                  </Empty>
                </>
              ) : (
                <Empty
                  icon="todo"
                  title={t("todos.empty_title")}
                  action={
                    <Button tone="accent" icon="plus" onClick={() => setNewOpen(true)}>
                      {t("todos.new_todo")}
                    </Button>
                  }
                >
                  {t("todos.empty_body")}
                </Empty>
              )
            ) : (
              byStatus ? (
              <div className="flex flex-col gap-1" data-testid="todos-sections" data-todo-source={serverBoard ? "board" : fromView ? "view" : undefined}>
                {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                {statusSectionOrder.map((sec) =>
                  displayTriaged.sections[sec].length === 0 && !((sec === "done" || sec === "cancelled") && hasOlderClosed) ? null : (
                    <TodoTriageSection
                      key={sec}
                      section={sec}
                      // Under todos_v2 (#14830), low-noise sections (parked, shelved, done, cancelled) start compactly folded;
                      // legacy mode keeps fresh outcomes open.
                      folded={todosV2 ? sectionStartsFoldedV2(sec) : sectionStartsFolded(sec, displayTriaged.sections[sec], tick)}
                      forceOpen={hasSearch}
                      groups={sortTriageGroups(displayTriaged.sections[sec], listSort)}
                      count={boardStatus ? boardStatus.sectionCounts[sec] : sectionSize(displayTriaged, sec)}
                      views={views}
                      goalFold={goalFold}
                      todosById={todosV2 ? todosById : undefined}
                      reorganize={reorganizeProps}
                      slim={todosV2}
                      mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
                      selectedId={activeTodo?.id}
                      onSelect={openFromList}
                      onToggleDone={toggleDone}
                      onRestore={onRestore}
                      onSeen={seenOn ? onSeen : undefined}
                      onMenu={openRowMenu}
                      closedHistory={sec === "done" || sec === "cancelled" ? closedHistory : undefined}
                    />
                  ),
                )}
              </div>
              ) : (
              <div className="flex flex-col gap-1">
                {hiddenWaitingCount > 0 && <HiddenWaitingLine count={hiddenWaitingCount} filterLabelText={activeFilterSummary} onShowAll={clearAllFilters} />}
                {grouping === "direction" ? (
                  <>
                    {directionSections.map((g) => {
                      const dirKey = g.d.secretary ? DONE_UNCATEGORIZED_ID : g.d.id;
                      return (
                        <TodoDirectionSection
                          key={g.d.id}
                          direction={g.d}
                          title={g.title}
                          todos={g.todos}
                          views={views}
                          allTodosById={todosV2 ? todosById : undefined}
                          sectionOf={todosV2 ? sectionOf : undefined}
                          reorganize={reorganizeProps}
                          slim={todosV2}
                          foldChildren={foldChildren}
                          forceOpen={hasSearch}
                          mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
                          completedCount={todosV2 ? (completedCountByDirection.get(dirKey) ?? 0) : 0}
                          onReviewCompleted={todosV2 ? reviewDirectionCompleted : undefined}
                          selectedId={activeTodo?.id}
                          onSelect={openFromList}
                          onToggleDone={toggleDone}
                          onSeen={seenOn ? onSeen : undefined}
                          onMenu={openRowMenu}
                        />
                      );
                    })}
                    {directionUnlisted > 0 && (
                      <p data-testid="todos-direction-unlisted" className="px-2 pt-1 text-[12px] text-ink-3">
                        {t("todos.direction_unlisted", { count: directionUnlisted })}
                      </p>
                    )}
                    {directionRest.map(({ sec, groups }) => (
                      <TodoTriageSection
                        key={sec}
                        section={sec}
                        folded={todosV2 ? sectionStartsFoldedV2(sec) : FOLDED_SECTIONS.has(sec)}
                        forceOpen={hasSearch}
                        groups={groups}
                        count={groups.reduce((n, g) => n + g.members.length, 0)}
                        views={views}
                        todosById={todosV2 ? todosById : undefined}
                        reorganize={reorganizeProps}
                        slim={todosV2}
                        mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
                        selectedId={activeTodo?.id}
                        onSelect={openFromList}
                        onToggleDone={toggleDone}
                        onRestore={onRestore}
                        onSeen={seenOn ? onSeen : undefined}
                        onMenu={openRowMenu}
                      />
                    ))}
                  </>
                ) : projectGroups.map((g) => (
                  <TodoProjectSection
                    key={g.key}
                    group={g}
                    views={sectionViews.get(g.key)!}
                    allTodosById={todosV2 ? todosById : undefined}
                    sectionOf={todosV2 ? sectionOf : undefined}
                    reorganize={reorganizeProps}
                    slim={todosV2}
                    foldChildren={foldChildren}
                    forceOpen={hasSearch}
                    mergeTrainByTodo={todosV2 ? mergeTrainByTodo : undefined}
                    selectedId={activeTodo?.id}
                    hideUnsortedHeader={todosV2}
                    onSelect={openFromList}
                    onToggleDone={toggleDone}
                    onSeen={seenOn ? onSeen : undefined}
                    onMenu={openRowMenu}
                  />
                ))}

                {/* Completed Fold */}
                {(hasCompleted || hasOlderClosed) && (
                  <div ref={doneFoldRef} className="mt-2 border-t border-line/60 pt-2">
                    <button
                      type="button"
                      data-testid="todos-done-fold"
                      aria-expanded={doneOpen}
                      onClick={() => {
                        if (!doneOpen && closedHistory.hasMore) closedHistory.onLoad();
                        if (directionDoneFold) setDoneDirectionOpen(doneOpen ? "0" : "1");
                        else setShowDone((v) => !v);
                      }}
                      className="flex h-8 w-full items-center justify-between rounded-control px-2.5 text-[12px] whitespace-nowrap text-ink-3 transition-colors hover:bg-hover hover:text-ink-2"
                    >
                      <span>{t("todos.done_section", { count: completedCount })}</span>
                      <Icon
                        name="chevron"
                        size={12}
                        className={cx("transition-transform duration-200", doneOpen ? "rotate-180" : "")}
                      />
                    </button>
                    {doneOpen && (
                      <div className="flex flex-col gap-1 pt-1">
                        {todosV2 && grouping === "direction" && completedDirectionBuckets.length > 0 ? (
                          <>
                            <div
                              role="group"
                              aria-label={t("todos.done_direction_filter_label")}
                              data-testid="todos-done-direction-filters"
                              className="flex flex-wrap items-center gap-1 px-1 pb-1"
                            >
                              <button
                                type="button"
                                data-testid="todos-done-direction-chip"
                                data-direction-id="all"
                                aria-pressed={activeDoneDirection === null}
                                onClick={() => setDoneDirectionFilter(null)}
                                className={cx(
                                  "touch-hit inline-flex h-6 max-w-full shrink-0 items-center gap-1 rounded-full px-2 text-submeta whitespace-nowrap tabular-nums transition-colors focus-visible:outline-2 focus-visible:outline-accent",
                                  activeDoneDirection === null
                                    ? "bg-ink font-medium text-surface"
                                    : "bg-inset text-ink-2 hover:bg-hover hover:text-ink",
                                )}
                              >
                                <span>{t("todos.filter_all")}</span>
                                <span className={cx("shrink-0", activeDoneDirection === null ? "text-surface" : "text-ink-3")}>{" · "}{completedCount}</span>
                              </button>
                              {completedDirectionBuckets.map((bucket) => {
                                const selected = activeDoneDirection === bucket.id;
                                return (
                                  <button
                                    key={bucket.id}
                                    type="button"
                                    data-testid="todos-done-direction-chip"
                                    data-direction-id={bucket.id}
                                    aria-pressed={selected}
                                    title={`${bucket.label} · ${bucket.count}`}
                                    onClick={() => setDoneDirectionFilter(selected ? null : bucket.id)}
                                    className={cx(
                                      "touch-hit inline-flex h-6 max-w-36 shrink-0 items-center gap-1 rounded-full px-2 text-submeta whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent",
                                      selected
                                        ? "bg-ink font-medium text-surface"
                                        : "bg-inset text-ink-2 hover:bg-hover hover:text-ink",
                                    )}
                                  >
                                    <span className="truncate">{bucket.label}</span>
                                    <span className={cx("shrink-0 tabular-nums", selected ? "text-surface" : "text-ink-3")}>{" · "}{bucket.count}</span>
                                  </button>
                                );
                              })}
                            </div>
                            {activeDoneDirection === null ? (
                              completedDirectionBuckets.filter((bucket) => bucket.todos.length > 0).map((bucket) => (
                                <div
                                  key={bucket.id}
                                  data-testid="todos-done-direction-group"
                                  data-direction-id={bucket.id}
                                  className="flex flex-col gap-1 pt-1 first:pt-0"
                                >
                                  <div className="flex items-center gap-1.5 px-2 pt-1 text-submeta font-medium text-ink-3">
                                    <Icon
                                      name={bucket.uncategorized ? "inbox" : "target"}
                                      size={11}
                                      stroke={2}
                                      className="shrink-0"
                                    />
                                    <span className="min-w-0 flex-1 truncate">{bucket.label}</span>
                                    <span className="shrink-0 tabular-nums">{bucket.count}</span>
                                  </div>
                                  {bucket.todos.map((todo) => (
                                    <TodoListItem
                                      key={todo.id}
                                      todo={todo}
                                      view={views.get(todo.id)!}
                                      selected={activeTodo?.id === todo.id}
                                      reorganizeSelected={reorganizeProps?.selectedIds.has(todo.id)}
                                      onToggleReorganize={reorganizeProps?.onToggle}
                                      slim={todosV2}
                                      hideDirectionBadge={todosV2}
                                      parentGoalTitle={todo.part_of ? todosById.get(todo.part_of)?.title : undefined}
                                      todosById={todosV2 && todo.wait != null ? todosById : undefined}
                                      onSelect={openFromList}
                                      onToggleDone={toggleDone}
                                      onMenu={openRowMenu}
                                    />
                                  ))}
                                </div>
                              ))
                            ) : (
                              (() => {
                                const selectedBucket = completedDirectionBuckets.find((b) => b.id === activeDoneDirection);
                                if (!selectedBucket) return null;
                                return (
                                  <div
                                    data-testid="todos-done-direction-group"
                                    data-direction-id={selectedBucket.id}
                                    className="flex flex-col gap-1"
                                  >
                                    {selectedBucket.todos.map((todo) => (
                                      <TodoListItem
                                        key={todo.id}
                                        todo={todo}
                                        view={views.get(todo.id)!}
                                        selected={activeTodo?.id === todo.id}
                                        reorganizeSelected={reorganizeProps?.selectedIds.has(todo.id)}
                                        onToggleReorganize={reorganizeProps?.onToggle}
                                        slim={todosV2}
                                        hideDirectionBadge={todosV2}
                                        parentGoalTitle={todo.part_of ? todosById.get(todo.part_of)?.title : undefined}
                                        todosById={todosV2 && todo.wait != null ? todosById : undefined}
                                        onSelect={openFromList}
                                        onToggleDone={toggleDone}
                                        onMenu={openRowMenu}
                                      />
                                    ))}
                                  </div>
                                );
                              })()
                            )}
                          </>
                        ) : (
                          filteredCompleted.map((todo) => (
                            <TodoListItem
                              key={todo.id}
                              todo={todo}
                              view={views.get(todo.id)!}
                              selected={activeTodo?.id === todo.id}
                              reorganizeSelected={reorganizeProps?.selectedIds.has(todo.id)}
                              onToggleReorganize={reorganizeProps?.onToggle}
                              slim={todosV2}
                              parentGoalTitle={todosV2 && todo.part_of ? todosById.get(todo.part_of)?.title : undefined}
                              onSelect={openFromList}
                              onToggleDone={toggleDone}
                              onMenu={openRowMenu}
                            />
                          ))
                        )}
                        <ClosedHistoryMore active={doneOpen} {...closedHistory} />
                      </div>
                    )}
                  </div>
                )}
                {/* Cancelled Fold: its own outcome and reason, never inside Completed (#5732) */}
                {(cancelledCount > 0 || hasOlderClosed) && (
                  <div className="mt-2 border-t border-line/60 pt-2">
                    <button
                      type="button"
                      data-testid="todos-cancelled-fold"
                      aria-expanded={cancelledOpen}
                      onClick={() => {
                        if (!cancelledOpen && closedHistory.hasMore) closedHistory.onLoad();
                        setShowCancelled((v) => !v);
                      }}
                      className="flex h-8 w-full items-center justify-between rounded-control px-2.5 text-xs whitespace-nowrap text-ink-3 transition-colors hover:bg-hover hover:text-ink-2"
                    >
                      <span>{t("todos.cancelled_section", { count: cancelledCount })}</span>
                      <Icon name="chevron" size={12} className={cx("transition-transform duration-200", cancelledOpen ? "rotate-180" : "")} />
                    </button>
                    {cancelledOpen && (
                      <div className="flex flex-col gap-1 pt-1">
                        {filteredCancelled.map((todo) => (
                          <TodoListItem
                            key={todo.id}
                            todo={todo}
                            view={views.get(todo.id)!}
                            selected={activeTodo?.id === todo.id}
                            reorganizeSelected={reorganizeProps?.selectedIds.has(todo.id)}
                            onToggleReorganize={reorganizeProps?.onToggle}
                            slim={todosV2}
                            parentGoalTitle={todosV2 && todo.part_of ? todosById.get(todo.part_of)?.title : undefined}
                            onSelect={openFromList}
                            onToggleDone={toggleDone}
                            onMenu={openRowMenu}
                          />
                        ))}
                        <ClosedHistoryMore active={cancelledOpen} {...closedHistory} />
                      </div>
                    )}
                  </div>
                )}
              </div>
              )
            )}
          </TodoListScroller>
          </ReorganizeVisibilityContext.Provider>
          )}
        </div>

        {/* Right Column: Todo Detail */}
        <div
          ref={detailColumn}
          data-testid="todos-detail-column"
          data-narrow-shown={detailOnNarrow || undefined}
          className={cx(
            "min-h-0 flex-1 flex-col overflow-y-auto",
            boardOn
              ? activeTodo
                ? "flex w-full @min-[60rem]:w-[440px] @min-[60rem]:flex-none @min-[72rem]:w-[520px]"
                : "hidden"
              : requestMode
                ? cx(activeTodo ? "md:flex" : "md:hidden", "md:w-[440px] md:flex-none lg:w-[520px]", detailOnNarrow ? "flex" : "hidden")
                : cx("md:flex", detailOnNarrow ? "flex" : "hidden"),
          )}
        >
          {boardOn && activeTodo && (
            <div className="flex shrink-0 items-center justify-between px-2 pt-2">
              <div className="@min-[60rem]:hidden" data-testid="todos-back">
                <Button tone="quiet" icon="chevronLeft" onClick={backToList}>
                  {t("todos.back_to_list")}
                </Button>
              </div>
              <IconButton icon="x" label={t("todos.calendar_close")} onClick={closeDetail} className="ml-auto hidden @min-[60rem]:inline-flex" />
            </div>
          )}
          {requestMode && (
            <div className="hidden shrink-0 justify-end px-2 pt-2 md:flex">
              <IconButton icon="x" label={t("todos.calendar_close")} onClick={closeDetail} />
            </div>
          )}
          {!boardOn && detailOnNarrow && (
            <div className="flex shrink-0 items-center px-2 pt-2 md:hidden" data-testid="todos-back">
              <Button tone="quiet" icon="chevronLeft" onClick={backToList}>
                {t("todos.back_to_list")}
              </Button>
            </div>
          )}
          {/* taking turns, the detail is there only while shown: a to-do opened before and left keeps no hidden page */}
          {activeTodo && (split || detailOnNarrow) ? (
            <TodoDetail
              key={`${owner}/${activeTodo.manager}/${activeTodo.id}`}
              owner={owner}
              todo={activeTodo}
              activeAgents={activeAgents}
              releasedAgents={releasedAgents}
              lookup={lookup}
              machines={machines}
              interactions={interactions}
              showReleased={showReleased}
              onToggleReleased={() => setShowReleased((v) => !v)}
              open={checksAsOpen(activeTodo, sectionOf.get(activeTodo.id))}
              onToggleDone={(open) => toggleDone(activeTodo, open)}
              onToggleSubtaskDone={(child, open) => toggleDone(child, open)}
              onOpenHandover={() => openHandover()}
              onOpenTodo={openFromList}
              onDeleteClick={() => askDelete(activeTodo.id)}
              todosV2={todosV2}
              allTodos={todosV2 ? todos : undefined}
              parentTodo={todosV2 && activeTodo.part_of ? todosById.get(activeTodo.part_of) : undefined}
              childTodos={todosV2 ? todos.filter((td) => td.part_of === activeTodo.id) : undefined}
              effectiveDirection={todosV2 ? resolveDirection?.(activeTodo) : undefined}
              resolveChildDirection={resolveDirection}
              directions={todosV2 ? reorganizeDirections : undefined}
              onReorganizeDirection={todosV2 ? applyDetailReorganize : undefined}
              onUnseen={todosV2 ? markDecidedUnseen : undefined}
              mergeTrainBadge={mergeTrainByTodo?.[activeTodo.id]}
            />
          ) : (
            <div className="flex flex-1 items-center justify-center text-[13px] text-ink-3">
              {t("todos.pick_hint")}
            </div>
          )}
        </div>
      </div>
      )}

      {/* Dialogs */}
      <NewTodoDialog
        key={`${owner}:${repositoryManager}:${newOpen}`}
        manager={repositoryManager}
        owner={owner}
        open={newOpen}
        slot={newSlot}
        todosV2={todosV2}
        directions={todosV2 ? reorganizeDirections : undefined}
        onClose={() => {
          setNewOpen(false);
          setNewSlot(undefined);
        }}
        onCreated={(id) => setActiveId(id)}
      />

      {rowMenu && menuTodo && (
        <Menu
          anchor={rowMenu.at.anchor ?? null}
          point={rowMenu.at.point}
          onClose={() => setRowMenu(null)}
          items={todoRowMenu(menuTodo, rowMenu.open, Date.now(), {
            toggleDone: () => void toggleDone(menuTodo, rowMenu.open),
            save: (patch) => void savePlan(menuTodo.id, patch),
            pickDue: () => setDueFor(menuTodo.id),
            handOver: () => openHandover(menuTodo.id),
            ...(todosV2 && seenOn && sectionOf.get(menuTodo.id) === "just_done" && seenCanFile(menuTodo) && !menuTodo.view?.seen
              ? { markSeen: () => void onSeen(menuTodo.id) }
              : {}),
            ...(todosV2 && (reorganizeDirections.length > 0 || Boolean(menuTodo.direction_id))
              ? { changeDirection: () => setRowDirectionFor(menuTodo.id) }
              : {}),
            ...(todosV2 && (eligibleParentTargets(todos, [menuTodo.id]).some((td) => !td.done_at && !td.part_of?.trim()) || Boolean(menuTodo.part_of))
              ? { changeParent: () => setRowParentFor(menuTodo.id) }
              : {}),
            remove: () => askDelete(menuTodo.id),
          })}
        />
      )}

      {todosV2 && rowDirectionTodo && (
        <Dialog open onClose={() => setRowDirectionFor(undefined)} title={t("todos.detail_change_direction")}>
          <TodoDirectionPicker
            key={`row-dir:${rowDirectionTodo.id}`}
            todoId={rowDirectionTodo.id}
            currentDirectionId={resolveDirection?.(rowDirectionTodo)?.id ?? (rowDirectionTodo.direction_id?.trim() || undefined)}
            currentDirectionLabel={resolveDirection?.(rowDirectionTodo)?.label}
            currentDirectionInherited={Boolean(resolveDirection?.(rowDirectionTodo)?.inherited)}
            childCount={todos.filter((td) => td.part_of === rowDirectionTodo.id).length}
            directions={reorganizeDirections}
            onApply={async (req) => {
              await applyDetailReorganize(req);
              setRowDirectionFor(undefined);
            }}
            onClose={() => setRowDirectionFor(undefined)}
          />
        </Dialog>
      )}

      {todosV2 && rowParentTodo && (
        <Dialog open onClose={() => setRowParentFor(undefined)} title={t("todos.detail_change_parent")}>
          <TodoParentPicker
            key={`row-parent:${rowParentTodo.id}`}
            todoId={rowParentTodo.id}
            currentParentId={rowParentTodo.part_of}
            currentParentTitle={(rowParentTodo.part_of ? todosById.get(rowParentTodo.part_of)?.title : undefined) || rowParentTodo.parent_title}
            todos={todos}
            onApply={async (req) => {
              await applyDetailReorganize(req);
              setRowParentFor(undefined);
            }}
            onClose={() => setRowParentFor(undefined)}
          />
        </Dialog>
      )}

      {dueTodo && <TodoDueDialog key={dueTodo.id} todo={dueTodo} onClose={() => setDueFor(undefined)} onSave={(patch) => savePlan(dueTodo.id, patch)} />}

      {reportingConcern && (
        <ReportConcernDialog key={`report:${reportingConcern.id}`} todo={reportingConcern} onClose={() => setReportingConcern(undefined)} />
      )}

      {handoverTodo && (
        <HandoverDialog
          key={handoverTodo.id}
          open={handoverOpen}
          todo={handoverTodo}
          machines={machines}
          onClose={() => setHandoverOpen(false)}
        />
      )}

      {todosV2 && (
        <DecisionQueuePanel
          open={decisionQueueOpen}
          items={decisionQueueItems}
          onClose={() => setDecisionQueueOpen(false)}
          onOpenTodo={(todoId) => {
            setDecisionQueueOpen(false);
            openFromList(todoId);
          }}
          onRefresh={refreshTodos}
        />
      )}

      {deleteTodoShown && (
        <Dialog open={deleteConfirm} onClose={() => setDeleteConfirm(false)} title={t("todos.delete_title")}>
          <div className="py-2 text-[13.5px] text-ink-2">
            {t("todos.delete_confirm", { title: deleteTodoShown.title })}
          </div>
          <div className="mt-4 flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setDeleteConfirm(false)}>
              {t("common.cancel")}
            </Button>
            <Button tone="danger" busy={deleting} onClick={handleDelete}>
              {t("todos.delete")}
            </Button>
          </div>
        </Dialog>
      )}
    </div>
  );
}

/** The to-dos a status section's rows list, a merged row's related ones too: the number its title shows (#3712). */
function sectionSize(r: TriageResult, sec: TriageSection): number {
  return r.sections[sec].reduce((n, g) => n + g.members.length, 0);
}

/** The list's scroller: restores scroll position on return (audit item 88) and provides roving keyboard triage
 *  (ArrowUp/ArrowDown/j/k + Enter) across visible todo rows (#18345). */
function TodoListScroller({
  box,
  children,
  activeId,
  syncOnMove = false,
  enableKeyboardTriage = false,
  onNavigate,
  onFocusDetail,
}: {
  box: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  activeId?: string;
  syncOnMove?: boolean;
  enableKeyboardTriage?: boolean;
  onNavigate?: (id: string) => void;
  onFocusDetail?: (id: string) => void;
}) {
  useScrollMemory(box, "/todos");

  const handleTriageKey = useCallback(
    (e: KeyboardEvent, allowGlobalBody: boolean) => {
      if (!enableKeyboardTriage) return;
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing || e.keyCode === 229) return;
      if (isEditableTarget(e.target) || hasOpenOverlayModal()) return;
      const container = box.current;
      if (!container) return;

      const key = e.key;
      const isNext = key === "ArrowDown" || key === "j" || key === "J";
      const isPrev = key === "ArrowUp" || key === "k" || key === "K";
      const isEnter = key === "Enter";
      if (!isNext && !isPrev && !isEnter) return;

      const targetEl = e.target instanceof HTMLElement ? e.target : null;
      const insideList = Boolean(targetEl && container.contains(targetEl));
      if (!insideList) {
        if (!allowGlobalBody) return;
        // Global j/k only when focus is not inside another interactive widget
        if (!(key === "j" || key === "J" || key === "k" || key === "K")) return;
        if (targetEl && targetEl !== document.body && targetEl !== document.documentElement) return;
      }

      if (isEnter) {
        if (!insideList || !syncOnMove || !onFocusDetail) return;
        const openBtn = targetEl?.closest<HTMLElement>('[data-testid="todo-row-open"]');
        const rowId = openBtn?.closest<HTMLElement>("[data-todo]")?.dataset.todo;
        if (!rowId) return;
        e.preventDefault();
        onFocusDetail(rowId);
        return;
      }

      const rowButtons = [...container.querySelectorAll<HTMLButtonElement>('[data-todo] [data-testid="todo-row-open"]')];
      if (rowButtons.length === 0) return;

      const focusedIdx = targetEl
        ? rowButtons.findIndex((btn) => btn === targetEl || btn.closest("[data-todo]") === targetEl.closest("[data-todo]"))
        : -1;
      const activeIdx =
        focusedIdx >= 0
          ? focusedIdx
          : activeId
            ? rowButtons.findIndex((btn) => btn.closest<HTMLElement>("[data-todo]")?.dataset.todo === activeId)
            : -1;

      const nextIdx = isNext
        ? activeIdx < 0
          ? 0
          : Math.min(rowButtons.length - 1, activeIdx + 1)
        : activeIdx < 0
          ? rowButtons.length - 1
          : Math.max(0, activeIdx - 1);

      const nextBtn = rowButtons[nextIdx];
      const nextId = nextBtn?.closest<HTMLElement>("[data-todo]")?.dataset.todo;
      if (!nextBtn || !nextId) return;

      e.preventDefault();
      nextBtn.focus();
      nextBtn.closest<HTMLElement>("[data-todo]")?.scrollIntoView?.({ behavior: scrollBehavior(), block: "nearest" });
      if (syncOnMove && onNavigate && nextId !== activeId) {
        onNavigate(nextId);
      }
    },
    [enableKeyboardTriage, box, activeId, syncOnMove, onNavigate, onFocusDetail],
  );

  useEffect(() => {
    if (!enableKeyboardTriage) return;
    const onWindowKey = (e: KeyboardEvent) => handleTriageKey(e, true);
    window.addEventListener("keydown", onWindowKey);
    return () => window.removeEventListener("keydown", onWindowKey);
  }, [enableKeyboardTriage, handleTriageKey]);

  return (
    <div
      ref={box}
      data-testid="todos-list-scroller"
      onKeyDown={(e) => handleTriageKey(e.nativeEvent, false)}
      className="min-h-0 flex-1 overflow-y-auto px-2 pb-4"
    >
      {children}
    </div>
  );
}

// ── Steady values ────────────────────────────────────────────

/** The last value while `steady` says the new one is the same, so memoized children see the same props. */
function useSteady<T>(value: T, steady: (prev: T, next: T) => T): T {
  const last = useRef(value);
  if (last.current !== value) last.current = steady(last.current, value);
  return last.current;
}

/** The same items in the same order. */
function sameItems<T>(a: readonly T[], b: readonly T[]): boolean {
  return a.length === b.length && a.every((x, i) => Object.is(x, b[i]));
}

const sameList = <T,>(prev: T[], next: T[]): T[] => (sameItems(prev, next) ? prev : next);

/** Two objects with the same fields, each the same value or object. */
function sameFields(a: object, b: object): boolean {
  const ka = Object.keys(a), kb = Object.keys(b);
  return ka.length === kb.length && ka.every((k) => Object.is((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k]));
}

/** Each group that has the same title, state and todos stays the last one; so does the list when they all do. */
function steadyGroups(prev: TodoProjectGroup[], next: TodoProjectGroup[]): TodoProjectGroup[] {
  const byKey = new Map(prev.map((g) => [g.key, g]));
  const out = next.map((g) => {
    const old = byKey.get(g.key);
    return old && old.name === g.name && old.state === g.state && old.folded === g.folded && sameItems(old.todos, g.todos) ? old : g;
  });
  return sameItems(prev, out) ? prev : out;
}

/** Each list that has the same items stays the last one; so does the map when they all do. */
function steadyLists<T>(prev: ReadonlyMap<string, T[]>, next: ReadonlyMap<string, T[]>): ReadonlyMap<string, T[]> {
  let same = prev.size === next.size;
  const out = new Map<string, T[]>();
  for (const [k, list] of next) {
    const old = prev.get(k);
    const kept = old && sameItems(old, list) ? old : list;
    if (kept !== old) same = false;
    out.set(k, kept);
  }
  return same ? prev : out;
}

/** Each todo's view that has the same fields stays the last one; so does the map when they all do. */
function steadyViews(prev: ReadonlyMap<string, TodoRowView>, next: ReadonlyMap<string, TodoRowView>): ReadonlyMap<string, TodoRowView> {
  let same = prev.size === next.size;
  const out = new Map<string, TodoRowView>();
  for (const [id, v] of next) {
    const old = prev.get(id);
    const kept = old && sameFields(old, v) ? old : v;
    if (kept !== old) same = false;
    out.set(id, kept);
  }
  return same ? prev : out;
}

// ── Project Section ──────────────────────────────────────────

const TREE_TONE: Record<TreeState, string> = { needs_you: "text-attention", working: "text-orange", bg_waiting: "text-status-waiting", waiting: "text-ink-2", done: "text-ink-3" };

interface TodoReorganizeSelection {
  selectedIds: ReadonlySet<string>;
  onToggle: (id: string) => void;
}

/** Section-local parent/child hierarchy row for Direction and Project groupings under todos_v2 (#16939, #17938). */
function TodoHierarchyRow({
  entry,
  views,
  allTodosById,
  reorganize,
  slim,
  hideDirectionBadge,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  entry: SectionHierarchyEntry;
  views: ReadonlyMap<string, TodoRowView>;
  allTodosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  hideDirectionBadge?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const hasChildren = entry.children.length > 0;
  // Expanded by default in Direction and Project views so parent/child structure is immediately visible, with collapse toggle.
  const [expanded, setExpanded] = useState(true);
  const selectedChildId = hasChildren && entry.children.some((c) => c.todo.id === selectedId) ? selectedId : undefined;
  const [seenSelectedChildId, setSeenSelectedChildId] = useState(selectedChildId);
  if (selectedChildId !== seenSelectedChildId) {
    setSeenSelectedChildId(selectedChildId);
    if (selectedChildId !== undefined && !expanded) setExpanded(true);
  }
  const toggleExpanded = useCallback(() => setExpanded((v) => !v), []);

  return (
    <div data-testid="todo-hierarchy-row" data-id={entry.todo.id}>
      <TodoListItem
        todo={entry.todo}
        view={views.get(entry.todo.id)!}
        selected={selectedId === entry.todo.id}
        reorganizeSelected={reorganize?.selectedIds.has(entry.todo.id)}
        onToggleReorganize={reorganize?.onToggle}
        slim={slim}
        hideDirectionBadge={hideDirectionBadge}
        todosById={slim && entry.todo.wait != null ? allTodosById : undefined}
        mergeTrainBadge={mergeTrainByTodo?.[entry.todo.id]}
        onSelect={onSelect}
        onToggleDone={onToggleDone}
        onSeen={onSeen}
        onMenu={onMenu}
        goalSummary={
          hasChildren
            ? {
                done: entry.done,
                total: entry.total,
                blockedCount: entry.blockedCount,
                expanded,
                onToggle: toggleExpanded,
              }
            : undefined
        }
        parentGoalTitle={entry.parentGoalTitle}
      />
      {expanded && hasChildren && (
        <div
          data-testid="todo-goal-children"
          data-parent={entry.todo.id}
          className="ml-6 mt-1 flex flex-col gap-1 border-l border-line pl-2"
        >
          {entry.children.map((child) => (
            <TodoListItem
              key={child.todo.id}
              todo={child.todo}
              view={views.get(child.todo.id)!}
              selected={selectedId === child.todo.id}
              reorganizeSelected={reorganize?.selectedIds.has(child.todo.id)}
              onToggleReorganize={reorganize?.onToggle}
              slim={slim}
              hideDirectionBadge={hideDirectionBadge}
              todosById={slim && child.todo.wait != null ? allTodosById : undefined}
              mergeTrainBadge={mergeTrainByTodo?.[child.todo.id]}
              onSelect={onSelect}
              onToggleDone={onToggleDone}
              section={child.section}
              onSeen={onSeen}
              onMenu={onMenu}
            />
          ))}
        </div>
      )}
    </div>
  );
}

/** One project's open todos under a folding title with its Needs you / Working / Done (#2526). */
const TodoProjectSection = memo(function TodoProjectSection({
  group,
  views,
  allTodosById,
  sectionOf,
  reorganize,
  slim,
  foldChildren,
  forceOpen,
  mergeTrainByTodo,
  selectedId,
  hideUnsortedHeader,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  group: TodoProjectGroup;
  /** Its todos' row views, in the same order as group.todos. */
  views: readonly TodoRowView[];
  allTodosById?: ReadonlyMap<string, Todo>;
  sectionOf?: ReadonlyMap<string, TriageSection>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  foldChildren?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  /** Under todos_v2 (#14642), omit the noisy "Unsorted / 未归类" placeholder header for uncategorized rows. */
  hideUnsortedHeader?: boolean;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  /** Got it on a row in Just finished (one closed in the last day stays in its folder until it is seen). */
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const holds = group.todos.some((td) => td.id === selectedId);
  const [storedFolded, toggle] = useFolded(group.key, group.folded, { follow: true, holds });
  const folded = forceOpen ? false : storedFolded;
  const viewById = useMemo(
    () => (foldChildren ? new Map(group.todos.map((td, i) => [td.id, views[i]])) : undefined),
    [foldChildren, group.todos, views],
  );
  const hierarchy = useMemo(
    () => (foldChildren ? nestSectionHierarchy(group.todos, allTodosById, sectionOf) : undefined),
    [foldChildren, group.todos, allTodosById, sectionOf],
  );
  const renderRows = () =>
    slim && hierarchy && viewById
      ? hierarchy.map((entry) => (
          <TodoHierarchyRow
            key={entry.todo.id}
            entry={entry}
            views={viewById}
            allTodosById={allTodosById}
            reorganize={reorganize}
            slim={slim}
            mergeTrainByTodo={mergeTrainByTodo}
            selectedId={selectedId}
            onSelect={onSelect}
            onToggleDone={onToggleDone}
            onSeen={onSeen}
            onMenu={onMenu}
          />
        ))
      : group.todos.map((todo, i) => (
          <TodoListItem
            key={todo.id}
            todo={todo}
            view={views[i]}
            selected={selectedId === todo.id}
            reorganizeSelected={reorganize?.selectedIds.has(todo.id)}
            onToggleReorganize={reorganize?.onToggle}
            slim={slim}
            parentGoalTitle={todo.part_of ? allTodosById?.get(todo.part_of)?.title : undefined}
            todosById={slim && todo.wait != null ? allTodosById : undefined}
            mergeTrainBadge={mergeTrainByTodo?.[todo.id]}
            onSelect={onSelect}
            onToggleDone={onToggleDone}
            onSeen={onSeen}
            onMenu={onMenu}
          />
        ));
  if (hideUnsortedHeader && group.key === "todos-project:\u0000") {
    return (
      <div className="mt-1 first:mt-0 flex flex-col gap-1" data-testid="todo-group" data-group={group.key}>
        {renderRows()}
      </div>
    );
  }
  return (
    <div className="mt-1 first:mt-0" data-testid="todo-group" data-group={group.key}>
      <button type="button" aria-expanded={!folded} onClick={toggle} className="flex h-7 w-full min-w-0 items-center gap-1.5 rounded-control px-2 text-left text-[12px] text-ink-2 hover:bg-hover">
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
        <Icon name="folder" size={12} stroke={2} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 truncate font-semibold">{group.name}</span>
        {folded && <OwnerMarkCount count={views.filter((v) => v.owner).length} />}
        <span className="shrink-0 text-[11px] text-ink-3 tabular-nums">{group.todos.length}</span>
        {!(group.area && group.state === "done") && (
          <span className={cx("shrink-0 text-[11px] font-semibold whitespace-nowrap", TREE_TONE[group.state])}>{treeStateLabel(group.state)}</span>
        )}
      </button>
      {!folded && (
        <div className="flex flex-col gap-1 pl-2 pt-0.5">
          {renderRows()}
        </div>
      )}
    </div>
  );
});

/** Labeled grouping picker pill for the todos_v2 toolbar (#14830, #16939). */
function TodoGroupingMenu({
  grouping,
  showDirection,
  showRequest,
  onChange,
}: {
  grouping: TodoGrouping;
  showDirection: boolean;
  showRequest: boolean;
  onChange: (g: TodoGrouping) => void;
}) {
  const menu = useMenu();
  const options: { v: TodoGrouping; label: string }[] = [
    { v: "status", label: t("todos.grouping_v2_status") },
    ...(showDirection ? [{ v: "direction" as const, label: t("todos.grouping_v2_direction") }] : []),
    { v: "folder", label: t("todos.grouping_v2_folder") },
    ...(showRequest ? [{ v: "request" as const, label: t("todos.grouping_v2_request") }] : []),
  ];
  const activeLabel = options.find((o) => o.v === grouping)?.label ?? t("todos.grouping_v2_status");
  const items: MenuItem[] = [
    { key: "grouping-heading", label: t("todos.grouping_label"), heading: true, onSelect: () => {} },
    ...options.map((o): MenuItem => ({
      key: `grouping-${o.v}`,
      label: o.label,
      checked: o.v === grouping,
      radio: true,
      onSelect: () => onChange(o.v),
    })),
  ];
  return (
    <>
      <span data-testid="todos-grouping-menu" data-grouping={grouping} className="relative inline-flex shrink-0">
        <button
          type="button"
          data-testid="todos-grouping-trigger"
          aria-label={`${t("todos.grouping_label")}: ${activeLabel}`}
          aria-haspopup="menu"
          aria-expanded={Boolean(menu.anchor)}
          onClick={menu.open}
          className={cx(
            "touch-hit inline-flex h-8 shrink-0 items-center gap-1 rounded-control bg-inset px-2.5 text-submeta font-medium whitespace-nowrap shadow-hairline transition-colors focus-visible:outline-2 focus-visible:outline-accent",
            grouping !== "status" || Boolean(menu.anchor)
              ? "bg-surface text-ink"
              : "text-ink-2 hover:bg-hover hover:text-ink",
          )}
        >
          <Icon
            name={grouping === "direction" ? "target" : grouping === "folder" ? "folder" : "list"}
            size={12}
            stroke={2}
            className="shrink-0 text-ink-3"
          />
          <span data-testid="todos-grouping-label">{activeLabel}</span>
          <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60" />
        </button>
      </span>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={180} items={items} />}
    </>
  );
}

// ── Filter and sort (#3740) ──────────────────────────────────

/** Beside the search field: the filter as a chip that clears it, and one button whose menu picks the filter (with how
 *  many each shows) and the order inside the sections. Both start as All and Recent activity, the list as it was. */
function TodoListControls({
  filter,
  sort,
  counts,
  todosV2,
  onFilter,
  onSort,
}: {
  filter: TodoListFilter;
  sort: TodoListSort;
  counts: Record<TodoListFilter, number>;
  todosV2?: boolean;
  onFilter: (f: TodoListFilter) => void;
  onSort: (s: TodoListSort) => void;
}) {
  const menu = useMenu();
  const items: MenuItem[] = [
    { key: "show", label: t("todos.filter_show"), heading: true, onSelect: () => {} },
    ...TODO_LIST_FILTERS.map((f): MenuItem => ({ key: `filter-${f}`, label: filterLabel(f), hint: String(counts[f]), checked: f === filter, radio: true, onSelect: () => onFilter(f) })),
    { key: "sort", label: t("todos.sort_by"), heading: true, divider: true, onSelect: () => {} },
    ...TODO_LIST_SORTS.map((s): MenuItem => ({ key: `sort-${s}`, label: sortLabel(s, todosV2), checked: s === sort, radio: true, onSelect: () => onSort(s) })),
  ];
  return (
    <>
      {filter !== "all" && (
        <button
          type="button"
          data-testid="todos-filter-chip"
          aria-label={t("todos.filter_clear", { filter: filterLabel(filter) })}
          onClick={() => onFilter("all")}
          className="touch-hit flex h-7 shrink-0 items-center gap-1 rounded-full bg-accent-tint px-2.5 text-[12px] font-medium whitespace-nowrap text-accent-ink hover:bg-accent-tint/70"
        >
          {filterLabel(filter)}
          <Icon name="x" size={10} stroke={2.4} />
        </button>
      )}
      {/* a dot while the filter or the order is not the default, as iOS fills its mark: the list is not as it was */}
      <span data-testid="todos-filter" data-filter={filter} data-sort={sort} className="relative inline-flex shrink-0">
        <IconButton icon="filter" label={t("todos.filter_label")} onClick={menu.open} active={Boolean(menu.anchor)} />
        {(filter !== "all" || sort !== "recent") && (
          <span data-testid="todos-filter-changed" aria-hidden className="pointer-events-none absolute top-0.5 right-0.5 size-1.5 rounded-full bg-accent" />
        )}
      </span>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={224} items={items} />}
    </>
  );
}

/** What waits on the user outside the active filters, over the sections: Needs you is filtered too, never silently. */
function HiddenWaitingLine({ count, filterLabelText, onShowAll }: { count: number; filterLabelText: string; onShowAll: () => void }) {
  return (
    <div data-testid="todos-hidden-waiting" className="mx-1 mb-1 flex items-center gap-2 rounded-control bg-attention/10 px-2.5 py-2 text-[12px] text-ink-2">
      <span className="size-1.5 shrink-0 rounded-full bg-attention" aria-hidden />
      <span className="min-w-0 flex-1">{t("todos.filter_hidden_waiting", { count, filter: filterLabelText })}</span>
      <button type="button" onClick={onShowAll} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">
        {t("todos.filter_show_all")}
      </button>
    </div>
  );
}

/** One pinned direction's open to-dos (#4352): its name (书记官 for the secretary's group) and the hub's two counts on a
 *  folding title, the to-dos in the tree's order. */
const TodoDirectionSection = memo(function TodoDirectionSection({
  direction,
  title,
  todos,
  views,
  allTodosById,
  sectionOf,
  reorganize,
  slim,
  foldChildren,
  forceOpen,
  mergeTrainByTodo,
  completedCount = 0,
  onReviewCompleted,
  selectedId,
  onSelect,
  onToggleDone,
  onSeen,
  onMenu,
}: {
  direction: Direction;
  title: string;
  todos: readonly Todo[];
  views: ReadonlyMap<string, TodoRowView>;
  allTodosById?: ReadonlyMap<string, Todo>;
  sectionOf?: ReadonlyMap<string, TriageSection>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  foldChildren?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  completedCount?: number;
  onReviewCompleted?: (directionKey: string) => void;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  const holds = todos.some((td) => td.id === selectedId);
  const [storedFolded, toggle] = useFolded(`todos-direction:${direction.id}`, false, { holds });
  const folded = forceOpen ? false : storedFolded;
  const hierarchy = useMemo(
    () => (foldChildren ? nestSectionHierarchy(todos, allTodosById, sectionOf) : undefined),
    [foldChildren, todos, allTodosById, sectionOf],
  );
  const directionKey = direction.secretary ? DONE_UNCATEGORIZED_ID : direction.id;
  // Under todos_v2 (#17938), expanded direction headers omit the lone running arc next to "✓ Done N"
  // because every child row below already displays its own live StatusMark; folded headers keep it when
  // an Agent under the direction is actually running. Legacy mode preserves direction.running verbatim.
  const headerDirection = slim
    ? {
        ...direction,
        running: folded && todos.some((td) => views.get(td.id)?.dotState === "working"),
      }
    : direction;
  const showsDirectionNeeds = headerDirection.counts.needs_you > 0;
  return (
    <div className="mt-1 first:mt-0" data-testid="todo-group" data-group={`direction:${direction.secretary ? "secretary" : direction.id}`}>
      <div className="flex min-w-0 items-center gap-1">
        <button type="button" aria-expanded={!folded} onClick={toggle} className="flex h-7 min-w-0 flex-1 items-center gap-1.5 rounded-control px-2 text-left text-[12px] text-ink-2 hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent [@media(pointer:coarse)]:min-h-11">
          <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
          <Icon name={direction.secretary ? (slim ? "inbox" : "person") : "target"} size={12} stroke={2} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate font-semibold" title={title}>{title}</span>
          {folded && !(slim && showsDirectionNeeds) && <OwnerMarkCount count={ownerCount(todos, views)} />}
          <DirectionCountsText direction={headerDirection} className="px-0.5" />
          <span data-testid="todo-direction-open-count" className="shrink-0 text-submeta text-ink-3 tabular-nums">{todos.length}</span>
        </button>
        {slim && completedCount > 0 && onReviewCompleted && (
          <button
            type="button"
            data-testid="todo-direction-review-done"
            data-direction-id={directionKey}
            aria-label={t("todos.direction_review_done_label", { count: completedCount, direction: title })}
            title={t("todos.direction_review_done_label", { count: completedCount, direction: title })}
            onClick={(e) => {
              e.stopPropagation();
              onReviewCompleted(directionKey);
            }}
            className="touch-hit inline-flex h-6 shrink-0 items-center gap-1 rounded-chip px-1.5 text-submeta whitespace-nowrap text-ink-3 tabular-nums transition-colors hover:bg-hover hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="check" size={10} stroke={2.2} className="shrink-0" />
            <span>{t("todos.direction_done_count", { count: completedCount })}</span>
          </button>
        )}
      </div>
      {!folded && (
        <div className="flex flex-col gap-1 pl-2 pt-0.5">
          {slim && hierarchy
            ? hierarchy.map((entry) => (
                <TodoHierarchyRow
                  key={entry.todo.id}
                  entry={entry}
                  views={views}
                  allTodosById={allTodosById}
                  reorganize={reorganize}
                  slim={slim}
                  hideDirectionBadge={slim}
                  mergeTrainByTodo={mergeTrainByTodo}
                  selectedId={selectedId}
                  onSelect={onSelect}
                  onToggleDone={onToggleDone}
                  onSeen={onSeen}
                  onMenu={onMenu}
                />
              ))
            : todos.map((todo) => (
                <TodoListItem
                  key={todo.id}
                  todo={todo}
                  view={views.get(todo.id)!}
                  selected={selectedId === todo.id}
                  reorganizeSelected={reorganize?.selectedIds.has(todo.id)}
                  onToggleReorganize={reorganize?.onToggle}
                  slim={slim}
                  hideDirectionBadge={slim}
                  parentGoalTitle={todo.part_of ? allTodosById?.get(todo.part_of)?.title : undefined}
                  todosById={slim && todo.wait != null ? allTodosById : undefined}
                  mergeTrainBadge={mergeTrainByTodo?.[todo.id]}
                  onSelect={onSelect}
                  onToggleDone={onToggleDone}
                  onSeen={onSeen}
                  onMenu={onMenu}
                />
              ))}
        </div>
      )}
    </div>
  );
});

// ── Status sections (#3156) ──────────────────────────────────

const SECTION_TONE: Record<TriageSection, string> = {
  waiting: "text-attention",
  can_wait: "text-ink-2",
  working: "text-orange",
  parked: "text-ink-2",
  just_done: "text-green",
  other: "text-ink-2",
  todo: "text-ink-2",
  shelved: "text-ink-3",
  done: "text-ink-3",
  cancelled: "text-ink-3",
};

/** A section's title: agent states share the state names; only a section made entirely of unaccepted deliveries uses
 *  the awaiting-review wording. */
function sectionTitle(section: TriageSection, rules: readonly TriageRule[]): string {
  if (section === "waiting") return stateName("needs_you");
  if (section === "working") return stateName("working");
  if (section === "just_done" && rules.length > 0 && rules.every((rule) => rule === "finished_unseen")) {
    return t("todos.section_awaiting_review");
  }
  if (section === "just_done") return stateName("just_finished");
  return t(`todos.section_${section}`);
}

/** Below an open Done or Cancelled section: cursor-loads older closed rows when it comes into view, with the same
 *  request behind its button where IntersectionObserver is unavailable or a failed page waits to be retried. */
function ClosedHistoryMore({ active, hasMore, loading, error, onLoad }: ClosedHistory & { active: boolean }) {
  const end = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!active || !hasMore || loading || error) return;
    const el = end.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    let asked = false;
    const io = new IntersectionObserver((entries) => {
      if (asked || !entries.some((entry) => entry.isIntersecting)) return;
      asked = true;
      onLoad();
    }, { rootMargin: "160px" });
    io.observe(el);
    return () => io.disconnect();
  }, [active, hasMore, loading, error, onLoad]);
  if (!active || (!hasMore && !loading && !error)) return null;
  return (
    <div ref={end} className="flex flex-col items-center gap-1 px-2.5 py-2" data-testid="todos-closed-history">
      <button
        type="button"
        data-testid="todos-closed-history-more"
        disabled={loading}
        onClick={onLoad}
        className="touch-hit rounded-control px-3 py-1 text-label font-medium text-accent-ink transition-colors hover:bg-hover disabled:text-ink-3"
      >
        {loading ? t("todos.closed_loading") : error ? t("todos.closed_retry") : t("todos.closed_more")}
      </button>
      {error && <span className="max-w-full text-center text-submeta text-ink-3">{error}</span>}
    </div>
  );
}

/** One status section (docs/assistant/todo-status-sop.md): a folding title with its count, a row per group of related
 *  to-dos. Every section starts open but Shelved and Done (#5707). */
const TodoTriageSection = memo(function TodoTriageSection({
  section,
  folded: foldedFirst,
  forceOpen,
  groups,
  count,
  views,
  goalFold,
  todosById,
  reorganize,
  slim,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onRestore,
  onSeen,
  onMenu,
  closedHistory,
}: {
  section: TriageSection;
  /** Whether it starts folded: Shelved and Done (plus Parked under todos_v2). */
  folded: boolean;
  /** Temporary non-persistent override (e.g. while search is active) so matching rows in folded sections stay visible. */
  forceOpen?: boolean;
  groups: TriageGroup[];
  /** To-dos its rows list (a merged row holds several): the number its title shows (#3712, the same on iOS). */
  count: number;
  views: ReadonlyMap<string, TodoRowView>;
  /** Goal folding summary when todos_v2 is active (#14661); undefined otherwise. */
  goalFold?: GoalFoldResult;
  /** Loaded to-dos indexed by ID for resolving parent goal titles on unnested children under todos_v2 (#16939). */
  todosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  /** Under todos_v2 (#14830), compact row and folded-section presentation. */
  slim?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onRestore: (id: string) => void;
  /** Got it on a Just finished row; unset while the hub keeps no seen marks. */
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
  /** Older Done/Cancelled rows beyond the default closed window (#15683). */
  closedHistory?: ClosedHistory;
}) {
  const holds = groups.some(
    (g) =>
      g.members.some((m) => m.id === selectedId) ||
      Boolean(goalFold?.goals.get(g.lead.id)?.children.some((c) => c.todo.id === selectedId)),
  );
  const [storedFolded, toggle] = useFolded(`todos-section:${section}`, foldedFirst, { follow: true, holds });
  const folded = forceOpen ? false : storedFolded;
  const title = sectionTitle(section, groups.flatMap((g) => [...g.triage.values()].map((t) => t.rule)));
  return (
    <section className="mt-1 first:mt-0" data-testid="todo-section" data-section={section} data-count={groups.length} data-todos={count}>
      <button type="button" aria-expanded={!folded} onClick={() => {
        if (folded && closedHistory?.hasMore) closedHistory.onLoad();
        toggle();
      }} className="flex h-8 w-full min-w-0 items-center gap-1.5 rounded-control px-2 text-left text-label hover:bg-hover">
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 text-ink-3 opacity-60 transition-transform" style={{ transform: folded ? "rotate(-90deg)" : "none" }} />
        <span className={cx("shrink-0 truncate font-semibold whitespace-nowrap", !(slim && folded && section === "parked") && "min-w-0 flex-1", SECTION_TONE[section])}>{title}</span>
        {slim && folded && section === "parked" && (
          <span data-testid="todo-section-folded-hint" className="min-w-0 flex-1 truncate text-submeta text-ink-3">
            · {t("todos.parked_folded_hint")}
          </span>
        )}
        {folded && <OwnerMarkCount count={ownerCount(groups.flatMap((g) => g.members), views)} />}
        <span className="shrink-0 text-[11px] text-ink-3 tabular-nums">{count}</span>
      </button>
      {!folded && section === "shelved" && <p className="px-2.5 pb-1 text-[11.5px] text-ink-3">{t("todos.shelved_hint")}</p>}
      {!folded && (
        <div className="flex flex-col gap-1 pt-0.5">
          {groups.map((g) => (
            <TodoTriageRow
              key={g.key}
              group={g}
              views={views}
              goalInfo={goalFold?.goals.get(g.lead.id)}
              surfacedParent={goalFold?.surfacedParent}
              todosById={todosById}
              reorganize={reorganize}
              slim={slim}
              forceOpen={forceOpen}
              mergeTrainByTodo={mergeTrainByTodo}
              selectedId={selectedId}
              onSelect={onSelect}
              onToggleDone={onToggleDone}
              onRestore={onRestore}
              onSeen={onSeen}
              onMenu={onMenu}
            />
          ))}
          {closedHistory && <ClosedHistoryMore active={!folded} {...closedHistory} />}
        </div>
      )}
    </section>
  );
});

/** Keeps the pinned display order of still-present members while appending newly joined members at the end. */
function mergePinnedOrder(pinned: readonly string[], members: readonly Todo[]): string[] {
  const present = new Set(members.map((m) => m.id));
  const out = pinned.filter((id) => present.has(id));
  const seen = new Set(out);
  for (const m of members) if (!seen.has(m.id)) out.push(m.id);
  return out;
}

/** A section's row: the group's lead, and its related to-dos under "N related" (same PR, issue, title or plan). */
function TodoTriageRow({
  group,
  views,
  goalInfo,
  surfacedParent,
  todosById,
  reorganize,
  slim,
  forceOpen,
  mergeTrainByTodo,
  selectedId,
  onSelect,
  onToggleDone,
  onRestore,
  onSeen,
  onMenu,
}: {
  group: TriageGroup;
  views: ReadonlyMap<string, TodoRowView>;
  goalInfo?: GoalSummary;
  surfacedParent?: ReadonlyMap<string, Todo>;
  todosById?: ReadonlyMap<string, Todo>;
  reorganize?: TodoReorganizeSelection;
  slim?: boolean;
  forceOpen?: boolean;
  mergeTrainByTodo?: Readonly<Record<string, MergeTrainTodoBadge>>;
  selectedId: string | undefined;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  onRestore: (id: string) => void;
  onSeen?: (id: string) => void;
  onMenu: TodoRowMenuOpener;
}) {
  // When selection lands on a non-lead member (deep link, click, or a live tick demoting the selected lead),
  // latch the row open so it stays expanded even if that member later becomes lead again (#12417).
  const selectedOtherId = group.members.slice(1).some((m) => m.id === selectedId) ? selectedId : undefined;
  const [opened, setOpened] = useState(selectedOtherId !== undefined);
  const [seenSelectedOtherId, setSeenSelectedOtherId] = useState(selectedOtherId);
  // While expanded, pin member positions so live activity ticks that swap `group.lead` never jump rows under the cursor.
  const [pinnedOrder, setPinnedOrder] = useState<string[] | null>(() => (selectedOtherId !== undefined ? group.members.map((m) => m.id) : null));

  if (selectedOtherId !== seenSelectedOtherId) {
    setSeenSelectedOtherId(selectedOtherId);
    if (selectedOtherId !== undefined && !opened) {
      setOpened(true);
      setPinnedOrder(group.members.map((m) => m.id));
    }
  }

  // Under todos_v2 (#14661), expand folded goal children on demand or when deep-linked directly to a folded child.
  const selectedFoldedChildId = goalInfo?.children.some((c) => c.todo.id === selectedId && !c.blocker) ? selectedId : undefined;
  const [goalExpandedState, setGoalExpanded] = useState(selectedFoldedChildId !== undefined);
  const [seenFoldedChildId, setSeenFoldedChildId] = useState(selectedFoldedChildId);
  if (selectedFoldedChildId !== seenFoldedChildId) {
    setSeenFoldedChildId(selectedFoldedChildId);
    if (selectedFoldedChildId !== undefined && !goalExpandedState) setGoalExpanded(true);
  }
  const goalExpanded = goalExpandedState || Boolean(forceOpen && goalInfo && goalInfo.children.length > 0);
  const toggleGoalExpanded = useCallback(() => setGoalExpanded((v) => !v), []);

  if (opened && pinnedOrder) {
    const nextOrder = mergePinnedOrder(pinnedOrder, group.members);
    if (nextOrder.length !== pinnedOrder.length || nextOrder.some((id, i) => id !== pinnedOrder[i])) {
      setPinnedOrder(nextOrder);
    }
  }

  const displayMembers = useMemo(() => {
    if (!opened || !pinnedOrder) return group.members;
    const byId = new Map(group.members.map((m) => [m.id, m]));
    const ordered: Todo[] = [];
    for (const id of pinnedOrder) {
      const m = byId.get(id);
      if (m) {
        ordered.push(m);
        byId.delete(id);
      }
    }
    for (const m of byId.values()) ordered.push(m);
    return ordered;
  }, [opened, pinnedOrder, group.members]);

  const lead = displayMembers[0] ?? group.lead;
  const others = displayMembers.slice(1);
  const toggleOpen = () => {
    if (opened) {
      setOpened(false);
      setPinnedOrder(null);
    } else {
      setOpened(true);
      setPinnedOrder(group.members.map((m) => m.id));
    }
  };
  const item = (td: Todo, isLead = false) => (
    <TodoListItem
      key={td.id}
      todo={td}
      view={views.get(td.id)!}
      selected={selectedId === td.id}
      reorganizeSelected={reorganize?.selectedIds.has(td.id)}
      onToggleReorganize={reorganize?.onToggle}
      slim={slim}
      todosById={slim && td.wait != null ? todosById : undefined}
      mergeTrainBadge={mergeTrainByTodo?.[td.id]}
      onSelect={onSelect}
      onToggleDone={onToggleDone}
      section={group.triage.get(td.id)?.section}
      onRestore={onRestore}
      onSeen={onSeen}
      onMenu={onMenu}
      goalSummary={
        isLead && goalInfo
          ? {
              done: goalInfo.done,
              total: goalInfo.total,
              blockedCount: goalInfo.blockedCount,
              expanded: goalExpanded,
              onToggle: toggleGoalExpanded,
            }
          : undefined
      }
      parentGoalTitle={
        surfacedParent?.get(td.id)?.title ??
        (slim && td.part_of ? todosById?.get(td.part_of)?.title : undefined)
      }
    />
  );
  return (
    <div data-testid="todo-triage-row" data-id={lead.id} data-group-key={group.key} data-members={displayMembers.length}>
      {item(lead, true)}
      {goalExpanded && goalInfo && goalInfo.children.length > 0 && (
        <div
          data-testid="todo-goal-children"
          data-parent={lead.id}
          className="ml-6 mt-1 flex flex-col gap-1 border-l border-line pl-2"
        >
          {goalInfo.children.map((child) => (
            <TodoListItem
              key={child.todo.id}
              todo={child.todo}
              view={views.get(child.todo.id)!}
              selected={selectedId === child.todo.id}
              reorganizeSelected={reorganize?.selectedIds.has(child.todo.id)}
              onToggleReorganize={reorganize?.onToggle}
              slim={slim}
              todosById={slim && child.todo.wait != null ? todosById : undefined}
              mergeTrainBadge={mergeTrainByTodo?.[child.todo.id]}
              onSelect={onSelect}
              onToggleDone={onToggleDone}
              section={child.section}
              onRestore={onRestore}
              onSeen={onSeen}
              onMenu={onMenu}
            />
          ))}
        </div>
      )}
      {others.length > 0 && (
        <button
          type="button"
          aria-expanded={opened}
          onClick={toggleOpen}
          className="ml-9 flex h-7 items-center gap-1 rounded-control px-1.5 text-[11.5px] whitespace-nowrap text-ink-3 hover:bg-hover hover:text-ink-2"
        >
          <Icon name="chevron" size={10} stroke={2.4} className="transition-transform" style={{ transform: opened ? "none" : "rotate(-90deg)" }} />
          {t("todos.related", { count: others.length })}
          {!opened && <OwnerMarkCount count={ownerCount(others, views)} />}
        </button>
      )}
      {opened && others.length > 0 && <div className="ml-6 flex flex-col gap-1 border-l border-line pl-2">{others.map((m) => item(m))}</div>}
    </div>
  );
}

// ── The badge's mark (#11838) ────────────────────────────────

/** On a row the sidebar's To-dos badge counts (lib/todo-owner-needs.ts): the badge's look (neutral surface with
 *  attention amber, matching SidebarParts BADGE_CLASS.attention) and its words, why it counts in the tooltip and said after them. */
function OwnerMark({ need }: { need: OwnerNeed }) {
  const why = t(`todos.owner_why_${need}`);
  return (
    <span data-testid="todo-owner-mark" data-need={need} title={t("todos.owner_mark_title", { why })} className="inline-flex shrink-0">
      <Tag tone="attention">
        {t("todos.owner_mark")}
        <span className="sr-only">{t("todos.owner_mark_said", { why })}</span>
      </Tag>
    </span>
  );
}

/** On a folded heading (a status section, a folder, a pinned direction, "N related"): how many to-dos under it the badge
 *  counts, so none of them is out of sight (DESIGN_SYSTEM 3.4 "Sessions that need the user"). Nothing at none. */
function OwnerMarkCount({ count }: { count: number }) {
  if (!count) return null;
  return (
    <span data-testid="todo-owner-count" data-count={count} className="inline-flex shrink-0">
      <Tag tone="attention">{t("todos.owner_mark_count", { count })}</Tag>
    </span>
  );
}

/** How many of these the badge counts (their views' `owner`). */
function ownerCount(todos: readonly Todo[], views: ReadonlyMap<string, TodoRowView>): number {
  return todos.reduce((n, td) => n + (views.get(td.id)?.owner ? 1 : 0), 0);
}

// ── Todo List Item ───────────────────────────────────────────

/** What a todo's row draws from its agents and their cards: plain values, so a push that leaves them alone leaves an
 *  equal view and the row skips its render. */
export type TodoRowView = {
  status: TodoStatus;
  dotState: StatusMarkState;
  /** How long since it changed ("3 minutes ago"): here so a push that moves the text still redraws it, as before. */
  age: string;
  /** Its agents not released. */
  activeCount: number;
  /** Whether the most urgent agent's line shows (open, with a session, something to say). */
  urgentLine: boolean;
  /** That line's red lead ("<agent> Needs you<kicker>"), empty unless the agent waits on you. */
  urgentLead: string;
  /** What the agent asks (its card) or does / last said. */
  urgentText: string;
  /** The line says nobody is working on it (#3618): its lead is in the caution color, the reason after it. */
  orphaned: boolean;
  /** One of its agents runs with ultracode on (#12): the Agent list row's mark after its title. */
  ultracode: boolean;
  /** Its status section (sectionOf), in every grouping: its checkbox reads open or done by it (checksAsOpen). */
  section?: TriageSection;
  /** What it waits on while its status is Waiting (#11090, lib/todo-wait-reason.ts waitOf): its label says so. */
  wait?: WaitReason;
  supervisorLabel?: string;
  /** Why the sidebar's To-dos badge counts it (#11838, lib/todo-owner-needs.ts), unset when it does not: its mark. */
  owner?: OwnerNeed;
  /** Under todos_v2 (#14642), the resolved project name when assigned; undefined when unset or todos_v2 is off. */
  projectLabel?: string;
  /** Under todos_v2 (#14830), the resolved direction name when assigned; undefined when unset or todos_v2 is off. */
  directionLabel?: string;
};

const DOT_STATE: Record<TodoStatus, StatusMarkState> = {
  needs_you: "needs_you",
  interrupted: "needs_you",
  usage_limit: "idle",
  unread: "unread",
  working: "working",
  waiting: "working",
  follow_up: "idle",
  done: "offline",
  not_started: "offline",
  failed: "error",
};

/** The view of one todo's row (TodoRowView). Every open row says its latest progress: what its agent asks or does,
 *  else what its agent last reported to its supervisor (#3156). */
export function todoRowView(todo: Todo, lookup: SessionLookup, interactions: Interaction[]): TodoRowView {
  const view = agentRowView(todo, lookup, interactions);
  if (todo.wait != null) return view;
  // Nobody is working on it (#3618): the hub's finding goes ahead of what a stopped agent last said (Interrupted,
  // Follow up; docs/assistant/todos.md). A card that waits for the user still says its question.
  const orphan = view.status !== "needs_you" ? orphanedLine(todo) : undefined;
  if (orphan) {
    view.urgentLine = true;
    view.orphaned = true;
    view.urgentLead = orphan.lead;
    view.urgentText = orphan.reason ? ` · ${orphan.reason}` : "";
    return view;
  }
  if (!view.urgentLine && !todo.done_at) {
    const said = parkedLine(todo) ?? progressLine(todo.supervision);
    if (said) {
      view.urgentLine = true;
      view.urgentText = said;
    }
  }
  return view;
}

/** How long since it or any of its agents last moved (#3156): the time the status sections go by. */
function lastMoved(todo: Todo, lookup: SessionLookup): string {
  const last = lastActivity(todo, lookup);
  return last ? ago(new Date(last).toISOString()) : ago(todo.updated_at || todo.created_at);
}

function agentRowView(todo: Todo, lookup: SessionLookup, interactions: Interaction[]): TodoRowView {
  const status = todoStatus(todo, lookup);
  const urgent = mostUrgentAgent(todo, lookup);
  const activeCount = (todo.agents ?? []).filter((a) => !a.released_at).length;
  const view: TodoRowView = { status, dotState: DOT_STATE[shownStatus(todo, status)], age: lastMoved(todo, lookup), activeCount, urgentLine: false, urgentLead: "", urgentText: "", orphaned: false, ultracode: todoUltracode(todo, lookup), wait: waitOf(todo, status, lookup), supervisorLabel: todoSupervisorLabel(todo, status, lookup) };
  if (todo.wait != null || todo.done_at || !urgent?.session) return view;
  const limit = status === "usage_limit" ? usageLimitLabel(urgent.session) : undefined;
  if (limit) {
    view.urgentLine = true;
    view.urgentText = limit;
    return view;
  }
  const urgentNow = taskNow(urgent.session, foldedState(urgent.session) === "working");
  // its own card, else one of its child sessions' (#5120: their cards wait on its page)
  const urgentIx = urgent.status === "needs_you" ? ownerCard(interactions, urgent.agent, lookup) : undefined;
  // what it waits on, from its card (#4111): the question, the command; not its last words
  const urgentAsk = urgent.status === "needs_you" ? askText(urgentIx) : "";
  if (!urgentAsk && !urgentNow) return view;
  const kicker = urgentIx?.kind === "plan" ? t("todos.kicker_plan") : urgentIx?.kind === "permission" ? t("todos.kicker_permission") : urgentIx?.kind === "screen" ? t("todos.kicker_screen") : urgentIx?.kind === "elicitation" ? t("todos.kicker_elicitation") : t("todos.kicker_question");
  view.urgentLine = true;
  if (urgent.status === "needs_you") view.urgentLead = t("todos.urgent_line", { name: urgent.agent.title || urgent.session.title || "Agent", kicker });
  view.urgentText = urgentAsk || (urgentNow ? (urgentNow.kind === "words" ? plainMarkdown(urgentNow.text) : urgentNow.text) : "");
  return view;
}

/** Every todo's row view by id, with its status section and why the sidebar's badge counts it (`needs`, its own set). */
function todoRowViews(
  todos: Todo[],
  lookup: SessionLookup,
  interactions: Interaction[],
  sections: ReadonlyMap<string, TriageSection>,
  needs: ReadonlyMap<string, OwnerNeed>,
  projectLabel?: (slug: string) => string,
  resolveDirection?: (todo: Todo) => EffectiveDirection | undefined,
): ReadonlyMap<string, TodoRowView> {
  return new Map(
    todos.map((td) => [
      td.id,
      {
        ...todoRowView(td, lookup, interactions),
        section: sections.get(td.id),
        owner: needs.get(td.id),
        projectLabel: projectLabel && td.project ? projectLabel(td.project) : undefined,
        directionLabel: resolveDirection ? resolveDirection(td)?.label : undefined,
      },
    ]),
  );
}

const TONE_CLASS = TODO_TONE_CLASS;

/** Opens a row's menu (#4429) where `at` says, for the to-do the row's checkbox shows open (`open`) or done. */
type TodoRowMenuOpener = (todo: Todo, at: MenuAt, open: boolean) => void;

interface TodoGoalRowControl {
  done: number;
  total: number;
  blockedCount: number;
  expanded: boolean;
  onToggle: () => void;
}

const SLIM_CUE_TONE: Record<SlimCueTone, string> = {
  attention: "text-attention font-medium",
  red: "text-red",
  green: "text-green",
  orange: "text-orange",
  muted: "text-ink-3",
};

function slimMergeTrainBadgeText(badge: MergeTrainTodoBadge): string {
  if (badge.state === "queued" && badge.position > 0) {
    return t("todos.slim_mergetrain_queued", { position: badge.position });
  }
  return mergeTrainBadgeText(badge);
}

const TodoListItem = memo(function TodoListItem({
  todo,
  view,
  selected,
  reorganizeSelected,
  onToggleReorganize,
  slim,
  hideDirectionBadge,
  todosById,
  onSelect,
  onToggleDone,
  section,
  onRestore,
  onSeen,
  onMenu,
  goalSummary,
  parentGoalTitle,
  mergeTrainBadge,
}: {
  todo: Todo;
  view: TodoRowView;
  selected: boolean;
  /** Under todos_v2 (#14758), whether this row is selected in batch reorganize mode. */
  reorganizeSelected?: boolean;
  onToggleReorganize?: (id: string) => void;
  /** Under todos_v2 (#14830), compact 1-line personal / max 2-line task row layout. */
  slim?: boolean;
  /** Under todos_v2 (#17938), omit redundant inline direction tag when rows sit inside a direction group. */
  hideDirectionBadge?: boolean;
  /** Optional lookup map passed for waiting slim rows so raw `todo_...` wait targets resolve cleanly. */
  todosById?: ReadonlyMap<string, Todo>;
  onSelect: (id: string) => void;
  onToggleDone: (todo: Todo, open?: boolean) => void;
  /** Its status section (#3156): a PR to merge shows its link, a shelved one its Restore, a Just finished one Got it. */
  section?: TriageSection;
  onRestore?: (id: string) => void;
  /** Got it (#5707), on a row in Just finished (`section`, else the view's). */
  onSeen?: (id: string) => void;
  onMenu?: TodoRowMenuOpener;
  /** Under todos_v2 (#14661), compact child-task progress & inline expand toggle on a top-level parent goal row. */
  goalSummary?: TodoGoalRowControl;
  /** Under todos_v2 (#14661), parent goal title shown on a surfaced `needs_you` child blocker. */
  parentGoalTitle?: string;
  /** Under todos_v2 (#16433), non-coercive same-repo merge-train queue position badge. */
  mergeTrainBadge?: MergeTrainTodoBadge;
}) {
  const { status, dotState, activeCount } = view;
  const effectiveSection = section ?? view.section;
  const parkedRow = effectiveSection === "parked";
  // the PR it waits on: its current one, or an earlier one still open (#7935)
  const legacyMerges = todo.wait == null && parkedRow ? openMergePRs(todo, Date.now()) : [];
  const openPR = todo.wait?.kind === "pr_merge" || legacyMerges.length > 0;
  // its state word and tone; a waiting one's say what it waits on, attention only on the owner (#11090)
  const repoGateLook = slim ? repoGatePRLook : undefined;
  const look = todoLook(todo, status, view.wait, undefined, undefined, repoGateLook);
  const hasRestStatus = todo.wait != null || Boolean(todoRestLook(todo, status, undefined, repoGateLook));
  // its steps as the hub counts them (#11858, lib/todo-steps.ts): in place of Not started, or after its Agent count
  const steps = goalSummary ? undefined : stepsWords(todo, status);
  const held = heldDelivery(todo);
  const responsible = responsibleOf(todo);
  const thread = useStore((s) => todoThreadsOn(s.features)) ? boundThread(todo) : undefined;
  // a failed start still waiting on the owner reads open, not done, with why it did not start (#3713), in every grouping
  const open = checksAsOpen(todo, effectiveSection);
  const completeLabel = todo.kind === "concern" ? t("todos.report_concern_action") : t("todos.complete_todo");
  const failedOpen = open && Boolean(todo.start_error);
  // Its menu (#4429): a right click opens it at the pointer, the menu key and Shift+F10 on the row
  const menu = onMenu ? contextMenuProps((at) => onMenu(todo, at, open)) : undefined;
  const reorganizeRegistry = useContext(ReorganizeVisibilityContext);
  useLayoutEffect(() => {
    if (!onToggleReorganize || !reorganizeRegistry) return;
    return reorganizeRegistry.register(todo.id);
  }, [onToggleReorganize, reorganizeRegistry, todo.id]);

  if (slim) {
    const due = todoDueText(todo);
    const overdue = isOverdue(todo);
    const highPriority = todo.priority === "high" && !todo.done_at;
    const remind = Boolean(todo.remind_at && !todo.reminded_at && !todo.done_at);
    const childSummary = todo.child_summary && todo.child_summary.total > 0 ? todo.child_summary : undefined;
    const personalSlim = isPersonalSlimRow(todo, {
      hasGoalSummary: Boolean(goalSummary) || Boolean(childSummary) || Boolean(mergeTrainBadge),
      hasParentGoal: Boolean(parentGoalTitle),
      effectiveSection,
    });

    if (personalSlim) {
      return (
        <div
          data-todo={todo.id}
          data-todo-row-layout="personal-slim"
          onClick={(e) => {
            if ((e.target as HTMLElement).closest("button, a, input, select, textarea, summary")) return;
            onSelect(todo.id);
          }}
          onContextMenu={menu && ((e) => {
            if (!(e.target as HTMLElement).closest("a[href]")) menu.onContextMenu(e);
          })}
          onKeyDown={(e) => {
            menu?.onKeyDown(e);
          }}
          className={cx(
            "group/item relative flex cursor-pointer items-center gap-2 rounded-control px-2.5 py-2 transition-colors",
            selected ? "bg-accent-tint/70" : "hover:bg-hover",
          )}
        >
          {onToggleReorganize && (
            <input
              type="checkbox"
              data-testid="todo-reorganize-checkbox"
              data-todo-id={todo.id}
              aria-label={t("todos.reorganize_select_item", { title: todo.title })}
              checked={Boolean(reorganizeSelected)}
              onClick={(e) => e.stopPropagation()}
              onKeyDown={(e) => e.stopPropagation()}
              onChange={() => onToggleReorganize(todo.id)}
              className="relative z-10 size-4 shrink-0 cursor-pointer accent-accent"
            />
          )}
          <button
            type="button"
            aria-label={open ? completeLabel : t("todos.reopen_todo")}
            onClick={(e) => {
              e.stopPropagation();
              onToggleDone(todo, open);
            }}
            className={cx(
              "touch-hit relative z-10 flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors",
              !open
                ? "border-accent-ink bg-accent-ink text-surface"
                : "border-line-strong text-transparent hover:border-accent-ink hover:text-accent-ink",
            )}
          >
            <Icon name="check" size={10} stroke={2.6} />
          </button>
          <button
            type="button"
            data-testid="todo-row-open"
            aria-label={todo.title}
            aria-current={selected ? "true" : undefined}
            onClick={() => onSelect(todo.id)}
            className="absolute inset-0 cursor-pointer rounded-[inherit] focus-visible:outline-2 focus-visible:outline-accent"
          />
          <span className="flex min-w-0 flex-1 items-center gap-1.5">
            <span
              title={todo.title}
              className={cx(
                "truncate text-meta font-medium text-ink",
                !open && "font-normal text-ink-3",
                strikesThrough(todo, open) && "line-through",
              )}
              data-testid="todo-title"
            >
              {todo.title}
            </span>
            {!hideDirectionBadge && view.directionLabel && (
              <span
                data-testid="todo-direction-tag"
                className="max-w-28 shrink-0 truncate rounded-chip bg-field px-1.5 py-0.5 text-submeta text-ink-2"
              >
                {view.directionLabel}
              </span>
            )}
            {view.projectLabel && (
              <span
                data-testid="todo-project-tag"
                title={view.projectLabel}
                className="max-w-24 shrink-0 truncate rounded-chip bg-field px-1.5 py-0.5 text-submeta text-ink-3"
              >
                {view.projectLabel}
              </span>
            )}
          </span>
          <span className="flex shrink-0 items-center gap-1.5 text-submeta text-ink-3 tabular-nums">
            {highPriority && (
              <span
                data-testid="todo-priority-subtle"
                role="img"
                aria-label={t("todos.priority_high")}
                title={t("todos.priority_high")}
                className="inline-flex shrink-0 items-center text-ink-3"
              >
                <Icon name="flag" size={10} stroke={2} />
              </span>
            )}
            {due && (
              <span data-testid="todo-due-compact" className={cx("whitespace-nowrap", overdue && "text-red")}>
                {due}
              </span>
            )}
            {remind && todo.remind_at && (
              <span
                role="img"
                aria-label={t("todos.reminder_at", { when: formatDate(todo.remind_at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) })}
                className="inline-flex shrink-0"
              >
                <Icon name="bell" size={11} stroke={2} />
              </span>
            )}
            {effectiveSection === "just_done" && seenCanFile(todo) && !todo.view?.seen && onSeen && (
              <span className="relative z-10">
                <SeenButton onClick={() => onSeen(todo.id)} />
              </span>
            )}
            {onMenu && (
              <button
                type="button"
                data-testid="todo-row-menu-btn"
                aria-label={t("todos.more_options")}
                aria-haspopup="menu"
                title={t("todos.more_options")}
                onClick={(e) => {
                  e.stopPropagation();
                  onMenu(todo, { anchor: e.currentTarget }, open);
                }}
                className="touch-hit relative z-10 flex h-6 w-0 max-w-0 shrink-0 pointer-events-none items-center justify-center rounded-chip text-ink-3 opacity-0 transition-all hover:bg-hover hover:text-ink focus-visible:w-6 focus-visible:max-w-6 focus-visible:pointer-events-auto focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-accent group-hover/item:w-6 group-hover/item:max-w-6 group-hover/item:pointer-events-auto group-hover/item:opacity-100 group-focus-within/item:w-6 group-focus-within/item:max-w-6 group-focus-within/item:pointer-events-auto group-focus-within/item:opacity-100 [@media(hover:none)]:w-6 [@media(hover:none)]:max-w-6 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100"
              >
                <Icon name="more" size={13} stroke={2} />
              </button>
            )}
          </span>
        </div>
      );
    }

    const pr = prLink(todo.pr_status?.url ?? todo.pr_url);
    const hasLine1PR = Boolean(!goalSummary && !childSummary && pr);
    const activeAsk = openAsk(todo);
    const repoCount = repoCountOf(todo);
    const showLine1Overdue = Boolean(due && overdue && open);
    const cue = slimSecondaryCue(todo, view, {
      effectiveSection,
      failedOpen,
      held,
      due,
      overdue,
      hideOverdueDue: showLine1Overdue,
      line1PrText: hasLine1PR ? pr?.text : undefined,
      todosById,
    });
    const rowRepoGate = shouldShowRowRepoGate(todo.repo_gate, {
      effectiveSection,
      hasOpenAsk: Boolean(activeAsk),
      askOutcome: activeAsk?.outcome,
      done: Boolean(todo.done_at),
      hasLine1PR,
      hasActiveDeliveryPR: Boolean(pr || todo.repo_gate?.blocking_pr?.trim()),
      hasExecutionFailure: failedOpen,
      cueText: cue?.text,
    })
      ? todo.repo_gate
      : undefined;
    const rowRepoGateText = rowRepoGate ? formatRowRepoGate(rowRepoGate, { hasLine1PR }) : undefined;
    const rowRepoGateTitle = rowRepoGate ? formatRowRepoGateTitle(rowRepoGate) : undefined;
    const rowRepoGateToneClass: Record<RepoGateTone, string> = {
      green: "text-green font-medium",
      red: "text-red font-medium",
      orange: "text-orange font-medium",
      muted: "text-ink-3",
    };
    const showSeenAction = effectiveSection === "just_done" && seenCanFile(todo) && !todo.view?.seen && Boolean(onSeen);
    const showRestoreAction = section === "shelved" && Boolean(onRestore);
    const line2Budget = selectSlimLine2Badges(
      {
        goalBlocked: Boolean(goalSummary && goalSummary.blockedCount > 0),
        childNeedsYou: Boolean(!goalSummary && childSummary && childSummary.needs_you > 0),
        repoGate: Boolean(rowRepoGate && rowRepoGateText),
        mergeTrain: Boolean(mergeTrainBadge),
        parentGoal: Boolean(parentGoalTitle),
        childWorking: Boolean(childSummary && childSummary.working > 0),
        direction: !hideDirectionBadge && Boolean(view.directionLabel),
        project: Boolean(view.projectLabel),
        repoCount: Boolean(!rowRepoGate && repoCount > 0),
      },
      { hasCue: Boolean(cue), hasAction: showSeenAction || showRestoreAction },
    );
    const badgeMaxClass = cue ? "max-w-[42%]" : "max-w-[55%]";
    const renderLine2Badge = (kind: SlimLine2BadgeKind): ReactNode => {
      switch (kind) {
        case "parent_goal":
          return parentGoalTitle ? (
            <span key="parent_goal" data-testid="todo-parent-goal" className={cx("inline-flex min-w-0 shrink items-center gap-1 truncate", badgeMaxClass)}>
              <Icon name="layers" size={11} stroke={2} className="shrink-0" />
              <span className="truncate">{t("todos.goal_parent_hint", { title: parentGoalTitle })}</span>
            </span>
          ) : null;
        case "goal_blocked":
          return goalSummary && goalSummary.blockedCount > 0 ? (
            <span key="goal_blocked" data-testid="todo-goal-blocked" className={cx("shrink-0 truncate whitespace-nowrap font-medium text-attention", badgeMaxClass)}>
              {t("todos.goal_blocked", { count: goalSummary.blockedCount })}
            </span>
          ) : null;
        case "child_needs_you":
          return !goalSummary && childSummary && childSummary.needs_you > 0 ? (
            <span key="child_needs_you" data-testid="todo-child-summary-needs-you" className={cx("shrink-0 truncate whitespace-nowrap font-medium text-attention", badgeMaxClass)}>
              {t("todos.goal_blocked", { count: childSummary.needs_you })}
            </span>
          ) : null;
        case "child_working":
          return childSummary && childSummary.working > 0 ? (
            <span key="child_working" data-testid="todo-child-summary-working" className={cx("shrink-0 truncate whitespace-nowrap text-ink-2 tabular-nums", badgeMaxClass)}>
              {t("todos.child_summary_working", { count: childSummary.working })}
            </span>
          ) : null;
        case "mergetrain":
          return mergeTrainBadge ? (
            <span
              key="mergetrain"
              data-testid="todo-mergetrain-badge"
              data-mergetrain-state={mergeTrainBadge.state}
              data-mergetrain-position={mergeTrainBadge.position}
              title={mergeTrainBadge.repo_key}
              className={cx(
                "shrink-0 truncate rounded-chip px-1.5 text-submeta font-medium whitespace-nowrap tabular-nums",
                badgeMaxClass,
                mergeTrainBadge.state === "escalated"
                  ? "bg-field text-attention shadow-hairline"
                  : "bg-field text-ink-2",
              )}
            >
              {slimMergeTrainBadgeText(mergeTrainBadge)}
            </span>
          ) : null;
        case "direction":
          return !hideDirectionBadge && view.directionLabel ? (
            <span key="direction" data-testid="todo-direction-tag" className={cx("max-w-28 shrink-0 truncate text-ink-2", cue && "max-w-[42%]")}>
              {view.directionLabel}
            </span>
          ) : null;
        case "project":
          return view.projectLabel ? (
            <span key="project" data-testid="todo-project-tag" className={cx("max-w-24 shrink-0 truncate rounded-chip bg-field px-1.5 text-ink-3", cue && "max-w-[42%]")}>
              {view.projectLabel}
            </span>
          ) : null;
        case "repo_gate":
          return rowRepoGate && rowRepoGateText ? (
            <span
              key="repo_gate"
              data-testid="todo-row-repo-gate"
              data-gate-state={rowRepoGate.state}
              title={rowRepoGateTitle}
              className={cx("shrink-0 truncate whitespace-nowrap tabular-nums", cue ? "max-w-[42%]" : "max-w-44", rowRepoGateToneClass[repoGateTone(rowRepoGate.state)])}
            >
              {rowRepoGateText}
            </span>
          ) : null;
        case "repo_count":
          return repoCount > 0 ? (
            <span key="repo_count" data-testid="todo-repo-count" className="shrink-0 whitespace-nowrap tabular-nums">
              {t("todos.slim_repo_count", { count: repoCount })}
            </span>
          ) : null;
      }
    };
    const hasLine2 = Boolean(
      line2Budget.shown.length > 0 ||
      cue ||
      showSeenAction ||
      showRestoreAction,
    );

    return (
      <div
        data-todo={todo.id}
        data-todo-row-layout="task-slim"
        onClick={(e) => {
          if ((e.target as HTMLElement).closest("button, a, input, select, textarea, summary")) return;
          onSelect(todo.id);
        }}
        onContextMenu={menu && ((e) => {
          if (!(e.target as HTMLElement).closest("a[href]")) menu.onContextMenu(e);
        })}
        onKeyDown={(e) => {
          menu?.onKeyDown(e);
        }}
        className={cx(
          "group/item relative flex cursor-pointer gap-2 rounded-control px-2.5 py-2 transition-colors",
          selected ? "bg-accent-tint/70" : "hover:bg-hover",
        )}
      >
        {onToggleReorganize && (
          <input
            type="checkbox"
            data-testid="todo-reorganize-checkbox"
            data-todo-id={todo.id}
            aria-label={t("todos.reorganize_select_item", { title: todo.title })}
            checked={Boolean(reorganizeSelected)}
            onClick={(e) => e.stopPropagation()}
            onKeyDown={(e) => e.stopPropagation()}
            onChange={() => onToggleReorganize(todo.id)}
            className="relative z-10 mt-0.5 size-4 shrink-0 cursor-pointer accent-accent"
          />
        )}
        <button
          type="button"
          aria-label={open ? completeLabel : t("todos.reopen_todo")}
          onClick={(e) => {
            e.stopPropagation();
            onToggleDone(todo, open);
          }}
          className={cx(
            "touch-hit relative z-10 mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors",
            !open
              ? "border-accent-ink bg-accent-ink text-surface"
              : "border-line-strong text-transparent hover:border-accent-ink hover:text-accent-ink",
          )}
        >
          <Icon name="check" size={10} stroke={2.6} />
        </button>
        <button
          type="button"
          data-testid="todo-row-open"
          aria-label={todo.title}
          aria-current={selected ? "true" : undefined}
          onClick={() => onSelect(todo.id)}
          className="absolute inset-0 cursor-pointer rounded-[inherit] focus-visible:outline-2 focus-visible:outline-accent"
        />

        <div className="min-w-0 flex-1">
          {/* Line 1: status dot + truncated title + compact right anchor */}
          <div className="flex min-w-0 items-center gap-1.5" data-testid="todo-slim-line1">
            {open && <StatusMark state={dotState} size="sm" />}
            <span
              title={todo.title}
              className={cx(
                "min-w-0 flex-1 truncate text-meta font-semibold text-ink",
                !view.ultracode && !open && "font-normal text-ink-3",
                !view.ultracode && strikesThrough(todo, open) && "line-through",
              )}
              data-testid="todo-title"
            >
              {todo.title}
            </span>
            {view.ultracode && <UltraMark size={11} />}
            <span className="flex shrink-0 items-center gap-1.5 text-submeta text-ink-3 tabular-nums">
              {highPriority && (
                <span
                  data-testid="todo-priority-subtle"
                  role="img"
                  aria-label={t("todos.priority_high")}
                  title={t("todos.priority_high")}
                  className="inline-flex shrink-0 items-center text-ink-3"
                >
                  <Icon name="flag" size={10} stroke={2} />
                </span>
              )}
              {showLine1Overdue && (
                <span data-testid="todo-due-compact" className="whitespace-nowrap font-medium text-red" title={t("todos.was_due", { when: due! })}>
                  {due}
                </span>
              )}
              {goalSummary ? (
                <button
                  type="button"
                  data-testid="todo-goal-toggle"
                  aria-expanded={goalSummary.expanded}
                  aria-label={t(goalSummary.expanded ? "todos.goal_collapse" : "todos.goal_expand", {
                    title: todo.title,
                    done: goalSummary.done,
                    total: goalSummary.total,
                  })}
                  onClick={(e) => {
                    e.stopPropagation();
                    goalSummary.onToggle();
                  }}
                  className="touch-hit relative z-10 inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-field px-1.5 text-submeta font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <Icon
                    name="chevron"
                    size={10}
                    stroke={2.4}
                    className="shrink-0 opacity-70 transition-transform"
                    style={{ transform: goalSummary.expanded ? "none" : "rotate(-90deg)" }}
                  />
                  <span data-testid="todo-goal-progress">{t("todos.goal_progress", { done: goalSummary.done, total: goalSummary.total })}</span>
                </button>
              ) : childSummary ? (
                <span
                  data-testid="todo-child-summary-badge"
                  className="inline-flex h-5 shrink-0 items-center rounded-full bg-field px-1.5 text-submeta font-medium whitespace-nowrap text-ink-2 tabular-nums"
                >
                  {t("todos.goal_progress", { done: childSummary.done, total: childSummary.total })}
                </span>
              ) : pr ? (
                <span data-testid="todo-slim-pr" className="whitespace-nowrap font-medium text-ink-2">
                  {pr.text}
                </span>
              ) : (
                <span className="whitespace-nowrap" data-testid="todo-age">
                  {view.age}
                </span>
              )}
              {onMenu && (
                <button
                  type="button"
                  data-testid="todo-row-menu-btn"
                  aria-label={t("todos.more_options")}
                  aria-haspopup="menu"
                  title={t("todos.more_options")}
                  onClick={(e) => {
                    e.stopPropagation();
                    onMenu(todo, { anchor: e.currentTarget }, open);
                  }}
                  className="touch-hit relative z-10 flex h-6 w-0 max-w-0 shrink-0 pointer-events-none items-center justify-center rounded-chip text-ink-3 opacity-0 transition-all hover:bg-hover hover:text-ink focus-visible:w-6 focus-visible:max-w-6 focus-visible:pointer-events-auto focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-accent group-hover/item:w-6 group-hover/item:max-w-6 group-hover/item:pointer-events-auto group-hover/item:opacity-100 group-focus-within/item:w-6 group-focus-within/item:max-w-6 group-focus-within/item:pointer-events-auto group-focus-within/item:opacity-100 [@media(hover:none)]:w-6 [@media(hover:none)]:max-w-6 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100"
                >
                  <Icon name="more" size={13} stroke={2} />
                </button>
              )}
            </span>
          </div>

          {/* Line 2: budgeted metadata badges + guaranteed readable wait/decision cue (#17696) */}
          {hasLine2 && (
            <div
              className="mt-1 flex min-w-0 items-center gap-1.5 text-submeta text-ink-3"
              data-testid="todo-slim-line2"
              data-badge-count={line2Budget.shown.length}
              data-omitted-badges={line2Budget.omittedCount || undefined}
            >
              {line2Budget.shown.map(renderLine2Badge)}
              {cue && (
                <span
                  data-testid={cue.testId}
                  data-ask={cue.askOutcome}
                  title={cue.text}
                  className={cx("min-w-0 flex-1 truncate", SLIM_CUE_TONE[cue.tone])}
                >
                  {cue.text}
                </span>
              )}
              {showSeenAction && onSeen && (
                <span className="relative z-10 ml-auto shrink-0">
                  <SeenButton onClick={() => onSeen(todo.id)} />
                </span>
              )}
              {showRestoreAction && onRestore && (
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    onRestore(todo.id);
                  }}
                  className="touch-hit relative z-10 ml-auto shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline"
                >
                  {t("todos.restore")}
                </button>
              )}
            </div>
          )}
        </div>
      </div>
    );
  }

  return (
    <div
      data-todo={todo.id}
      onClick={(e) => {
        if ((e.target as HTMLElement).closest("button, a, input, select, textarea, summary")) return;
        onSelect(todo.id);
      }}
      // a right click on its PR link keeps the browser's menu (Copy link, open in a new tab)
      onContextMenu={menu && ((e) => {
        if (!(e.target as HTMLElement).closest("a[href]")) menu.onContextMenu(e);
      })}
      // Shift+F10 / ContextMenu key opens the row's menu
      onKeyDown={(e) => {
        menu?.onKeyDown(e);
      }}
      className={cx(
        "group/item relative flex cursor-pointer gap-2.5 rounded-control p-2.5 transition-colors",
        selected ? "bg-accent-tint/70" : "hover:bg-hover",
      )}
    >
      {/* Batch reorganize selection checkbox under todos_v2 (#14758) */}
      {onToggleReorganize && (
        <input
          type="checkbox"
          data-testid="todo-reorganize-checkbox"
          data-todo-id={todo.id}
          aria-label={t("todos.reorganize_select_item", { title: todo.title })}
          checked={Boolean(reorganizeSelected)}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={(e) => e.stopPropagation()}
          onChange={() => onToggleReorganize(todo.id)}
          className="relative z-10 mt-0.5 size-4 shrink-0 cursor-pointer accent-accent"
        />
      )}
      {/* Checkbox button: touch-hit makes the 16px circle a 44px target on touch, its own (no row underneath) */}
      <button
        type="button"
        aria-label={open ? completeLabel : t("todos.reopen_todo")}
        onClick={(e) => {
          e.stopPropagation();
          onToggleDone(todo, open);
        }}
        className={cx(
          "touch-hit relative z-10 mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors",
          !open
            ? "border-accent-ink bg-accent-ink text-surface"
            : "border-line-strong hover:border-accent-ink hover:text-accent-ink text-transparent",
        )}
      >
        <Icon name="check" size={10} stroke={2.6} />
      </button>
      <button
        type="button"
        data-testid="todo-row-open"
        aria-label={todo.title}
        aria-current={selected ? "true" : undefined}
        onClick={() => onSelect(todo.id)}
        className="absolute inset-0 cursor-pointer rounded-[inherit] focus-visible:outline-2 focus-visible:outline-accent"
      />

      {/* Body */}
      <div className="min-w-0 flex-1">
        <div className="flex items-baseline justify-between gap-2">
          {view.ultracode || todo.kind === "concern" || view.owner || view.projectLabel ? (
            <span className="flex min-w-0 items-center gap-1">
              <span title={todo.title} className={cx("truncate text-[13.5px] font-semibold text-ink", !view.ultracode && !open && "text-ink-3 font-normal", !view.ultracode && strikesThrough(todo, open) && "line-through")} data-testid="todo-title">{todo.title}</span>
              {view.ultracode && <UltraMark size={11} />}
              {todo.kind === "concern" && <Tag><span data-testid="todo-concern">{t("todos.concern")}</span></Tag>}
              {view.projectLabel && <Tag><span data-testid="todo-project-tag">{view.projectLabel}</span></Tag>}
              {view.owner && <OwnerMark need={view.owner} />}
            </span>
          ) : (
            <span title={todo.title} className={cx("truncate text-[13.5px] font-semibold text-ink", !open && "text-ink-3 font-normal", strikesThrough(todo, open) && "line-through")} data-testid="todo-title">
              {todo.title}
            </span>
          )}
          <span className="flex shrink-0 items-center gap-1.5 text-[11px] text-ink-3" data-testid="todo-age">
            {thread && (
              <span data-testid="todo-thread-mark" role="img" aria-label={t("todos.thread_mark")} title={threadLine(thread)} className="inline-flex">
                <Icon name="chat" size={12} stroke={2} />
              </span>
            )}
            {view.age}
          </span>
        </div>

        {/* Surfaced blocker parent goal context under todos_v2 (#14661) */}
        {parentGoalTitle && (
          <div className="mt-0.5 flex min-w-0 items-center gap-1 text-xs text-ink-3" data-testid="todo-parent-goal">
            <Icon name="layers" size={11} stroke={2} className="shrink-0" />
            <span className="truncate">{t("todos.goal_parent_hint", { title: parentGoalTitle })}</span>
          </div>
        )}

        {/* Parent goal progress & accessible inline fold toggle under todos_v2 (#14661) */}
        {goalSummary && (
          <div className="mt-1 flex flex-wrap items-center gap-1.5" data-testid="todo-goal-summary">
            <button
              type="button"
              data-testid="todo-goal-toggle"
              aria-expanded={goalSummary.expanded}
              aria-label={t(goalSummary.expanded ? "todos.goal_collapse" : "todos.goal_expand", {
                title: todo.title,
                done: goalSummary.done,
                total: goalSummary.total,
              })}
              onClick={(e) => {
                e.stopPropagation();
                goalSummary.onToggle();
              }}
              className="touch-hit relative z-10 inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-field px-2 text-xs font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
            >
              <Icon
                name="chevron"
                size={10}
                stroke={2.4}
                className="shrink-0 opacity-70 transition-transform"
                style={{ transform: goalSummary.expanded ? "none" : "rotate(-90deg)" }}
              />
              <span data-testid="todo-goal-progress">{t("todos.goal_progress", { done: goalSummary.done, total: goalSummary.total })}</span>
            </button>
            {goalSummary.blockedCount > 0 && (
              <span data-testid="todo-goal-blocked" className="inline-flex shrink-0">
                <Tag tone="attention">{t("todos.goal_blocked", { count: goalSummary.blockedCount })}</Tag>
              </span>
            )}
          </div>
        )}

        {/* Status Line (parked rows collapse to title + concise TaskWaitInfo summary line) */}
        {!parkedRow && (
          <div className="mt-1 flex min-w-0 items-center gap-1.5 text-[12px]" data-testid="todo-status-line">
            {open && <StatusMark state={dotState} size="sm" />}
            <span className={cx("shrink-0 whitespace-nowrap font-medium", TONE_CLASS[look.tone])} data-testid="todo-status">{steps?.label ?? view.supervisorLabel ?? look.label}</span>
            {!todo.done_at && activeCount > 0 && (
              <>
                <span className="text-ink-3">·</span>
                <span className="text-ink-3">{t("todos.agent_count", { count: activeCount })}</span>
              </>
            )}
            {steps?.after && (
              <>
                <span className="text-ink-3">·</span>
                <span className="shrink-0 whitespace-nowrap text-ink-3" data-testid="todo-steps">{steps.after}</span>
              </>
            )}
            {responsible && (
              <>
                <span className="text-ink-3">·</span>
                <span
                  data-testid="todo-responsible"
                  data-kind={responsible.kind}
                  title={t("todos.responsible_label", { name: responsible.name })}
                  className="inline-flex min-w-0 items-center gap-1 truncate text-ink-2"
                >
                  <Icon name={responsible.kind === "person" ? "person" : "terminal"} size={11} stroke={2} className="shrink-0 text-ink-3" />
                  <span className="truncate">{responsible.name}</span>
                </span>
              </>
            )}
            {/* its steps were handed out: what is next once they are all closed, else nothing about handing it over */}
            {!todo.done_at && activeCount === 0 && (steps?.tail !== undefined ? (
              steps.tail && <span className="truncate text-ink-3" data-testid="todo-steps-next">· {steps.tail}</span>
            ) : !responsible && !hasRestStatus ? (
              <span className="truncate text-ink-3">· {t("todos.not_handed")}</span>
            ) : null)}
            {(section ?? view.section) === "just_done" && seenCanFile(todo) && !todo.view?.seen && onSeen ? (
              <span className="relative z-10 ml-auto flex shrink-0 items-center gap-1.5">
                {!todo.done_at && <ReviewBadge todo={todo} />}
                <SeenButton onClick={() => onSeen(todo.id)} />
              </span>
            ) : (
              !todo.done_at && <ReviewBadge todo={todo} className="ml-auto" />
            )}
          </div>
        )}

        {/* What it waits on from the user, with the one tap that answers it (#2056) */}
        <div className="relative z-10">
          <TodoAskLine todo={todo} className="mt-1" />
        </div>

        {/* Due date, a reminder still to push, high priority (#1683) */}
        <TodoPlanLine todo={todo} />
        {(todo.wait != null || parkedRow) && <div className="relative z-10 mt-1" data-testid={openPR ? "todo-pr-line" : undefined}><TaskWaitInfo todo={todo} merges={legacyMerges} /></div>}

        {/* Why its agent did not start, while it waits on the owner (DESIGN_SYSTEM 5.6: what failed, in red) */}
        {failedOpen && <div className="mt-1 truncate text-[11.5px] text-red" data-testid="todo-start-failed">{t("todos.start_failed", { error: todo.start_error ?? "" })}</div>}

        {/* Why it was cancelled, or why the legacy hub auto-closed it */}
        {isCancelled(todo) && cancellationReason(todo) && (
          <div className="mt-1 truncate text-xs text-ink-3" data-testid="todo-cancelled-reason">{cancellationReason(todo)}</div>
        )}
        {isAutoDone(todo) && todo.done_reason && (
          <div className="mt-1 truncate text-[11.5px] text-ink-3">{todo.done_reason}</div>
        )}

        {/* Where its finished work is held short of live */}
        {held && (
          <div className="mt-1 truncate text-[11.5px] text-ink-3">
            <span className="font-medium text-orange">{t(`todos.delivery_${held.state}`)}</span>
            {held.gate && <> · {t("todos.delivery_gate", { gate: held.gate })}</>}
            {held.unblock && ["user", "agent", "other", "supervisor"].includes(held.unblock) && <> · {t(`todos.unblock_${held.unblock}`)}</>}
          </div>
        )}

        {/* Most Urgent Agent Line */}
        {view.urgentLine && !parkedRow && todo.wait == null && (
          <div className="mt-1 truncate text-[11.5px] text-ink-3" data-orphaned={view.orphaned || undefined}>
            {view.urgentLead && <span className={cx("font-medium", view.orphaned ? "text-orange" : "text-attention")}>{view.urgentLead}</span>}
            {view.urgentText}
          </div>
        )}

        {/* Shelved: one tap brings it back (#3156); nothing is deleted */}
        {section === "shelved" && onRestore && (
          <div className="relative z-10 mt-1.5" onClick={(e) => e.stopPropagation()}>
            <Button tone="secondary" icon="undo" onClick={() => onRestore(todo.id)} className="h-7 text-[12px] whitespace-nowrap">
              {t("todos.restore")}
            </Button>
          </div>
        )}
      </div>
    </div>
  );
});

/** Got it on an ordinary, unsupervised Delivered · awaiting review row (#5707): files it under Done at once. A small
 * capsule at the end of the status line, under the time (#6578), so the row is as tall as any other: its 20 px hang
 * over the 18 px line (the negative margin keeps them out of the line's height), and `touch-hit` gives a finger 44 px.
 * Its press stays its own and never opens the row. Supervised work and unaccepted deliveries get no such receipt. */
function SeenButton({ onClick }: { onClick: () => void }) {
  return (
    <button
      type="button"
      data-testid="todo-seen"
      onClick={(e) => {
        e.stopPropagation();
        onClick();
      }}
      className="touch-hit -my-1 inline-flex h-5 shrink-0 items-center gap-1 rounded-full bg-surface px-2 text-[11.5px] font-medium whitespace-nowrap text-ink-2 shadow-btn transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
    >
      <Icon name="check" size={11} stroke={2.2} />
      {t("todos.seen")}
    </button>
  );
}

/** A to-do's due date, a reminder still to push and high priority under its status (#1683); nothing without them. */
function TodoPlanLine({ todo }: { todo: Todo }) {
  const due = todoDueText(todo);
  const remind = Boolean(todo.remind_at && !todo.reminded_at && !todo.done_at);
  const high = todo.priority === "high" && !todo.done_at;
  if (!due && !remind && !high) return null;
  const overdue = isOverdue(todo);
  return (
    <div className="mt-1 flex min-w-0 items-center gap-1.5 text-[11.5px] text-ink-3" data-testid="todo-plan-line">
      {high && (
        <span role="img" aria-label={t("todos.priority_high")} title={t("todos.priority_high")} className="inline-flex text-orange">
          <Icon name="flag" size={12} stroke={2} />
        </span>
      )}
      {due && (
        <span className={cx("inline-flex min-w-0 items-center gap-1", overdue && "text-red")}>
          <Icon name="calendar" size={12} stroke={2} />
          <span className="truncate">{t(overdue ? "todos.was_due" : "todos.due", { when: due })}</span>
        </span>
      )}
      {remind && todo.remind_at && (
        <span role="img" aria-label={t("todos.reminder_at", { when: formatDate(todo.remind_at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) })} className="inline-flex">
          <Icon name="bell" size={12} stroke={2} />
        </span>
      )}
    </div>
  );
}

const TodoRequestGraph = lazy(() => import("./TodoRequestGraph"));

export { ReviewChecklist } from "./assistant/ReviewChecklist";

export { localParts, safeISO, validDay } from "../features/todos/date-fields";

export { HandoverDialog } from "../features/todos/dialogs/lazy-dialogs";

export { HeldForBriefing } from "../features/todos/detail/HeldForBriefing";

export { activeBlockerLink, validateExternalPRUrl } from "../features/todos/detail/blocker-links";
