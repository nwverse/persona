import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, ApiError, credentialOwner, enc, errorText, getToken, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { ago } from "../../lib/format";
import { MANAGER_HEADER, shownManager, useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import { href, navigate } from "../../lib/router";
import { onHubEvent } from "../../lib/store";
import { Button, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { Field, inputClass, textareaClass } from "../assistant/parts";
import { ErrorBox } from "./KBList";
import { Card, SectionTitle, TonePill, onPlainClick } from "./KBParts";
import { KnowledgeKinds, MEMORY_RECORDS_KIND, useMemoryRecordsAvailable } from "./KnowledgeKinds";
import type { MemoryRecord, MemoryRecordAuth, MemoryRecordsResponse, RecordRef, RecordSource } from "./memory-records";

const label = (key: string, values?: Record<string, string | number>) => t(`knowledge-memory-records.${key}`, values);
const kinds = ["note", "fact", "preference", "feedback", "rule", "decision", "experience", "lesson"] as const;
const states = ["saved", "active", "published", "superseded", "expired", "wrong", "stale"] as const;
const sources = ["memory_file", "ledger", "project_memory", "project_lesson", "agent_note", "knowledge"] as const;
const scopes = ["space", "project", "topic", "limited"] as const;
const recordsPath = "/assistant/memory/records";

function kindLabel(kind: string) {
  return label(`kind_${kinds.some((k) => k === kind) ? kind : "unknown"}`);
}

function statusLabel(status: string) {
  return label(`status_${states.some((s) => s === status) ? status : "unknown"}`);
}

function sourceLabel(source: RecordSource) {
  return label(`source_${sources.some((s) => s === source) ? source : "unknown"}`);
}

function spaceLabel(space: string, spaces: RecordRef[]) {
  if (space === "") return label("main_space");
  if (space === "health" && !spaces.find((s) => s.id === space)?.name) return label("health_space");
  return spaces.find((s) => s.id === space)?.name || space;
}

function scopeLabel(scope: MemoryRecord["scope"]) {
  if (scope.always) return label("scope_space");
  if (scope.projects?.length) return scope.projects.map((p) => p.name || p.id).join(" · ");
  if (scope.topic) return scope.topic.name || scope.topic.id;
  return label(`scope_${scopes.some((s) => s === scope.kind) ? scope.kind : "limited"}`);
}

function recordPath(id: string, space: string, correct = false) {
  return `${recordsPath}/${enc(id)}${correct ? "/correct" : ""}?space=${enc(space)}`;
}

type PageState = { key: string; data?: MemoryRecordsResponse; error?: string; missing?: boolean; loading: boolean };

function useMemoryRecords(params: string, auth: MemoryRecordAuth, current: () => boolean, reloadKey = 0) {
  const [version, setVersion] = useState(0);
  const [state, setState] = useState<PageState>({ key: "", loading: true });
  const [spaces, setSpaces] = useState<RecordRef[]>([]);
  const [moreBusy, setMoreBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  const moreRequest = useRef<AbortController | null>(null);
  const key = JSON.stringify([params, version, reloadKey]);
  const reload = useCallback(() => setVersion((n) => n + 1), []);
  useEffect(() => onHubEvent("hello", reload), [reload]);
  useEffect(() => {
    const ac = new AbortController();
    request.current = ac;
    setState({ key, loading: true });
    setMoreBusy(false);
    api<MemoryRecordsResponse>(`${recordsPath}?${params}`, { ...auth, signal: ac.signal, dedupe: false }).then(
      (data) => {
        if (ac.signal.aborted || !current()) return;
        setSpaces(data.spaces ?? []);
        setState({ key, loading: false, data });
      },
      (err) => {
        if (ac.signal.aborted || !current() || isAbort(err)) return;
        setState({ key, loading: false, error: errorText(err), missing: err instanceof ApiError && err.status === 404 && err.code !== "memory_record_gone" });
      },
    );
    return () => {
      ac.abort();
      moreRequest.current?.abort();
      moreRequest.current = null;
    };
  }, [key, params, auth, current]);
  const view = state.key === key ? state : { key, loading: true } as PageState;
  const loadMore = async () => {
    const next = view.data?.next;
    if (!next || moreRequest.current || !current()) return;
    const ac = new AbortController();
    moreRequest.current = ac;
    const base = request.current;
    setMoreBusy(true);
    try {
      const data = await api<MemoryRecordsResponse>(`${recordsPath}?${params}&after=${enc(next)}`, { ...auth, signal: ac.signal, dedupe: false });
      if (ac.signal.aborted || base !== request.current || !current()) return;
      setState((old) => {
        if (old.key !== key || !old.data) return old;
        const seen = new Set(old.data.records.map((r) => r.id));
        return { key, loading: false, data: { ...data, records: [...old.data.records, ...data.records.filter((r) => !seen.has(r.id))] } };
      });
    } catch (err) {
      if (!ac.signal.aborted && base === request.current && current()) {
        setState((old) => old.key === key ? { ...old, error: errorText(err) } : old);
      }
    } finally {
      if (moreRequest.current === ac) {
        moreRequest.current = null;
        setMoreBusy(false);
      }
    }
  };
  return { ...view, spaces, reload, loadMore, moreBusy };
}

function RecordRow({ record, onOpen }: { record: MemoryRecord; onOpen: () => void }) {
  return (
    <button type="button" onClick={onOpen} className="touch-hit flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover">
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 break-words text-meta font-medium text-ink">{record.title || kindLabel(record.kind)}</span>
          <TonePill>{kindLabel(record.kind)}</TonePill>
          <TonePill>{statusLabel(record.status)}</TonePill>
        </div>
        {record.text !== record.title && <p className="mt-1 line-clamp-2 break-words text-meta text-ink-2">{record.description || record.text}</p>}
        <p className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-label text-ink-3">
          <span>{scopeLabel(record.scope)}</span>
          <span>{sourceLabel(record.source.kind)}</span>
          {record.updated_at && <span>{ago(record.updated_at)}</span>}
        </p>
      </div>
      <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
    </button>
  );
}

function SourceNotice({ sources: unavailable, onRetry }: { sources: RecordSource[]; onRetry: () => void }) {
  return (
    <div role="status" className="flex flex-wrap items-center gap-2 rounded-control bg-field px-3 py-2 text-label text-ink-2">
      <span className="min-w-0 flex-1">{label("partial", { sources: unavailable.map(sourceLabel).join(" · ") })}</span>
      <Button tone="quiet" size="sm" onClick={onRetry}>{label("retry")}</Button>
    </div>
  );
}

function RecordScopeDetail({ record, spaces }: { record: MemoryRecord; spaces: RecordRef[] }) {
  const s = record.scope;
  const where = s.where;
  const names = (places: { name?: string; id: string }[] | undefined) => places?.map((p) => p.name || p.id).join(" · ");
  const rows = [
    [label("privacy_space"), spaceLabel(s.space, spaces)],
    [label("scope"), scopeLabel(s)],
    [label("projects"), names(s.projects)],
    [label("topic"), s.topic?.name],
    [label("personal"), s.personal ? label("personal_only") : undefined],
    [label("machines"), s.machines?.join(" · ")],
    [label("executor"), s.executor && s.executor !== "any" ? label(`executor_${["assistant", "system"].includes(s.executor) ? s.executor : "unknown"}`) : undefined],
    [label("repos"), s.repos?.join(" · ")],
    [label("dirs"), s.dirs?.join(" · ")],
    [label("places"), names(where?.places)],
    [label("excluded"), names(where?.excluded)],
    [label("reincluded"), names(where?.reincluded)],
    [label("actors"), s.who?.executors?.map((v) => label(`actor_${["main", "leader", "worker", "background", "assistant", "system"].includes(v) ? v : "unknown"}`)).join(" · ")],
    [label("valid_from"), s.when?.start],
    [label("valid_until"), s.when?.end?.label || s.when?.end?.date || (s.when?.end?.event === "todo_closed" ? label("until_task_closed") : undefined)],
  ];
  return (
    <dl className="grid gap-2 text-label">
      {rows.filter(([, value]) => Boolean(value)).map(([key, value]) => (
        <div key={key} className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <dt className="shrink-0 text-ink-3">{key}</dt>
          <dd className="min-w-0 break-all text-ink">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

function RecordDialog({ id, space, auth, current, spaces, onClose, onChanged }: {
  id: string;
  space: string;
  auth: MemoryRecordAuth;
  current: () => boolean;
  spaces: RecordRef[];
  onClose: () => void;
  onChanged: () => void;
}) {
  const [record, setRecord] = useState<MemoryRecord>();
  const [error, setError] = useState("");
  const [retry, setRetry] = useState(0);
  const [mode, setMode] = useState<"read" | "correct" | "forget">("read");
  const [draft, setDraft] = useState("");
  const [busy, setBusy] = useState(false);
  const pending = useRef(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  useEffect(() => {
    const ac = new AbortController();
    setError("");
    setRecord(undefined);
    api<MemoryRecord>(recordPath(id, space), { ...auth, signal: ac.signal, dedupe: false }).then(
      (row) => {
        if (ac.signal.aborted || !current()) return;
        if (row.id === id && row.scope.space === space) setRecord(row);
        else setError(label("changed"));
      },
      (err) => !ac.signal.aborted && current() && setError(errorText(err)),
    );
    return () => ac.abort();
  }, [id, space, auth, current, retry]);

  const change = async () => {
    if (!record?.revision || pending.current || !current() || mode === "read") return;
    const edit = mode === "correct" && record.actions.correct === "edit";
    if (edit && (!draft.trim() || draft === record.text)) return;
    pending.current = true;
    setBusy(true);
    setError("");
    try {
      await api(recordPath(id, space, mode === "correct"), {
        ...auth, method: mode === "correct" ? "POST" : "DELETE",
        json: { revision: record.revision, ...(edit ? { text: draft } : {}) },
      });
      if (!mounted.current || !current()) return;
      toast(label(mode === "correct" ? "corrected" : "forgotten"), "ok");
      onChanged();
      onClose();
    } catch (err) {
      if (mounted.current && current()) setError(errorText(err));
    } finally {
      pending.current = false;
      if (mounted.current) setBusy(false);
    }
  };

  const edit = mode === "correct" && record?.actions.correct === "edit";
  const canCorrect = !!record?.revision && (record.actions.correct === "edit" || record.actions.correct === "mark_wrong");
  const canForget = !!record?.revision && (record.actions.forget === "delete_file" || record.actions.forget === "retire");
  const close = () => { if (!pending.current) onClose(); };
  const footer = mode === "read" ? (
    <>
      <Button tone="quiet" onClick={close}>{t("common.close")}</Button>
      {canCorrect && <Button tone="secondary" onClick={() => { setError(""); setDraft(record.text); setMode("correct"); }}>{label("correct")}</Button>}
      {canForget && <Button tone="secondary" className="text-red" onClick={() => { setError(""); setMode("forget"); }}>{label("forget")}</Button>}
    </>
  ) : (
    <>
      <Button tone="quiet" disabled={busy} onClick={() => { setMode("read"); setError(""); }}>{t("common.cancel")}</Button>
      <Button tone={mode === "forget" ? "danger" : "primary"} busy={busy} disabled={edit && (!draft.trim() || draft === record?.text)} onClick={() => void change()}>
        {mode === "forget" ? label("forget") : edit ? t("common.save") : label("mark_wrong")}
      </Button>
    </>
  );
  const source = record?.source;
  return (
    <Dialog open title={record?.title || label("details")} onClose={close} footer={footer} width={640}>
      {!record ? error ? <ErrorBox text={error} onRetry={() => setRetry((n) => n + 1)} /> : <Loading /> : (
        <div className="flex flex-col gap-4">
          <div className="flex flex-wrap gap-1.5">
            <TonePill>{kindLabel(record.kind)}</TonePill>
            <TonePill>{statusLabel(record.status)}</TonePill>
            {record.updated_at && <span className="self-center text-label text-ink-3">{ago(record.updated_at)}</span>}
          </div>
          {edit ? (
            <Field label={label("correction_text")}>
              <textarea aria-label={label("correction_text")} autoFocus rows={6} className={textareaClass} maxLength={record.actions.max_characters} value={draft} disabled={busy} onChange={(e) => setDraft(e.target.value)} />
            </Field>
          ) : (
            <>
              <Markdown text={record.text} />
              {record.truncated && <p className="text-label text-ink-3">{label("truncated")}</p>}
            </>
          )}
          {mode === "correct" && !edit && <p className="text-meta text-ink-2">{label("mark_wrong_detail")}</p>}
          {mode === "forget" && <p className="text-meta text-ink-2">{label(record.actions.forget === "delete_file" ? "forget_file_detail" : "retire_detail")}</p>}
          {mode === "read" && (
            <>
              <section className="border-t border-line pt-3">
                <SectionTitle title={label("scope")} />
                <RecordScopeDetail record={record} spaces={spaces} />
              </section>
              <section className="min-w-0 border-t border-line pt-3">
                <SectionTitle title={label("source")} />
                <p className="break-words text-meta text-ink">{sourceLabel(record.source.kind)}{source?.name ? ` · ${source.name}` : ""}</p>
                {source?.quote && <blockquote className="mt-2 whitespace-pre-wrap break-words border-l-2 border-line-strong pl-3 text-meta text-ink-2">{source.quote}</blockquote>}
                {source?.location && <p className="mt-2 break-all text-label text-ink-3">{source.location}</p>}
                {source?.kb_kind && source.kb_id && <a className="mt-2 block text-meta text-accent-ink" href={href({ name: "kb", kind: source.kb_kind, id: source.kb_id })} onClick={(e) => onPlainClick(e, () => { onClose(); navigate({ name: "kb", kind: source.kb_kind, id: source.kb_id }); })}>{label("open_knowledge")}</a>}
                {source?.machine && source.session && <a className="mt-2 block text-meta text-accent-ink" href={href({ name: "session", mid: source.machine, sid: source.session, at: source.message })}>{label("open_conversation")}</a>}
                {source?.todo_ids?.map((todo, index) => <a key={todo} className="mt-2 block text-meta text-accent-ink" href={`/todos?id=${enc(todo)}`}>{label("open_task", { number: index + 1 })}</a>)}
                {!source?.location && !source?.quote && !source?.kb_id && !source?.session && !source?.todo_ids?.length && <p className="mt-1 text-label text-ink-3">{label("source_unavailable")}</p>}
              </section>
              {!canCorrect && !canForget && <p className="text-label text-ink-3">{label("read_only")}</p>}
            </>
          )}
          {error && <div role="alert" className="text-meta text-red">{error}</div>}
        </div>
      )}
    </Dialog>
  );
}

export function MemoryRecordsPage({ project, onToggleSidebar }: { project?: string; onToggleSidebar: () => void }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const picked = useChosenManager();
  const knownDefault = useKnownDefault();
  const manager = picked ?? knownDefault;
  const supported = useMemoryRecordsAvailable();
  return (
    <section className="flex h-full min-h-0 min-w-0 flex-1 flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        <IconButton icon="sidebar" label={t("knowledge-kblist.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <h1 className="flex-1 truncate text-meta font-semibold text-ink">{t("knowledge-kblist.title")}</h1>
        <Button tone="secondary" icon="branch" title={t("knowledge-kblist.map_title")} onClick={() => navigate({ name: "kb", kind: "map" })}>{t("knowledge-kblist.map")}</Button>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto w-full max-w-[760px] px-3 py-3 sm:px-4">
          <KnowledgeKinds kind={MEMORY_RECORDS_KIND} />
          {!supported ? <p className="mt-6 text-meta text-ink-3">{label("unsupported")}</p> : !manager || !getToken() ? <Loading /> :
            <OwnedMemoryRecords key={JSON.stringify([owner, manager, project])} owner={owner} manager={manager} initialProject={project} />}
        </div>
      </div>
    </section>
  );
}

function OwnedMemoryRecords({ owner, manager, initialProject }: { owner: string; manager: string; initialProject?: string }) {
  const [token] = useState(getToken);
  const auth = useMemo(() => ({ token, tokenOwner: owner, headers: { [MANAGER_HEADER]: manager } }), [token, owner, manager]);
  const current = useCallback(() => credentialOwner() === owner && shownManager() === manager, [owner, manager]);
  const [space, setSpace] = useState("");
  const [project, setProject] = useState(initialProject ?? "");
  const [scope, setScope] = useState("");
  const [kind, setKind] = useState("");
  const [status, setStatus] = useState("current");
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState("");
  const [opened, setOpened] = useState<string>();
  const params = new URLSearchParams({ space, project, scope, kind, status, q: search }).toString();
  const page = useMemoryRecords(params, auth, current);
  const choices = page.data?.projects ?? [];
  const spaces = page.spaces.length ? page.spaces : [{ id: "", name: "" }];
  return (
    <div className="mt-4 flex flex-col gap-3 pb-12" data-testid="memory-records">
      <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => { e.preventDefault(); setSearch(query.trim()); }}>
        <input type="search" aria-label={label("search")} placeholder={label("search")} className={`${inputClass} min-w-0 flex-1`} value={query} onChange={(e) => { setQuery(e.target.value); if (!e.target.value) setSearch(""); }} />
        <Button tone="secondary" icon="search" type="submit">{label("search_button")}</Button>
      </form>
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
        <label className="min-w-0 text-label text-ink-3">
          {label("privacy_space")}
          <select className={inputClass} value={space} onChange={(e) => { setOpened(undefined); setSpace(e.target.value); setProject(""); setScope(""); }}>
            {spaces.map((s) => <option key={s.id} value={s.id}>{spaceLabel(s.id, spaces)}</option>)}
          </select>
        </label>
        <label className="min-w-0 text-label text-ink-3">
          {label("category")}
          <select className={inputClass} value={kind} onChange={(e) => setKind(e.target.value)}>
            <option value="">{label("all_categories")}</option>
            {kinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
          </select>
        </label>
        <label className="min-w-0 text-label text-ink-3">
          {label("scope")}
          <select className={inputClass} value={scope} onChange={(e) => setScope(e.target.value)}>
            <option value="">{label("all_scopes")}</option>
            {scopes.map((s) => <option key={s} value={s}>{label(`scope_${s}`)}</option>)}
          </select>
        </label>
        <label className="min-w-0 text-label text-ink-3">
          {label("projects")}
          <select className={inputClass} value={project} onChange={(e) => setProject(e.target.value)}>
            <option value="">{label("all_projects")}</option>
            {project && !choices.some((p) => p.id === project) && <option value={project}>{project}</option>}
            {choices.map((p) => <option key={p.id} value={p.id}>{p.name || p.id}</option>)}
          </select>
        </label>
        <label className="min-w-0 text-label text-ink-3">
          {label("status")}
          <select className={inputClass} value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="current">{label("current_records")}</option>
            <option value="">{label("all_statuses")}</option>
            {states.map((s) => <option key={s} value={s}>{statusLabel(s)}</option>)}
          </select>
        </label>
      </div>
      {page.loading && <Loading />}
      {page.error && <ErrorBox text={page.missing ? label("unsupported") : page.error} onRetry={page.reload} />}
      {!!page.data?.unavailable?.length && <SourceNotice sources={page.data.unavailable} onRetry={page.reload} />}
      {page.data && page.data.records.length > 0 && (
        <Card>
          {page.data.records.map((record) => <RecordRow key={record.id} record={record} onOpen={() => setOpened(record.id)} />)}
          {page.data.next && <div className="px-3 py-2"><Button tone="quiet" busy={page.moreBusy} onClick={() => void page.loadMore()}>{label("more")}</Button></div>}
        </Card>
      )}
      {page.data && !page.data.records.length && !page.data.unavailable?.length && <p className="py-10 text-center text-meta text-ink-3">{label("empty")}</p>}
      {opened && <RecordDialog key={opened} id={opened} space={space} spaces={spaces} auth={auth} current={current} onClose={() => setOpened(undefined)} onChanged={page.reload} />}
    </div>
  );
}

/** The project detail reads the same projection, restricted to this project. */
export function ProjectMemoryRecords(props: { project: string; auth: MemoryRecordAuth; current: () => boolean; reloadKey: number }) {
  const available = useMemoryRecordsAvailable();
  return available ? <ProjectMemorySummary {...props} /> : null;
}

function ProjectMemorySummary({ project, auth, current, reloadKey }: { project: string; auth: MemoryRecordAuth; current: () => boolean; reloadKey: number }) {
  const params = new URLSearchParams({ space: "", project, status: "current", limit: "4" }).toString();
  const page = useMemoryRecords(params, auth, current, reloadKey);
  const [opened, setOpened] = useState<string>();
  if (page.loading || page.missing || (!page.data?.records.length && !page.data?.unavailable?.length && !page.error)) return null;
  const route = { name: "kb" as const, kind: MEMORY_RECORDS_KIND, id: project };
  return (
    <section data-testid="project-memory-records">
      <SectionTitle title={label("title")} right={
        <a className="shrink-0 text-label text-accent-ink hover:underline" href={href(route)} onClick={(e) => onPlainClick(e, () => navigate(route))}>{label("view_all")}</a>
      } />
      {page.error && <ErrorBox text={page.error} onRetry={page.reload} />}
      {!!page.data?.unavailable?.length && <SourceNotice sources={page.data.unavailable} onRetry={page.reload} />}
      {!!page.data?.records.length && <Card>
        {page.data.records.map((record) => <RecordRow key={record.id} record={record} onOpen={() => setOpened(record.id)} />)}
      </Card>}
      {opened && <RecordDialog key={opened} id={opened} space="" spaces={page.spaces} auth={auth} current={current} onClose={() => setOpened(undefined)} onChanged={page.reload} />}
    </section>
  );
}
