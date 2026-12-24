import { createContext, useContext, useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { formatDate, t } from "../../i18n";
import { errorText } from "../../lib/api";
import { ago } from "../../lib/format";
import { fetchTodoJourney, type TodoJourney, type TodoJourneyEvent } from "../../lib/task-story-journey";
import { storyEvidenceURL, taskStory, taskStoryEventText, type StoryCriterion, type TaskStory } from "../../lib/task-story";
import type { TaskGlance } from "../../lib/task-glance";
import type { Todo } from "../../lib/todos";
import type { TaskDetailRow } from "../../features/tasks/types";
import { Button, cx, useNow } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { AcceptanceEvidence } from "./AcceptanceEvidence";
import { canRenderEvidenceLink, EvidenceLink, EvidenceLinks } from "./EvidenceLink";

const FOLD = "flex min-h-9 w-full min-w-0 items-center gap-2 text-meta font-medium text-ink pointer-coarse:min-h-11";

/** Nulls on the Core detail wire mean the same absent records as undefined on Todo. No fields are added. */
export function taskDetailStoryTodo(task: TaskDetailRow): Todo {
  return {
    ...task,
    brief: task.brief ?? undefined,
    supervision: task.supervision ?? undefined,
    ask: task.ask ?? undefined,
    decision_review: task.decision_review ?? undefined,
    delivery: task.delivery ?? undefined,
    check: task.check ?? undefined,
    result_report: task.result_report ?? undefined,
  } as Todo;
}

function ClaimEvidence({ todoId, claim, compact = false }: { todoId: string; claim: { url?: string; evidence?: string; id: string }; compact?: boolean }) {
  if (claim.url && canRenderEvidenceLink(claim.url, todoId)) return <EvidenceLink link={claim.url} todoId={todoId} chip="field" />;
  if (claim.evidence) return <span data-task-story-evidence-text title={compact ? claim.evidence : undefined}
    className={cx("min-w-0 text-ink-3 [overflow-wrap:anywhere]", compact && "truncate")}>{claim.evidence}</span>;
  return <span data-task-story-evidence-ref={claim.id} className="shrink-0 text-submeta text-ink-3">{t("task-story.evidence_recorded")}</span>;
}

/** One compact, read-only evidence line. The row that owns it retains all navigation and actions. */
export function TaskStoryLatestChange({ story, todo, now, compact = true, showReported = true }: {
  story: TaskStory;
  todo: Todo;
  now: number;
  compact?: boolean;
  showReported?: boolean;
}) {
  const change = story.latestChange;
  const recorded = story.latestRecorded;
  const shown = change ?? recorded;
  const reported = showReported && story.latestReported && story.latestReported.text !== shown?.text ? story.latestReported : undefined;
  return (
    <div data-task-story-latest className={cx("min-w-0 text-label text-ink-2", compact ? "flex flex-wrap items-center gap-x-1.5 gap-y-0.5" : "space-y-1")}>
      <span data-story-confidence={shown?.confidence ?? "unknown"} data-story-verification={shown?.verification} className={cx("min-w-0", compact && "truncate")}>
        {change ? t("task-story.latest_verified", { change: change.text }) : recorded ? t("task-story.latest_recorded", { change: recorded.text }) : t("task-story.latest_verified_unknown")}
      </span>
      {shown && <span className="shrink-0 text-submeta text-ink-3">{!compact && " "}
        {shown.at && Number.isFinite(Date.parse(shown.at))
          ? <time dateTime={shown.at} title={formatDate(shown.at, { dateStyle: "medium", timeStyle: "short" })}>{ago(shown.at, now)}</time>
          : t("task-story.age_unknown")}
      </span>}
      {shown && <ClaimEvidence todoId={todo.id} claim={shown} compact={compact} />}
      {change && recorded && <div data-task-story-recorded data-story-verification="recorded" className="basis-full min-w-0 text-ink-2">
        <span>{t("task-story.latest_recorded", { change: recorded.text })}</span>
        {recorded.at && Number.isFinite(Date.parse(recorded.at)) && <> · <time className="text-submeta text-ink-3" dateTime={recorded.at}>{ago(recorded.at, now)}</time></>}
        <ClaimEvidence todoId={todo.id} claim={recorded} compact={compact} />
      </div>}
      {story.workers > 1 && <span data-task-story-workers className="shrink-0 text-submeta text-ink-3">{t("task-story.workers", { count: story.workers })}</span>}
      {reported && <div data-task-story-reported data-story-confidence="reported" className="basis-full min-w-0 text-ink-2">
        <span className="font-medium text-orange">{t("task-story.reported_label")}</span>{" "}
        <span className="[overflow-wrap:anywhere]">{reported.text}</span>
        {reported.at && Number.isFinite(Date.parse(reported.at)) && <> · <time className="text-submeta text-ink-3" dateTime={reported.at}>{ago(reported.at, now)}</time></>}
        {(reported.url || reported.evidence) && <ClaimEvidence todoId={todo.id} claim={reported} compact={compact} />}
      </div>}
    </div>
  );
}

export function TaskStoryCurrentMeta({ story, showStatus = true }: { story: TaskStory; showStatus?: boolean }) {
  return (
    <div data-task-story-current data-task-story-source-revision={story.sourceRevision} className="min-w-0 space-y-1 text-meta text-ink-2">
      {showStatus && story.current && <div className="min-w-0">
        <span data-story-confidence={story.current.confidence} className="font-medium text-ink">{story.current.text}</span>
        {story.current.detail && <span> · {story.current.detail}</span>}
        {story.current.evidenceRef && <span data-task-story-evidence-ref={story.current.evidenceRef} className="sr-only">{t("task-story.evidence_recorded")}</span>}
      </div>}
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-label text-ink-3">
        <span>{t("task-story.current_situation")}</span>
        {story.asOf && Number.isFinite(Date.parse(story.asOf))
          ? <time data-task-story-as-of dateTime={story.asOf}>{t("task-story.as_of", { time: formatDate(story.asOf, { dateStyle: "medium", timeStyle: "short" }) })}</time>
          : <span data-task-story-as-of-unknown data-story-confidence="unknown">{t("task-story.as_of_unknown")}</span>}
        {story.current?.confidence === "unknown" && <span data-story-confidence="unknown">{t("task-story.confidence_unknown")}</span>}
      </div>
    </div>
  );
}

interface JourneyState {
  key: string;
  status: "loading" | "ready" | "error";
  journey?: TodoJourney | null;
  error?: unknown;
}

interface SharedJourney {
  key: string;
  state: JourneyState;
  retry: () => void;
}

const TaskStoryJourneyContext = createContext<SharedJourney | undefined>(undefined);
const journeyKey = (todo: Pick<Todo, "id" | "manager">) => `${todo.manager ?? ""}/${todo.id}`;

/** Connected summary for the Core detail, whose current main response has no Story as-of field. */
export function TaskStorySummary({ todo, glance, showStatus = false }: { todo: Todo; glance: TaskGlance; showStatus?: boolean }) {
  const now = useNow(60_000);
  const shared = useContext(TaskStoryJourneyContext);
  const journey = shared?.key === journeyKey(todo) && shared.state.status === "ready" ? shared.state.journey : undefined;
  const story = useMemo(() => taskStory({ todo, glance, journey, now }), [todo, glance, journey, now]);
  return <div className="min-w-0 space-y-2 rounded-control bg-surface p-3 shadow-hairline">
    <TaskStoryCurrentMeta story={story} showStatus={showStatus} />
    <TaskStoryLatestChange story={story} todo={todo} now={now} compact={false} />
  </div>;
}

function confidenceLabel(criterion: StoryCriterion): string {
  const { entry, confidence } = criterion;
  if (entry.mark === "dropped") return t("task-story.criterion_dropped");
  if (entry.mark === "met" && confidence === "verified") return t("task-story.criterion_verified_short");
  if (entry.mark === "met" && confidence === "reported") return t("task-story.criterion_reported_met");
  if (entry.mark === "met") return t("task-story.criterion_met_unknown");
  return t(`criterion-review.acceptance_${entry.mark}`);
}

function TaskStoryCriterionRow({ todo, criterion }: { todo: Todo; criterion: StoryCriterion }) {
  const [open, setOpen] = useState(false);
  const bodyId = useId();
  const { entry, confidence } = criterion;
  const met = entry.mark === "met";
  const icon = !met ? (entry.mark === "missing" ? "x" : entry.mark === "unchecked" || entry.mark === "dropped" ? "minus" : "clock")
    : confidence === "verified" ? "check" : confidence === "reported" ? "info" : "clock";
  const tone = entry.mark === "missing" ? "text-red" : entry.mark === "stale" ? "text-orange"
    : met && confidence === "verified" ? "text-green" : met && confidence === "reported" ? "text-orange" : "text-ink-3";
  return <li data-task-story-criterion data-story-confidence={confidence} className="min-w-0 py-1">
    <button type="button" aria-expanded={open} aria-controls={bodyId} onClick={() => setOpen((value) => !value)}
      className="flex min-h-8 w-full min-w-0 items-start gap-2 rounded-control py-1.5 text-left text-meta hover:bg-hover pointer-coarse:min-h-11">
      <Icon name={icon} size={14} className={cx("mt-0.5 shrink-0", tone)} />
      <span className={cx("min-w-0 flex-1", open ? "[overflow-wrap:anywhere]" : "truncate")}>{entry.criterion}</span>
      <span className={cx("shrink-0 text-label", tone)}>{confidenceLabel(criterion)}</span>
      <Icon name="chevronRight" size={12} className={cx("mt-0.5 shrink-0 text-ink-3 transition-transform motion-reduce:transition-none", open && "rotate-90")} />
    </button>
    <div id={bodyId} hidden={!open} className="mb-1.5 ml-6 rounded-control bg-inset px-3 py-2 text-meta text-ink-2">
      {open && <>
        <AcceptanceEvidence todo={todo} entry={entry as import("../../lib/supervision").ChecklistEntry} />
        {!entry.evidence && !entry.artifacts?.length && <p>{t("task-glance.no_evidence")}</p>}
        <p data-task-story-criterion-source className="mt-1 text-submeta text-ink-3">{t(`task-story.confidence_${confidence}`)}{entry.at && <> · <time dateTime={entry.at}>{formatDate(entry.at, { dateStyle: "medium", timeStyle: "short" })}</time></>}</p>
      </>}
    </div>
  </li>;
}

export function TaskStoryCriteria({ todo, story, heading = true }: { todo: Todo; story: TaskStory; heading?: boolean }) {
  if (story.criteria.length === 0) return <section data-task-story-criteria className="text-meta text-ink-3">
    <span className="font-medium text-ink-2">{t("task-story.criteria")}</span> · {t("task-story.unknown")}
  </section>;
  return <section data-task-story-criteria className="min-w-0">
    {heading && <h3 className="text-meta font-semibold text-ink-2">{t("task-story.criteria")}</h3>}
    <ul className="mt-1 divide-y divide-line">{story.criteria.map((criterion, index) => <TaskStoryCriterionRow key={`${criterion.entry.criterion}:${index}`} todo={todo} criterion={criterion} />)}</ul>
  </section>;
}

/** Core detail keeps its legacy criteria DOM for older hubs and uses the provider's served criteria when available. */
export function TaskStoryServedCriteria({ todo, glance, children }: { todo: Todo; glance: TaskGlance; children: ReactNode }) {
  const now = useNow(60_000);
  const shared = useContext(TaskStoryJourneyContext);
  const journey = shared?.key === journeyKey(todo) && shared.state.status === "ready" ? shared.state.journey : undefined;
  const story = useMemo(() => taskStory({ todo, glance, journey, now }), [todo, glance, journey, now]);
  if (story.criteriaKnown === undefined) return <>{children}</>;
  return <TaskStoryCriteria todo={todo} story={story} heading={false} />;
}

function EventEvidence({ event, todoId }: { event: TodoJourneyEvent; todoId: string }) {
  const url = storyEvidenceURL(event.url) ?? storyEvidenceURL(event.deep_link);
  if (url && canRenderEvidenceLink(url, todoId)) return <EvidenceLink link={url} todoId={todoId} chip="field" />;
  return <span data-task-story-evidence-ref={event.ref || event.id} className="shrink-0 text-submeta text-ink-3">{t("task-story.journey_record")}</span>;
}

function EventList({ events, todoId }: { events: readonly TodoJourneyEvent[]; todoId: string }) {
  return <ul className="min-w-0 divide-y divide-line">{[...events].reverse().map((event) => <li key={event.id} data-task-story-event={event.code} className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 py-2 text-meta">
    <span className="min-w-0 flex-1 basis-full text-ink [overflow-wrap:anywhere] sm:basis-auto">{taskStoryEventText(event)}</span>
    {Number.isFinite(Date.parse(event.at)) && <time dateTime={event.at} className="shrink-0 text-label text-ink-3">{formatDate(event.at, { dateStyle: "short", timeStyle: "short" })}</time>}
    <EventEvidence event={event} todoId={todoId} />
  </li>)}</ul>;
}

function useJourney(todo: Pick<Todo, "id" | "manager" | "updated_at">) {
  const { id, manager, updated_at } = todo;
  const key = journeyKey(todo);
  const [retry, setRetry] = useState(0);
  const [state, setState] = useState<JourneyState>({ key, status: "loading" });
  useEffect(() => {
    const controller = new AbortController();
    // Refresh a loaded task in place. A task/manager switch is loading immediately through the keyed render below.
    setState((current) => current.key === key && current.status === "ready" ? { ...current, error: undefined } : { key, status: "loading" });
    void fetchTodoJourney(id, manager, controller.signal).then((journey) => {
      if (!controller.signal.aborted) setState({ key, status: "ready", journey });
    }, (error: unknown) => {
      if (!controller.signal.aborted) setState((current) => current.key === key && current.status === "ready"
        ? { ...current, error }
        : { key, status: "error", error });
    });
    return () => controller.abort();
  }, [id, manager, updated_at, retry, key]);
  const current: JourneyState = state.key === key ? state : { key, status: "loading" };
  return { state: current, retry: () => setRetry((value) => value + 1) };
}

export function TaskStoryJourneyProvider({ todo, children }: { todo: Todo; children: ReactNode }) {
  const { state, retry } = useJourney(todo);
  return <TaskStoryJourneyContext.Provider value={{ key: journeyKey(todo), state, retry }}>{children}</TaskStoryJourneyContext.Provider>;
}

function JourneyError({ error, retry }: { error: unknown; retry: () => void }) {
  return <div role="alert" className="mb-2 flex flex-wrap items-center gap-2 text-meta text-ink-2">
    <span className="min-w-0 flex-1">{t("task-story.history_unknown")} · {errorText(error)}</span>
    <Button tone="quiet" size="sm" icon="retry" onClick={retry}>{t("tasks-core.retry")}</Button>
  </div>;
}

function JourneyBody({ todo, state, retry }: { todo: Todo; state: JourneyState; retry: () => void }) {
  if (state.status === "loading") return <p role="status" className="text-meta text-ink-3">{t("task-story.history_loading")}</p>;
  if (state.status === "error") return <JourneyError error={state.error} retry={retry} />;
  const refreshError = state.error !== undefined && <JourneyError error={state.error} retry={retry} />;
  if (!state.journey || state.journey.events.length === 0) return <>{refreshError}<p data-task-story-history-unknown data-story-confidence="unknown" className="text-meta text-ink-3">{t("task-story.history_unknown")}</p></>;
  const story = taskStory({ todo, journey: state.journey, now: Date.now() });
  return <>
    {refreshError}
    {story.history.length > 0 ? <EventList events={story.history} todoId={todo.id} /> : <p className="text-meta text-ink-3">{t("task-story.no_material_history")}</p>}
    {story.historyLimits.length > 0 && <p data-task-story-history-limits className="mt-2 text-label text-ink-3">{t("task-story.history_limited")} · {story.historyLimits.map((limit) => t(["reopens_latest_only", "reviews_bounded", "field_edits_unavailable", "run_outcomes_from_current_links", "run_activity_from_current_sessions", "topology_current_only"].includes(limit) ? `task-story.history_limit_${limit}` : "task-story.history_limit_unknown")).join(" · ")}</p>}
  </>;
}

function TaskStoryJourneyView({ todo, state, retry }: { todo: Todo; state: JourneyState; retry: () => void }) {
  return <section data-task-story-history data-testid="task-story-history" className="min-w-0 rounded-control bg-surface p-3 shadow-hairline">
    <h3 className="mb-1 text-meta font-semibold text-ink-2">{t("task-story.history")}</h3>
    <JourneyBody todo={todo} state={state} retry={retry} />
  </section>;
}

function ConnectedTaskStoryJourney({ todo }: { todo: Todo }) {
  const { state, retry } = useJourney(todo);
  return <TaskStoryJourneyView todo={todo} state={state} retry={retry} />;
}

/** Material Journey history only; conversation rounds and raw tool logs stay in their existing surfaces. */
export function TaskStoryJourney({ todo }: { todo: Todo }) {
  const shared = useContext(TaskStoryJourneyContext);
  if (shared?.key === journeyKey(todo)) return <TaskStoryJourneyView todo={todo} state={shared.state} retry={shared.retry} />;
  return <ConnectedTaskStoryJourney todo={todo} />;
}

/** Full side-panel Story. Existing actionable decision and origin components are slots, not duplicated here. */
export function TaskStoryScene({ todo, glance, current, description, decision, criteria, origin, children }: {
  todo: Todo;
  glance: TaskGlance;
  current?: ReactNode;
  description?: ReactNode;
  decision?: ReactNode;
  criteria?: ReactNode;
  origin?: ReactNode;
  children?: ReactNode;
}) {
  const now = useNow(60_000);
  const { state, retry } = useJourney(todo);
  const journey = state.status === "ready" ? state.journey : undefined;
  const story = useMemo(() => taskStory({ todo, glance, journey, now }), [todo, glance, journey, now]);
  const hasOrigin = Boolean(origin || story.origin || story.priorDecisions.length);
  return <div data-task-story-scene className="min-w-0 space-y-3">
    <section className="min-w-0 space-y-2">
      {current}
      <TaskStoryCurrentMeta story={story} showStatus={!current} />
      <TaskStoryLatestChange story={story} todo={todo} now={now} compact={false} />
      {description}
    </section>
    {decision}
    {criteria !== undefined ? criteria : <TaskStoryCriteria todo={todo} story={story} />}
    {hasOrigin && <DisclosureSection testId="task-story-origin" lazy headerClassName={FOLD}
      header={t("task-story.origin_decisions", { count: story.priorDecisions.length })} bodyClassName="space-y-2 pb-2 pl-5">
      {origin}
      {story.origin && <EventList events={[story.origin]} todoId={todo.id} />}
      {story.priorDecisions.length > 0 && <EventList events={story.priorDecisions} todoId={todo.id} />}
    </DisclosureSection>}
    <section data-task-story-history data-testid="task-story-history" className="min-w-0">
      <h3 className="mb-1 text-meta font-semibold text-ink-2">{t("task-story.history")}</h3>
      <JourneyBody todo={todo} state={state} retry={retry} />
    </section>
    {children}
  </div>;
}

/** Read-only decision facts for focused Story consumers. The normal tray renders its existing DecisionRow instead. */
export function TaskStoryDecision({ story, todoId }: { story: TaskStory; todoId: string }) {
  const decision = story.decision;
  if (!decision) return null;
  return <section data-task-story-decision className="space-y-1 rounded-control bg-field p-3 text-meta">
    <p className="font-medium text-ink">{decision.text}</p>
    {decision.impact && <p className="text-ink-2">{t("task-story.impact", { impact: decision.impact })}</p>}
    {decision.recommendation && <p className="text-ink-2">{t("task-story.recommendation", { recommendation: decision.recommendation })}</p>}
    <EvidenceLinks ask={decision.ask} todoId={todoId} />
  </section>;
}
