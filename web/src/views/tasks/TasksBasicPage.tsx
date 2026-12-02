// Always-on minimalist flat Core Tasks page (#19908, P2-9).
// Fetches only `/api/v1/tasks` (never `board`) and renders a clean flat list alongside
// an independent `(manager, id)` cold-read `TaskDetailView`.

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { TasksPageSlot, useHasTasksSlot } from "../../core/TasksSlots";
import { formatDate, t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { ago } from "../../lib/format";
import { defaultManager, useChosenManager, useShownManager } from "../../lib/manager-choice";
import { multiManager, useRoster } from "../../lib/managers";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { ONE_PANE, useMedia } from "../../lib/viewport";
import { Button, cx, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { SegmentedTrack } from "../../ui/Segmented";
import {
  createTask,
  filterTaskSummaries,
  getCachedTaskDetail,
  getCachedTaskList,
  isTaskManagerOfflineError,
  isTasksContractsUnavailableError,
  listTasks,
  parseCoreTaskPhase,
  resolveTasksCapability,
  setCachedTaskList,
  subscribeTaskCache,
  taskCompositeKey,
  taskPhaseTone,
  taskWaitKey,
  type TaskListFilter,
  type TaskSummary,
} from "../../features/tasks";
import { TaskDetailView } from "./TaskDetailView";
import "./tasks-core.css";

export interface TasksBasicPageProps {
  selectedId?: string;
  manager?: string;
  onToggleSidebar?: () => void;
}

const LIST_PAGE_LIMIT = 50;
const TASKS_VIEW_KEY = "persona.tasks.view";

type TasksViewMode = "workspace" | "basic";

function readTasksViewPref(): TasksViewMode {
  try {
    return localStorage.getItem(TASKS_VIEW_KEY) === "basic" ? "basic" : "workspace";
  } catch {
    return "workspace";
  }
}

function writeTasksViewPref(mode: TasksViewMode): void {
  try {
    if (mode === "workspace") localStorage.removeItem(TASKS_VIEW_KEY);
    else localStorage.setItem(TASKS_VIEW_KEY, mode);
  } catch {
    // ignore storage failures in private browsing
  }
}

function phaseLabel(phase: string): string {
  const parsed = parseCoreTaskPhase(phase);
  if (typeof parsed === "string") return t(`tasks-core.phase_${parsed}`);
  return t("tasks-core.phase_unknown");
}

function waitSummary(task: TaskSummary): string {
  if (!task.wait) return "";
  const reason = task.wait.reason?.trim();
  if (reason) return reason;
  const kind = taskWaitKey(task.wait);
  return kind ? t(`tasks-core.wait_${kind}`) : "";
}

export function TasksBasicPage({ selectedId, manager: routeManager, onToggleSidebar }: TasksBasicPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const features = useStore((s) => s.features);
  const assistant = useStore((s) => s.assistant);
  const roster = useRoster();
  const chosenManager = useChosenManager();
  const shownManager = useShownManager();
  const narrow = useMedia(ONE_PANE);
  const isMultiManager = multiManager(roster);

  // Scoped list target: when the user explicitly picked a non-default assistant in the switcher,
  // read that manager; otherwise pass undefined so the Hub follows the active scope.
  const listManager = chosenManager ?? undefined;
  const detailManager = routeManager?.trim() || listManager || defaultManager();

  const listCapability = useMemo(
    () =>
      resolveTasksCapability({
        features,
        assistant,
        roster,
        targetManager: shownManager,
      }),
    [features, assistant, roster, shownManager],
  );

  const detailCapability = useMemo(
    () =>
      resolveTasksCapability({
        features,
        assistant,
        roster,
        targetManager: detailManager,
      }),
    [features, assistant, roster, detailManager],
  );

  // Subscribe to cache updates so detail edits / deletes reflect immediately in list rows.
  const cacheVersion = useSyncExternalStore(
    subscribeTaskCache,
    () => {
      const entry = getCachedTaskList(listManager);
      return `${entry?.fetchedAt ?? 0}:${entry?.tasks.length ?? 0}:${entry?.revision ?? ""}`;
    },
    () => "0:0:",
  );
  void cacheVersion;

  const cachedList = getCachedTaskList(listManager);
  const [loading, setLoading] = useState(!cachedList);
  const [loadingMore, setLoadingMore] = useState(false);
  const [listError, setListError] = useState<unknown>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  const [filter, setFilter] = useState<TaskListFilter>("active");
  const [query, setQuery] = useState("");
  const [composerOpen, setComposerOpen] = useState(false);
  const [newTitle, setNewTitle] = useState("");
  const [newNotes, setNewNotes] = useState("");
  const [creating, setCreating] = useState(false);
  const [viewMode, setViewMode] = useState<TasksViewMode>(readTasksViewPref);
  const titleInputRef = useRef<HTMLInputElement>(null);

  const hasWorkspaceSlot = useHasTasksSlot("tasks.page");

  const chooseViewMode = useCallback((next: TasksViewMode) => {
    setViewMode(next);
    writeTasksViewPref(next);
  }, []);

  const toggleComposer = useCallback(() => {
    setComposerOpen((open) => !open);
    requestAnimationFrame(() => titleInputRef.current?.focus());
  }, []);

  const refreshList = useCallback(() => {
    setRefreshTick((n) => n + 1);
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    const prev = getCachedTaskList(listManager);
    setLoading(!prev);
    setListError(null);

    const load = async () => {
      try {
        const res = await listTasks({
          manager: listManager,
          limit: LIST_PAGE_LIMIT,
          etag: prev?.etag,
          signal: ac.signal,
          owner,
        });
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        if (!res.notModified) {
          setCachedTaskList(
            listManager,
            {
              tasks: res.data.tasks,
              counts: res.data.counts,
              nextCursor: res.data.next_cursor,
              etag: res.etag,
              revision: res.revision,
              fetchedAt: Date.now(),
            },
            "replace",
          );
        } else if (prev && (res.revision !== prev.revision || res.etag !== prev.etag)) {
          setCachedTaskList(
            listManager,
            { ...prev, etag: res.etag ?? prev.etag, revision: res.revision ?? prev.revision, fetchedAt: Date.now() },
            "replace",
          );
        }
        setLoading(false);
      } catch (err) {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setListError(err);
        setLoading(false);
      }
    };
    void load();
    return () => ac.abort();
  }, [listManager, owner, refreshTick]);

  const loadMore = async () => {
    const current = getCachedTaskList(listManager);
    if (!current?.nextCursor || loadingMore) return;
    setLoadingMore(true);
    try {
      const res = await listTasks({
        manager: listManager,
        limit: LIST_PAGE_LIMIT,
        cursor: current.nextCursor,
        owner,
      });
      if (credentialOwner() !== owner) return;
      if (!res.notModified) {
        setCachedTaskList(
          listManager,
          {
            tasks: res.data.tasks,
            counts: res.data.counts,
            nextCursor: res.data.next_cursor,
            etag: res.etag,
            revision: res.revision,
            fetchedAt: Date.now(),
          },
          "append",
        );
      }
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setLoadingMore(false);
    }
  };

  const canWriteList = !listCapability.known || listCapability.canWrite;

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const title = newTitle.trim();
    if (!title || creating || !canWriteList) return;
    setCreating(true);
    try {
      const reply = await createTask(
        { title, ...(newNotes.trim() ? { notes: newNotes.trim() } : {}) },
        listManager,
      );
      setNewTitle("");
      setNewNotes("");
      setComposerOpen(false);
      toast(t("tasks-core.created"), "ok");
      refreshList();
      navigate({
        name: "tasks",
        id: reply.task.id,
        ...(reply.task.manager ? { manager: reply.task.manager } : {}),
      });
    } catch (err) {
      toast(t("tasks-core.create_failed", { error: errorText(err) }), "error");
    } finally {
      setCreating(false);
    }
  };

  const tasks = useMemo(() => cachedList?.tasks ?? [], [cachedList]);
  const counts = cachedList?.counts ?? { open: 0, closed: 0, needs_you: 0 };
  const visible = useMemo(() => filterTaskSummaries(tasks, filter, query), [tasks, filter, query]);

  const managerNameOf = useCallback(
    (id: string) => roster?.managers.find((m) => m.id === id)?.name ?? id,
    [roster],
  );

  const selectTask = useCallback((task: TaskSummary) => {
    navigate({
      name: "tasks",
      id: task.id,
      ...(task.manager ? { manager: task.manager } : {}),
    });
  }, []);

  const selectTaskById = useCallback((id: string, manager?: string) => {
    const resolvedManager = manager?.trim() || listManager;
    navigate({
      name: "tasks",
      id,
      ...(resolvedManager ? { manager: resolvedManager } : {}),
    });
  }, [listManager]);

  const selectedKey = selectedId ? taskCompositeKey(detailManager, selectedId) : undefined;
  const showListPane = !narrow || !selectedId;
  const showDetailPane = !narrow || Boolean(selectedId);

  const kernelUnavailable = isTasksContractsUnavailableError(listError);
  const managerOffline = isTaskManagerOfflineError(listError);

  const emptyState = () => {
    if (query.trim()) {
      return { title: t("tasks-core.empty_search_title"), body: t("tasks-core.empty_search_body") };
    }
    if (filter === "needs_you") {
      return { title: t("tasks-core.empty_needs_you_title"), body: t("tasks-core.empty_needs_you_body") };
    }
    if (filter === "done") {
      return { title: t("tasks-core.empty_done_title"), body: t("tasks-core.empty_done_body") };
    }
    return { title: t("tasks-core.empty_active_title"), body: t("tasks-core.empty_active_body") };
  };

  const filters: { id: TaskListFilter; label: string; count: number }[] = [
    { id: "active", label: t("tasks-core.filter_active"), count: counts.open },
    { id: "needs_you", label: t("tasks-core.filter_needs_you"), count: counts.needs_you },
    { id: "done", label: t("tasks-core.filter_done"), count: counts.closed },
  ];

  const composerElement = composerOpen && canWriteList ? (
    <form
      onSubmit={(e) => void handleCreate(e)}
      className="flex flex-col gap-2 border-b border-line bg-inset px-4 py-3"
      data-testid="tasks-create-form"
    >
      <input
        ref={titleInputRef}
        type="text"
        value={newTitle}
        placeholder={t("tasks-core.new_title_placeholder")}
        onChange={(e) => setNewTitle(e.target.value)}
        className="tasks-core-input"
        required
      />
      <textarea
        rows={2}
        value={newNotes}
        placeholder={t("tasks-core.new_notes_placeholder")}
        onChange={(e) => setNewNotes(e.target.value)}
        className="tasks-core-input resize-y"
      />
      <div className="flex flex-wrap justify-end gap-2">
        <Button tone="quiet" size="sm" onClick={() => setComposerOpen(false)}>
          {t("tasks-core.cancel")}
        </Button>
        <Button tone="primary" size="sm" type="submit" busy={creating} disabled={!newTitle.trim()}>
          {creating ? t("tasks-core.creating") : t("tasks-core.create")}
        </Button>
      </div>
    </form>
  ) : null;

  const detailPaneElement = selectedId ? (
    <TaskDetailView
      taskId={selectedId}
      manager={routeManager || listManager}
      canWrite={!detailCapability.known || detailCapability.canWrite}
      onBack={narrow ? () => navigate({ name: "tasks" }) : undefined}
      onMutated={refreshList}
      onDeleted={() => navigate({ name: "tasks" }, true)}
      onToggleSidebar={onToggleSidebar}
    />
  ) : (
    <div className="tasks-core-detail-pane items-center justify-center p-8 text-center" data-testid="tasks-detail-placeholder">
      <Icon name="target" size={28} className="mb-3 text-ink-3" />
      <p className="text-sm font-medium text-ink">{t("tasks-core.empty_select_title")}</p>
      <p className="mt-1 max-w-xs text-tree-row text-ink-3">{t("tasks-core.empty_select_body")}</p>
    </div>
  );

  const basicView = (
    <div className="tasks-core-shell @container" data-testid="tasks-basic-page">
      <div className="tasks-core-body">
        {showListPane && (
          <section className="tasks-core-list-pane" aria-label={t("tasks-core.title")}>
            <header className="tasks-core-header">
              <div className="flex min-w-0 items-center gap-2">
                {onToggleSidebar && (
                  <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
                )}
                <div className="min-w-0">
                  <h1 className="truncate text-base font-semibold text-ink">{t("tasks-core.title")}</h1>
                  {!kernelUnavailable && cachedList && (
                    <p className="truncate text-submeta text-ink-3 tabular-nums">
                      {t("tasks-core.subtitle_counts", {
                        open: counts.open,
                        needs_you: counts.needs_you,
                        closed: counts.closed,
                      })}
                    </p>
                  )}
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {hasWorkspaceSlot && !kernelUnavailable && (
                  <Button
                    tone="secondary"
                    size="sm"
                    icon="layers"
                    testId="tasks-switch-workspace"
                    onClick={() => chooseViewMode("workspace")}
                  >
                    {t("tasks-core.view_workspace")}
                  </Button>
                )}
                <IconButton icon="retry" label={t("tasks-core.refresh")} onClick={refreshList} />
                {!kernelUnavailable && canWriteList && (
                  <Button
                    tone="primary"
                    size="sm"
                    icon="plus"
                    onClick={toggleComposer}
                  >
                    {t("tasks-core.new_task")}
                  </Button>
                )}
              </div>
            </header>

            {composerElement}

            {!kernelUnavailable && (
              <div className="tasks-core-toolbar">
                <SegmentedTrack
                  role="tablist"
                  label={t("tasks-core.filter_label")}
                  className="grid grid-cols-3 rounded-lg p-0.5"
                  thumbClassName="rounded-md bg-surface shadow-btn"
                >
                  {filters.map((item) => {
                    const selected = filter === item.id;
                    return (
                      <button
                        key={item.id}
                        type="button"
                        role="tab"
                        aria-selected={selected}
                        data-selected={selected ? "true" : "false"}
                        onClick={() => setFilter(item.id)}
                        className={cx(
                          "relative z-[1] flex min-w-0 items-center justify-center gap-1 rounded-md px-2 py-1.5 text-tree-row font-medium transition-colors whitespace-nowrap",
                          selected ? "text-ink" : "text-ink-2 hover:text-ink",
                        )}
                      >
                        <span className="truncate">{item.label}</span>
                        <span
                          className={cx(
                            "text-submeta tabular-nums",
                            item.id === "needs_you" && item.count > 0 ? "font-semibold text-attention" : "text-ink-3",
                          )}
                        >
                          {item.count}
                        </span>
                      </button>
                    );
                  })}
                </SegmentedTrack>

                <SearchField
                  value={query}
                  onChange={setQuery}
                  placeholder={t("tasks-core.search_placeholder")}
                  tone="inset"
                  size="sm"
                />
              </div>
            )}

            <div className="tasks-core-scroll">
              {loading && !cachedList ? (
                <div className="flex h-48 items-center justify-center">
                  <Loading />
                </div>
              ) : kernelUnavailable ? (
                <div className="flex flex-col items-center gap-3 px-6 py-12 text-center" data-testid="tasks-kernel-off">
                  <Icon name="target" size={24} className="text-ink-3" />
                  <h2 className="text-card-title font-semibold text-ink">{t("tasks-core.kernel_off_title")}</h2>
                  <p className="max-w-xs text-meta text-ink-2">{t("tasks-core.kernel_off_body")}</p>
                  <div className="flex flex-wrap items-center justify-center gap-2">
                    <Button tone="primary" size="sm" onClick={() => navigate("/settings?tab=labs")}>
                      {t("tasks-core.open_labs")}
                    </Button>
                    <Button tone="secondary" size="sm" icon="retry" onClick={refreshList}>
                      {t("tasks-core.retry")}
                    </Button>
                  </div>
                </div>
              ) : listError && !cachedList ? (
                <div className="flex flex-col items-center gap-3 px-6 py-12 text-center" role="alert" data-testid="tasks-list-error">
                  <Icon name="alertCircle" size={24} className="text-orange" />
                  <h2 className="text-card-title font-semibold text-ink">
                    {managerOffline ? t("tasks-core.offline_title") : t("tasks-core.list_error_title")}
                  </h2>
                  <p className="max-w-xs text-meta text-ink-2">
                    {managerOffline ? t("tasks-core.offline_body") : errorText(listError)}
                  </p>
                  <Button tone="secondary" size="sm" icon="retry" onClick={refreshList}>
                    {t("tasks-core.retry")}
                  </Button>
                </div>
              ) : visible.length === 0 ? (
                <div className="flex flex-col items-center gap-2 px-6 py-12 text-center" data-testid="tasks-list-empty">
                  <Icon name="target" size={22} className="text-ink-3" />
                  <p className="text-sm font-medium text-ink">{emptyState().title}</p>
                  <p className="max-w-xs text-tree-row text-ink-3">{emptyState().body}</p>
                </div>
              ) : (
                <>
                  <ul role="list" data-testid="tasks-flat-list">
                    {visible.map((task) => {
                      const key = taskCompositeKey(task.manager, task.id);
                      const isSelected = selectedKey === key;
                      const tone = taskPhaseTone(task.phase);
                      const waitText = waitSummary(task);
                      const cachedDetail = getCachedTaskDetail(task.manager, task.id);
                      const agentCount = cachedDetail?.detail.task.agents.length ?? 0;

                      return (
                        <li key={key}>
                          <button
                            type="button"
                            className="tasks-core-row"
                            data-selected={isSelected ? "true" : "false"}
                            data-task-row={task.id}
                            onClick={() => selectTask(task)}
                          >
                            <span className="tasks-core-dot" data-tone={tone} aria-hidden="true" />
                            <div className="flex min-w-0 flex-1 flex-col gap-1">
                              <div className="flex items-baseline justify-between gap-2">
                                <span className="min-w-0 flex-1 truncate text-sm font-medium text-ink">
                                  {task.title}
                                </span>
                                <span className="shrink-0 text-submeta text-ink-3 tabular-nums">
                                  {ago(task.updated_at) || formatDate(task.updated_at)}
                                </span>
                              </div>
                              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2">
                                <span className="tasks-core-pill" data-tone={tone}>
                                  {phaseLabel(task.phase)}
                                </span>
                                {waitText && (
                                  <span className="min-w-0 truncate text-ink-2">{waitText}</span>
                                )}
                                {agentCount > 0 && (
                                  <span className="shrink-0 text-ink-3">
                                    {t("tasks-core.agent_count", { count: agentCount })}
                                  </span>
                                )}
                                {isMultiManager && task.manager && (
                                  <span className="shrink-0 text-ink-3">{managerNameOf(task.manager)}</span>
                                )}
                              </div>
                            </div>
                          </button>
                        </li>
                      );
                    })}
                  </ul>

                  {cachedList?.nextCursor && (
                    <div className="flex justify-center p-4">
                      <Button tone="secondary" size="sm" busy={loadingMore} onClick={() => void loadMore()}>
                        {loadingMore ? t("tasks-core.loading_more") : t("tasks-core.load_more")}
                      </Button>
                    </div>
                  )}
                </>
              )}
            </div>
          </section>
        )}

        {showDetailPane && detailPaneElement}
      </div>
    </div>
  );

  return (
    <TasksPageSlot
      active={hasWorkspaceSlot && viewMode === "workspace" && !kernelUnavailable}
      selectedId={selectedId}
      manager={listManager}
      detailManager={detailManager}
      tasks={tasks}
      canWrite={canWriteList}
      narrow={narrow}
      refreshTick={refreshTick}
      onSelectTask={selectTaskById}
      onSwitchToBasic={() => chooseViewMode("basic")}
      onRefresh={refreshList}
      onNewTask={canWriteList ? toggleComposer : undefined}
      onToggleSidebar={onToggleSidebar}
      composerSlot={composerElement}
      detailPane={detailPaneElement}
      fallback={basicView}
    />
  );
}
