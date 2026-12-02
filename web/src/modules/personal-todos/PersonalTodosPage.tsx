// Personal To-dos module page (/personal-todos): lightweight everyday checklist, calendar projection,
// Apple Reminders import, and explicit "Hand to AI" delegation with linked Core Task cards.
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import type { ModulePageProps } from "../../core/module-host";
import { formatDate, t } from "../../i18n";
import { errorText } from "../../lib/api";
import { useShownManager } from "../../lib/manager-choice";
import { href, navigate, onLinkClick } from "../../lib/router";
import { Button, Dialog, IconButton, Loading, Menu, Pill, cx, toast, useMenu, useNow, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Empty, Field, Segmented, fieldClass, inputClass, textareaClass } from "../../views/assistant/parts";
import {
  buildDueFields,
  clearPersonalTodoSomeday,
  createPersonalTodo,
  delegatePersonalTodo,
  delegatedTaskRoute,
  deletePersonalTodo,
  editPersonalTodo,
  getPersonalTodo,
  importAppleReminders,
  isItemDone,
  isItemOverdue,
  isItemReminding,
  isItemSomeday,
  listPersonalTodos,
  markPersonalTodoSomeday,
  parseRemindersImportInput,
  readDelegations,
  restorePersonalTodo,
  saveDelegation,
  splitDueFields,
  toDateTimeLocalValue,
  type EditPersonalTodoInput,
  type PersonalCalendarEntry,
  type PersonalTodo,
  type PersonalTodoPriority,
  type ReminderImportResult,
} from "./api";
import { PersonalCalendarView } from "./PersonalCalendarView";

type ViewMode = "list" | "calendar";
type ListFilter = "active" | "someday" | "done";

function formatDueBadge(item: PersonalTodo): string | null {
  if (item.due_at) {
    const ms = Date.parse(item.due_at);
    if (!Number.isNaN(ms)) {
      return formatDate(ms, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
    }
  }
  if (item.due_date) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(item.due_date);
    if (m) {
      const ms = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).getTime();
      return `${formatDate(ms, { month: "short", day: "numeric" })} · ${t("personal-todos.badge_all_day")}`;
    }
    return item.due_date;
  }
  return null;
}

function formatShortDateTime(iso: string | null | undefined): string {
  if (!iso) return "";
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return "";
  return formatDate(ms, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
}

export function PersonalTodosPage({ path, onToggleSidebar }: ModulePageProps) {
  const manager = useShownManager();
  const now = useNow(60_000);
  const [view, setView] = useState<ViewMode>(() => (path[0] === "calendar" ? "calendar" : "list"));
  const [filter, setFilter] = useState<ListFilter>("active");
  const [items, setItems] = useState<PersonalTodo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [refreshSeq, setRefreshSeq] = useState(0);

  // Quick-add composer state
  const [quickTitle, setQuickTitle] = useState("");
  const [quickNotes, setQuickNotes] = useState("");
  const [quickDueDate, setQuickDueDate] = useState("");
  const [quickDueTime, setQuickDueTime] = useState("");
  const [quickRemindAt, setQuickRemindAt] = useState("");
  const [quickPriority, setQuickPriority] = useState<PersonalTodoPriority>("");
  const [showQuickDetails, setShowQuickDetails] = useState(false);
  const [creating, setCreating] = useState(false);
  const quickInputRef = useRef<HTMLInputElement>(null);

  // Per-item busy & linked task state
  const [delegations, setDelegations] = useState<Record<string, string>>(() => readDelegations(manager));
  const [delegatingId, setDelegatingId] = useState<string | null>(null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [editingItem, setEditingItem] = useState<PersonalTodo | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const pageMenu = useMenu();
  const scopeGen = useRef(0);
  const loadSeq = useRef(0);
  const loadAbort = useRef<AbortController | null>(null);

  const load = useCallback(async () => {
    loadAbort.current?.abort();
    const controller = new AbortController();
    loadAbort.current = controller;
    const seq = ++loadSeq.current;
    setLoading(true);
    setError("");
    try {
      const list = await listPersonalTodos(controller.signal);
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setItems(list);
    } catch (e) {
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setError(errorText(e));
    } finally {
      if (seq === loadSeq.current && !controller.signal.aborted) setLoading(false);
    }
  }, []);

  useEffect(() => {
    setItems([]);
    setError("");
    setEditingItem(null);
    setConfirmDeleteId(null);
    setDeletingId(null);
    setDelegatingId(null);
    setCreating(false);
    setImportOpen(false);
    setDelegations(readDelegations(manager));
    void load();
    return () => {
      scopeGen.current++;
      loadSeq.current++;
      loadAbort.current?.abort();
      loadAbort.current = null;
    };
  }, [load, manager]);

  const bumpRefresh = useCallback(() => {
    setRefreshSeq((n) => n + 1);
  }, []);

  /** The bar's Refresh: the list and the calendar both read again. */
  const refresh = () => {
    void load();
    bumpRefresh();
  };

  const upsertItem = useCallback((updated: PersonalTodo) => {
    setItems((prev) => {
      const idx = prev.findIndex((x) => x.id === updated.id);
      if (idx < 0) return [updated, ...prev];
      const next = [...prev];
      next[idx] = updated;
      return next;
    });
  }, []);

  const counts = useMemo(() => {
    let active = 0;
    let someday = 0;
    let done = 0;
    let scheduled = 0;
    for (const item of items) {
      if (isItemDone(item)) {
        done++;
      } else if (isItemSomeday(item, now)) {
        someday++;
      } else {
        active++;
        if (item.due_at || item.due_date || item.remind_at) scheduled++;
      }
    }
    return { active, someday, done, scheduled };
  }, [items, now]);

  const visibleItems = useMemo(() => {
    return items.filter((item) => {
      if (filter === "done") return isItemDone(item);
      if (filter === "someday") return isItemSomeday(item, now);
      return !isItemDone(item) && !isItemSomeday(item, now);
    });
  }, [items, filter, now]);

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const title = quickTitle.trim();
    if (!title || creating) return;
    const gen = scopeGen.current;
    setCreating(true);
    try {
      const due = buildDueFields(quickDueDate, quickDueTime);
      const remindIso = quickRemindAt ? new Date(quickRemindAt).toISOString() : undefined;
      const created = await createPersonalTodo({
        title,
        ...(quickNotes.trim() ? { notes: quickNotes.trim() } : {}),
        ...due,
        ...(remindIso ? { remind_at: remindIso } : {}),
        ...(quickPriority ? { priority: quickPriority } : {}),
      });
      if (scopeGen.current !== gen) return;
      upsertItem(created);
      setQuickTitle("");
      setQuickNotes("");
      setQuickDueDate("");
      setQuickDueTime("");
      setQuickRemindAt("");
      setQuickPriority("");
      setShowQuickDetails(false);
      setFilter("active");
      bumpRefresh();
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    } finally {
      if (scopeGen.current === gen) setCreating(false);
    }
  };

  const handleToggleDone = async (item: PersonalTodo) => {
    if (item.schedule_only) return;
    const gen = scopeGen.current;
    const nextDone = !isItemDone(item);
    const previous = item;
    // Optimistic local feedback before network round-trip
    upsertItem({ ...item, done_at: nextDone ? new Date().toISOString() : null });
    try {
      const saved = await editPersonalTodo(item.id, { done: nextDone });
      if (scopeGen.current !== gen) return;
      upsertItem(saved);
      bumpRefresh();
      toast(
        nextDone ? t("personal-todos.completed_toast") : t("personal-todos.reopened_toast"),
        "ok",
        {
          label: t("personal-todos.undo"),
          run: () => {
            if (scopeGen.current !== gen) return;
            void editPersonalTodo(item.id, { done: !nextDone })
              .then((reverted) => {
                if (scopeGen.current !== gen) return;
                upsertItem(reverted);
                bumpRefresh();
              })
              .catch((e) => {
                if (scopeGen.current === gen) toast(errorText(e), "error");
              });
          },
        },
      );
    } catch (err) {
      if (scopeGen.current !== gen) return;
      upsertItem(previous);
      toast(errorText(err));
    }
  };

  const handleSomedayToggle = async (item: PersonalTodo) => {
    const gen = scopeGen.current;
    const currentlySomeday = isItemSomeday(item, now);
    try {
      const saved = currentlySomeday
        ? await clearPersonalTodoSomeday(item.id)
        : await markPersonalTodoSomeday(item.id);
      if (scopeGen.current !== gen) return;
      upsertItem(saved);
      bumpRefresh();
      toast(currentlySomeday ? t("personal-todos.someday_cleared_toast") : t("personal-todos.someday_toast"));
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  const handleRestore = async (item: PersonalTodo) => {
    const gen = scopeGen.current;
    try {
      let saved = await restorePersonalTodo(item.id);
      if (scopeGen.current !== gen) return;
      if (isItemSomeday(saved, Date.now())) {
        saved = await clearPersonalTodoSomeday(saved.id);
        if (scopeGen.current !== gen) return;
      }
      if (isItemDone(saved) && !saved.schedule_only) {
        saved = await editPersonalTodo(saved.id, { done: false });
        if (scopeGen.current !== gen) return;
      }
      upsertItem(saved);
      setFilter("active");
      bumpRefresh();
      toast(t("personal-todos.restored_toast"));
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  const handleDelete = async (item: PersonalTodo) => {
    if (deletingId) return;
    const gen = scopeGen.current;
    setDeletingId(item.id);
    try {
      await deletePersonalTodo(item.id);
      if (scopeGen.current !== gen) return;
      setItems((prev) => prev.filter((x) => x.id !== item.id));
      setConfirmDeleteId(null);
      bumpRefresh();
      toast(t("personal-todos.deleted_toast"));
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    } finally {
      if (scopeGen.current === gen) setDeletingId(null);
    }
  };

  const handleDelegate = async (item: PersonalTodo) => {
    if (delegatingId) return;
    const gen = scopeGen.current;
    const capturedManager = manager;
    setDelegatingId(item.id);
    try {
      const res = await delegatePersonalTodo(item.id);
      if (res.task_id) {
        const nextDelegations = saveDelegation(capturedManager, item.id, res.task_id);
        if (scopeGen.current !== gen) return;
        setDelegations(nextDelegations);
        const route = delegatedTaskRoute(res.task_id, capturedManager);
        toast(t("personal-todos.delegated_toast"), "ok", {
          label: t("personal-todos.open_task"),
          run: () => navigate(route),
        });
      }
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    } finally {
      if (scopeGen.current === gen) setDelegatingId(null);
    }
  };

  const handleSelectCalendarEntry = async (entry: PersonalCalendarEntry) => {
    const existing = items.find((x) => x.id === entry.id);
    if (existing) {
      setEditingItem(existing);
      return;
    }
    const gen = scopeGen.current;
    try {
      const fetched = await getPersonalTodo(entry.id);
      if (scopeGen.current !== gen) return;
      setEditingItem(fetched);
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  const handleToggleCalendarEntryDone = async (entry: PersonalCalendarEntry) => {
    if (entry.schedule_only) return;
    const existing = items.find((x) => x.id === entry.id);
    if (existing) {
      await handleToggleDone(existing);
      return;
    }
    const gen = scopeGen.current;
    try {
      const saved = await editPersonalTodo(entry.id, { done: !entry.done });
      if (scopeGen.current !== gen) return;
      upsertItem(saved);
      bumpRefresh();
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  const handleAddForCalendarDay = (day: string) => {
    setView("list");
    setFilter("active");
    setQuickDueDate(day);
    setShowQuickDetails(true);
    requestAnimationFrame(() => quickInputRef.current?.focus());
  };

  return (
    <div className="flex h-full min-h-0 flex-col bg-page" data-testid="personal-todos-page">
      {/* one 56 px row like every page's bar (#16462, page-top-bar.lint.test.ts). A phone's bar keeps the Checklist |
          Calendar switch beside the title, as To-dos does (#2029): the count line stays on wider screens, and Import and
          Refresh are under ⋯ there */}
      <header className="flex h-14 shrink-0 items-center gap-1.5 border-b border-line bg-page px-3 sm:gap-2 sm:px-4">
        {onToggleSidebar && (
          <IconButton
            icon="sidebar"
            label={t("app.sidebar")}
            onClick={onToggleSidebar}
            className="lg:hidden"
          />
        )}
        <div className="mr-auto min-w-0">
          <h1 className="truncate text-base font-semibold tracking-tight text-ink">
            {t("personal-todos.title")}
          </h1>
          <p className="truncate text-submeta text-ink-3 max-sm:hidden">
            {t("personal-todos.subtitle", { count: counts.active, open: counts.active, scheduled: counts.scheduled })}
          </p>
        </div>

        <div className="flex shrink-0 items-center gap-1.5 sm:gap-2">
          <Segmented<ViewMode>
            compact
            label={t("personal-todos.view_mode")}
            value={view}
            options={[
              { v: "list", label: t("personal-todos.view_list") },
              { v: "calendar", label: t("personal-todos.view_calendar") },
            ]}
            onChange={setView}
          />
          <Button
            tone="secondary"
            size="sm"
            icon="upload"
            testId="personal-todos-import-btn"
            className="max-sm:hidden"
            onClick={() => setImportOpen(true)}
          >
            {t("personal-todos.import_reminders")}
          </Button>
          <IconButton
            icon="retry"
            label={t("personal-todos.refresh")}
            onClick={refresh}
            className="max-sm:hidden"
          />
          <IconButton
            icon="more"
            label={t("personal-todos.page_more")}
            active={Boolean(pageMenu.anchor)}
            onClick={pageMenu.open}
            className="sm:hidden"
          />
          {pageMenu.anchor && (
            <Menu
              items={[
                { key: "import", label: t("personal-todos.import_reminders"), icon: "upload", onSelect: () => setImportOpen(true) },
                { key: "refresh", label: t("personal-todos.refresh"), icon: "retry", onSelect: refresh },
              ]}
              anchor={pageMenu.anchor}
              onClose={pageMenu.close}
              align="right"
              width={220}
            />
          )}
        </div>
      </header>

      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4 py-4 sm:px-6">
        <div className={cx("mx-auto flex w-full flex-1 flex-col gap-4", view === "calendar" ? "max-w-5xl" : "max-w-3xl")}>
          {view === "calendar" ? (
            <PersonalCalendarView
              manager={manager}
              refreshSeq={refreshSeq}
              onSelectEntry={(entry) => void handleSelectCalendarEntry(entry)}
              onToggleEntryDone={(entry) => void handleToggleCalendarEntryDone(entry)}
              onAddForDay={handleAddForCalendarDay}
            />
          ) : (
            <>
              <form
                onSubmit={handleCreate}
                data-testid="personal-todos-quick-add"
                className="flex flex-col gap-2.5 rounded-card bg-surface p-3.5 shadow-card"
              >
                <div className="flex items-center gap-2">
                  <input
                    ref={quickInputRef}
                    type="text"
                    value={quickTitle}
                    onChange={(e) => setQuickTitle(e.target.value)}
                    placeholder={t("personal-todos.quick_add_placeholder")}
                    aria-label={t("personal-todos.quick_add_placeholder")}
                    data-testid="personal-todos-title-input"
                    className={cx(inputClass, "flex-1")}
                    disabled={creating}
                  />
                  <Button
                    type="submit"
                    tone="primary"
                    busy={creating}
                    disabled={!quickTitle.trim()}
                    testId="personal-todos-add-submit"
                  >
                    {t("personal-todos.quick_add_submit")}
                  </Button>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <button
                    type="button"
                    data-testid="personal-todos-toggle-details"
                    onClick={() => setShowQuickDetails((v) => !v)}
                    aria-expanded={showQuickDetails}
                    className="inline-flex items-center gap-1.5 rounded-control px-2 py-1 text-xs font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
                  >
                    <Icon name="calendar" size={13} />
                    <span>{showQuickDetails ? t("personal-todos.quick_add_less") : t("personal-todos.quick_add_more")}</span>
                  </button>
                  {!showQuickDetails && (quickDueDate || quickRemindAt || quickPriority || quickNotes) && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      {quickDueDate && <Pill>{quickDueTime ? `${quickDueDate} ${quickDueTime}` : quickDueDate}</Pill>}
                      {quickRemindAt && <Pill tone="accent">{formatShortDateTime(new Date(quickRemindAt).toISOString())}</Pill>}
                      {quickPriority === "high" && <Pill tone="orange">{t("personal-todos.priority_high")}</Pill>}
                    </div>
                  )}
                </div>

                {showQuickDetails && (
                  <div className="grid grid-cols-1 gap-3 border-t border-line pt-3 sm:grid-cols-2" data-testid="personal-todos-quick-details">
                    <Field label={t("personal-todos.due_date_label")}>
                      <input
                        type="date"
                        value={quickDueDate}
                        onChange={(e) => setQuickDueDate(e.target.value)}
                        data-testid="personal-todos-due-date"
                        className={inputClass}
                      />
                    </Field>
                    <Field label={t("personal-todos.due_time_label")}>
                      <input
                        type="time"
                        value={quickDueTime}
                        onChange={(e) => setQuickDueTime(e.target.value)}
                        disabled={!quickDueDate}
                        data-testid="personal-todos-due-time"
                        className={inputClass}
                      />
                    </Field>
                    <Field label={t("personal-todos.remind_at_label")}>
                      <input
                        type="datetime-local"
                        value={quickRemindAt}
                        onChange={(e) => setQuickRemindAt(e.target.value)}
                        data-testid="personal-todos-remind-at"
                        className={inputClass}
                      />
                    </Field>
                    <Field label={t("personal-todos.priority_label")}>
                      <select
                        value={quickPriority}
                        onChange={(e) => setQuickPriority(e.target.value as PersonalTodoPriority)}
                        data-testid="personal-todos-priority"
                        className={cx(fieldClass, "w-full")}
                      >
                        <option value="">{t("personal-todos.priority_normal")}</option>
                        <option value="high">{t("personal-todos.priority_high")}</option>
                        <option value="low">{t("personal-todos.priority_low")}</option>
                      </select>
                    </Field>
                    <div className="sm:col-span-2">
                      <Field label={t("personal-todos.notes_label")}>
                        <textarea
                          rows={2}
                          value={quickNotes}
                          onChange={(e) => setQuickNotes(e.target.value)}
                          placeholder={t("personal-todos.notes_placeholder")}
                          data-testid="personal-todos-notes"
                          className={textareaClass}
                        />
                      </Field>
                    </div>
                  </div>
                )}
              </form>

              <div className="flex flex-wrap items-center justify-between gap-2">
                <Segmented<ListFilter>
                  compact
                  label={t("personal-todos.filter_label")}
                  value={filter}
                  options={[
                    { v: "active", label: `${t("personal-todos.filter_active")} (${counts.active})` },
                    { v: "someday", label: `${t("personal-todos.filter_someday")} (${counts.someday})` },
                    { v: "done", label: `${t("personal-todos.filter_done")} (${counts.done})` },
                  ]}
                  onChange={setFilter}
                />
              </div>

              {error && (
                <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-card bg-surface px-4 py-3 text-meta text-red shadow-card">
                  <span>{t("personal-todos.load_failed", { error })}</span>
                  <Button size="sm" tone="secondary" icon="retry" onClick={() => void load()}>
                    {t("personal-todos.retry")}
                  </Button>
                </div>
              )}

              {loading && items.length === 0 ? (
                <div className="flex items-center justify-center rounded-card bg-surface py-12 shadow-card">
                  <Loading />
                </div>
              ) : visibleItems.length === 0 ? (
                <div className="rounded-card bg-surface shadow-card">
                  <Empty
                    icon={filter === "done" ? "check" : filter === "someday" ? "clock" : "checklist"}
                    title={
                      filter === "done"
                        ? t("personal-todos.empty_done_title")
                        : filter === "someday"
                          ? t("personal-todos.empty_someday_title")
                          : t("personal-todos.empty_active_title")
                    }
                  >
                    {filter === "done"
                      ? t("personal-todos.empty_done_body")
                      : filter === "someday"
                        ? t("personal-todos.empty_someday_body")
                        : t("personal-todos.empty_active_body")}
                  </Empty>
                </div>
              ) : (
                <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card" data-testid="personal-todos-list">
                  {visibleItems.map((item) => (
                    <PersonalTodoRow
                      key={item.id}
                      item={item}
                      now={now}
                      manager={manager}
                      linkedTaskId={delegations[item.id] ?? (item.schedule_only ? item.id : undefined)}
                      delegating={delegatingId === item.id}
                      confirmingDelete={confirmDeleteId === item.id}
                      deleting={deletingId === item.id}
                      onToggleDone={() => void handleToggleDone(item)}
                      onEdit={() => setEditingItem(item)}
                      onSomedayToggle={() => void handleSomedayToggle(item)}
                      onRestore={() => void handleRestore(item)}
                      onDelegate={() => void handleDelegate(item)}
                      onRequestDelete={() => setConfirmDeleteId(item.id)}
                      onCancelDelete={() => setConfirmDeleteId(null)}
                      onConfirmDelete={() => void handleDelete(item)}
                    />
                  ))}
                </div>
              )}
            </>
          )}
        </div>
      </div>

      {editingItem && (
        <EditPersonalTodoDialog
          item={editingItem}
          manager={manager}
          onClose={() => setEditingItem(null)}
          onSaved={(saved) => {
            upsertItem(saved);
            setEditingItem(null);
            bumpRefresh();
            toast(t("personal-todos.saved_toast"));
          }}
        />
      )}

      {importOpen && (
        <ImportRemindersDialog
          onClose={() => setImportOpen(false)}
          onImported={() => {
            void load();
            bumpRefresh();
          }}
        />
      )}
    </div>
  );
}

function PersonalTodoRow({
  item,
  now,
  manager,
  linkedTaskId,
  delegating,
  confirmingDelete,
  deleting,
  onToggleDone,
  onEdit,
  onSomedayToggle,
  onRestore,
  onDelegate,
  onRequestDelete,
  onCancelDelete,
  onConfirmDelete,
}: {
  item: PersonalTodo;
  now: number;
  manager: string;
  linkedTaskId?: string;
  delegating: boolean;
  confirmingDelete: boolean;
  deleting: boolean;
  onToggleDone: () => void;
  onEdit: () => void;
  onSomedayToggle: () => void;
  onRestore: () => void;
  onDelegate: () => void;
  onRequestDelete: () => void;
  onCancelDelete: () => void;
  onConfirmDelete: () => void;
}) {
  const menu = useMenu();
  const done = isItemDone(item);
  const someday = isItemSomeday(item, now);
  const overdue = isItemOverdue(item, now);
  const reminding = isItemReminding(item);
  const dueText = formatDueBadge(item);
  const taskRoute = linkedTaskId ? delegatedTaskRoute(linkedTaskId, manager) : null;

  const menuItems: MenuItem[] = [
    { key: "edit", label: t("personal-todos.edit"), icon: "pencil", onSelect: onEdit },
    ...(!done
      ? [
          {
            key: "someday",
            label: someday ? t("personal-todos.move_to_active") : t("personal-todos.someday"),
            icon: "clock" as const,
            onSelect: onSomedayToggle,
          },
        ]
      : []),
    ...((done && !item.schedule_only) || someday
      ? [{ key: "restore", label: t("personal-todos.restore"), icon: "undo" as const, onSelect: onRestore }]
      : []),
    ...(!item.schedule_only
      ? [{ key: "delete", label: t("personal-todos.delete"), icon: "trash" as const, danger: true, divider: true, onSelect: onRequestDelete }]
      : []),
  ];

  return (
    <div
      data-testid="personal-todo-row"
      data-item-id={item.id}
      className="flex flex-col gap-2 px-4 py-3 transition-colors hover:bg-hover/40"
    >
      <div className="flex items-start gap-3">
        <button
          type="button"
          role="checkbox"
          aria-checked={done}
          aria-label={done ? t("personal-todos.reopen_label", { title: item.title }) : t("personal-todos.complete_label", { title: item.title })}
          disabled={item.schedule_only}
          data-testid="personal-todo-checkbox"
          onClick={onToggleDone}
          className={cx(
            "touch-hit mt-0.5 flex size-5 shrink-0 items-center justify-center rounded-full border-[1.5px] transition-colors disabled:opacity-40",
            done
              ? "border-ink-3 bg-ink-3 text-surface"
              : overdue
                ? "border-red hover:bg-hover"
                : "border-line-strong hover:border-accent-ink",
          )}
        >
          {done && <Icon name="check" size={11} stroke={3} />}
        </button>

        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <button
              type="button"
              onClick={onEdit}
              className={cx(
                "min-w-0 text-left text-sm font-medium hover:underline",
                done ? "text-ink-3 line-through" : "text-ink",
              )}
            >
              {item.title}
            </button>
            {item.priority === "high" && !done && (
              <Pill tone="orange">{t("personal-todos.priority_high")}</Pill>
            )}
            {item.priority === "low" && !done && (
              <Pill>{t("personal-todos.priority_low")}</Pill>
            )}
            {item.schedule_only && <Pill>{t("personal-todos.schedule_only_badge")}</Pill>}
          </div>

          {item.notes && (
            <p className="mt-0.5 line-clamp-2 text-meta leading-relaxed text-ink-2">
              {item.notes}
            </p>
          )}

          {(dueText || item.remind_at || someday || item.restored_at) && (
            <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-submeta">
              {dueText && (
                <span className={cx("inline-flex items-center gap-1 rounded-chip px-1.5 py-0.5 tabular-nums", overdue ? "bg-inset text-red" : "bg-field text-ink-2")}>
                  <Icon name="calendar" size={11} />
                  <span>{dueText}</span>
                  {overdue && <span className="font-medium">· {t("personal-todos.badge_overdue")}</span>}
                </span>
              )}
              {reminding && item.remind_at && (
                <span className="inline-flex items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-accent-ink tabular-nums">
                  <Icon name="bell" size={11} />
                  <span>{t("personal-todos.badge_reminder", { when: formatShortDateTime(item.remind_at) })}</span>
                </span>
              )}
              {!reminding && item.reminded_at && (
                <span className="inline-flex items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-ink-3">
                  <Icon name="bell" size={11} />
                  <span>{t("personal-todos.badge_reminded")}</span>
                </span>
              )}
              {someday && <Pill>{t("personal-todos.badge_someday")}</Pill>}
              {item.restored_at && !done && !someday && <Pill tone="green">{t("personal-todos.badge_restored")}</Pill>}
            </div>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {!done && !linkedTaskId && (
            <Button
              tone="secondary"
              size="sm"
              icon="spark"
              busy={delegating}
              testId="personal-todo-delegate"
              onClick={onDelegate}
            >
              {delegating ? t("personal-todos.delegating") : t("personal-todos.delegate")}
            </Button>
          )}
          <IconButton
            icon="more"
            label={t("personal-todos.more_actions", { title: item.title })}
            active={Boolean(menu.anchor)}
            onClick={menu.open}
          />
          {menu.anchor && <Menu items={menuItems} anchor={menu.anchor} onClose={menu.close} align="right" width={200} />}
        </div>
      </div>

      {confirmingDelete && (
        <div
          data-testid="personal-todo-delete-confirm"
          className="ml-8 flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 shadow-hairline"
        >
          <span className="min-w-0 text-meta text-ink">
            {t("personal-todos.delete_confirm", { title: item.title })}
          </span>
          <div className="flex shrink-0 items-center gap-1.5">
            <Button size="sm" tone="quiet" disabled={deleting} onClick={onCancelDelete}>
              {t("personal-todos.cancel")}
            </Button>
            <Button size="sm" tone="danger" busy={deleting} testId="personal-todo-delete-confirm-btn" onClick={onConfirmDelete}>
              {t("personal-todos.delete")}
            </Button>
          </div>
        </div>
      )}

      {taskRoute && linkedTaskId && (
        <div
          data-testid="personal-todo-linked-task"
          data-task-id={linkedTaskId}
          className="ml-8 flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 shadow-hairline"
        >
          <div className="flex min-w-0 items-center gap-2">
            <span className="flex size-6 shrink-0 items-center justify-center rounded-chip bg-ai-tint text-ai">
              <Icon name="spark" size={12} />
            </span>
            <div className="min-w-0">
              <div className="truncate text-meta font-medium text-ink">
                {t("personal-todos.linked_task_label")}
              </div>
              <div className="truncate text-submeta text-ink-3">
                {t("personal-todos.linked_task_hint")} · <span className="font-mono">{linkedTaskId}</span>
              </div>
            </div>
          </div>
          <a
            href={href(taskRoute)}
            data-testid="personal-todo-open-task"
            onClick={(e) => onLinkClick(e, taskRoute)}
            className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-control bg-surface px-2.5 py-1 text-xs font-medium text-accent-ink shadow-btn hover:bg-hover"
          >
            {t("personal-todos.open_task")}
            <Icon name="arrowUpRight" size={12} />
          </a>
        </div>
      )}
    </div>
  );
}

function EditPersonalTodoDialog({
  item,
  manager,
  onClose,
  onSaved,
}: {
  item: PersonalTodo;
  manager: string;
  onClose: () => void;
  onSaved: (item: PersonalTodo) => void;
}) {
  const initialDue = splitDueFields(item);
  const [title, setTitle] = useState(item.title);
  const [notes, setNotes] = useState(item.notes ?? "");
  const [dueDate, setDueDate] = useState(initialDue.date);
  const [dueTime, setDueTime] = useState(initialDue.time);
  const [remindAt, setRemindAt] = useState(() => toDateTimeLocalValue(item.remind_at));
  const [priority, setPriority] = useState<PersonalTodoPriority>((item.priority as PersonalTodoPriority) || "");
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState("");
  const formId = useId();
  const hadDue = Boolean(item.due_at || item.due_date);
  const hadReminder = Boolean(item.remind_at);
  const taskRoute = item.schedule_only ? delegatedTaskRoute(item.id, manager) : null;

  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (saving) return;
    if (!item.schedule_only && !title.trim()) return;
    setSaving(true);
    setErr("");
    try {
      const patch: EditPersonalTodoInput = {};
      if (!item.schedule_only) {
        patch.title = title.trim();
        patch.notes = notes;
      }
      if (dueDate.trim()) {
        Object.assign(patch, buildDueFields(dueDate, dueTime));
      } else if (hadDue) {
        patch.due_date = null;
      }
      if (remindAt.trim()) {
        patch.remind_at = new Date(remindAt).toISOString();
      } else if (hadReminder) {
        patch.remind_at = null;
      }
      patch.priority = priority;
      const saved = await editPersonalTodo(item.id, patch);
      if (!mounted.current) return;
      onSaved(saved);
    } catch (e2) {
      if (mounted.current) setErr(errorText(e2));
    } finally {
      if (mounted.current) setSaving(false);
    }
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("personal-todos.edit_title")}
      width={500}
      footer={
        <div className="flex justify-end gap-2">
          <Button tone="quiet" disabled={saving} onClick={onClose}>
            {t("personal-todos.cancel")}
          </Button>
          <Button
            tone="primary"
            type="submit"
            busy={saving}
            disabled={!item.schedule_only && !title.trim()}
            testId="personal-todo-edit-save"
            onClick={() => {
              document.getElementById(formId)?.dispatchEvent(new Event("submit", { cancelable: true, bubbles: true }));
            }}
          >
            {t("personal-todos.save")}
          </Button>
        </div>
      }
    >
      <form id={formId} onSubmit={submit} className="flex flex-col gap-3">
        {item.schedule_only && taskRoute && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 text-xs text-ink-2 shadow-hairline">
            <span className="min-w-0 flex-1">{t("personal-todos.schedule_only_hint")}</span>
            <a
              href={href(taskRoute)}
              onClick={(e) => {
                onClose();
                onLinkClick(e, taskRoute);
              }}
              className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap font-medium text-accent-ink hover:underline"
            >
              {t("personal-todos.open_task")}
              <Icon name="arrowUpRight" size={12} />
            </a>
          </div>
        )}

        <Field label={t("personal-todos.title_label")}>
          <input
            type="text"
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            disabled={item.schedule_only || saving}
            data-testid="personal-todo-edit-title"
            className={inputClass}
          />
        </Field>

        <Field label={t("personal-todos.notes_label")}>
          <textarea
            rows={3}
            value={notes}
            onChange={(e) => setNotes(e.target.value)}
            disabled={item.schedule_only || saving}
            placeholder={t("personal-todos.notes_placeholder")}
            data-testid="personal-todo-edit-notes"
            className={textareaClass}
          />
        </Field>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field label={t("personal-todos.due_date_label")}>
            <input
              type="date"
              value={dueDate}
              onChange={(e) => setDueDate(e.target.value)}
              disabled={saving}
              data-testid="personal-todo-edit-due-date"
              className={inputClass}
            />
          </Field>
          <Field label={t("personal-todos.due_time_label")}>
            <input
              type="time"
              value={dueTime}
              onChange={(e) => setDueTime(e.target.value)}
              disabled={!dueDate || saving}
              data-testid="personal-todo-edit-due-time"
              className={inputClass}
            />
          </Field>
        </div>

        {dueDate && (
          <div className="flex justify-end">
            <Button
              size="sm"
              tone="quiet"
              onClick={() => {
                setDueDate("");
                setDueTime("");
              }}
            >
              {t("personal-todos.clear_due")}
            </Button>
          </div>
        )}

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field label={t("personal-todos.remind_at_label")}>
            <input
              type="datetime-local"
              value={remindAt}
              onChange={(e) => setRemindAt(e.target.value)}
              disabled={saving}
              data-testid="personal-todo-edit-remind-at"
              className={inputClass}
            />
          </Field>
          <Field label={t("personal-todos.priority_label")}>
            <select
              value={priority}
              onChange={(e) => setPriority(e.target.value as PersonalTodoPriority)}
              disabled={saving}
              data-testid="personal-todo-edit-priority"
              className={cx(fieldClass, "w-full")}
            >
              <option value="">{t("personal-todos.priority_normal")}</option>
              <option value="high">{t("personal-todos.priority_high")}</option>
              <option value="low">{t("personal-todos.priority_low")}</option>
            </select>
          </Field>
        </div>

        {remindAt && (
          <div className="flex justify-end">
            <Button size="sm" tone="quiet" onClick={() => setRemindAt("")}>
              {t("personal-todos.clear_reminder")}
            </Button>
          </div>
        )}

        {err && (
          <p role="alert" className="text-meta text-red">
            {err}
          </p>
        )}
      </form>
    </Dialog>
  );
}

function ImportRemindersDialog({
  onClose,
  onImported,
}: {
  onClose: () => void;
  onImported: () => void;
}) {
  const [raw, setRaw] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<ReminderImportResult | null>(null);
  const fileRef = useRef<HTMLInputElement>(null);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const handleFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    try {
      const text = await file.text();
      if (!mounted.current) return;
      setRaw(text);
      setError("");
      setResult(null);
    } catch (err) {
      if (mounted.current) setError(errorText(err));
    }
  };

  const submit = async () => {
    const parsed = parseRemindersImportInput(raw);
    if (parsed.error === "empty") {
      setError(t("personal-todos.import_empty_error"));
      return;
    }
    if (parsed.error === "invalid") {
      setError(t("personal-todos.import_invalid_error"));
      return;
    }
    setBusy(true);
    setError("");
    try {
      const res = await importAppleReminders(parsed.items);
      if (!mounted.current) return;
      setResult(res);
      onImported();
    } catch (err) {
      if (mounted.current) setError(errorText(err));
    } finally {
      if (mounted.current) setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("personal-todos.import_title")}
      width={520}
      footer={
        <div className="flex justify-end gap-2">
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("personal-todos.cancel")}
          </Button>
          <Button
            tone="primary"
            busy={busy}
            disabled={!raw.trim()}
            testId="personal-todos-import-submit"
            onClick={() => void submit()}
          >
            {t("personal-todos.import_submit")}
          </Button>
        </div>
      }
    >
      <div className="flex flex-col gap-3">
        <p className="text-meta leading-relaxed text-ink-2">
          {t("personal-todos.import_intro")}
        </p>

        <div className="flex items-center gap-2">
          <input
            ref={fileRef}
            type="file"
            accept=".json,application/json,text/plain"
            onChange={(e) => void handleFile(e)}
            className="hidden"
          />
          <Button
            tone="secondary"
            size="sm"
            icon="upload"
            onClick={() => fileRef.current?.click()}
          >
            {t("personal-todos.import_file_label")}
          </Button>
        </div>

        <Field label={t("personal-todos.import_input_label")}>
          <textarea
            rows={5}
            value={raw}
            onChange={(e) => {
              setRaw(e.target.value);
              setError("");
            }}
            placeholder={t("personal-todos.import_placeholder")}
            data-testid="personal-todos-import-input"
            className={cx(textareaClass, "font-mono text-xs")}
          />
        </Field>

        {error && (
          <p role="alert" data-testid="personal-todos-import-error" className="text-meta text-red">
            {error}
          </p>
        )}

        {result && (
          <div
            data-testid="personal-todos-import-result"
            className="flex flex-col gap-2 rounded-control bg-inset p-3 shadow-hairline"
          >
            <div className="text-meta font-medium text-ink">
              {t("personal-todos.import_result_title")}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <Pill tone="green">{t("personal-todos.import_created", { count: result.created })}</Pill>
              <Pill tone="accent">{t("personal-todos.import_updated", { count: result.updated })}</Pill>
              <Pill>{t("personal-todos.import_unchanged", { count: result.unchanged })}</Pill>
              <Pill tone="orange">{t("personal-todos.import_skipped", { count: result.skipped })}</Pill>
            </div>
          </div>
        )}
      </div>
    </Dialog>
  );
}
