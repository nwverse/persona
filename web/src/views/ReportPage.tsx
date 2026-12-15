// Task-private Markdown report page for decision/acceptance card links (#32747). The server
// stored the local report's bytes under the task; this page fetches them with the normal
// authenticated API and renders the full text with the shared Markdown renderer.
import { useCallback, useEffect, useState } from "react";
import { t } from "../i18n";
import { apiBlob, errorText, isAbort } from "../lib/api";
import { navigate, type Route } from "../lib/router";
import { MANAGER_HEADER, defaultManager } from "../lib/manager-choice";
import { Markdown } from "../ui/Markdown";
import { Button, Loading } from "../ui/atoms";
import { Icon } from "../ui/icons";

type ReportRoute = Extract<Route, { name: "report" }>;

type Phase = { kind: "loading" } | { kind: "ready"; text: string; mime: string } | { kind: "error"; message: string; notFound?: boolean };

export function ReportPage({ route }: { route: ReportRoute }) {
  const [phase, setPhase] = useState<Phase>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);
  const manager = route.manager ?? defaultManager();

  const load = useCallback(async () => {
    const ac = new AbortController();
    setPhase({ kind: "loading" });
    try {
      const path = `/todos/${encodeURIComponent(route.todoId)}/reports/${encodeURIComponent(route.reportId)}`;
      const blob = await apiBlob(path, {
        signal: ac.signal,
        headers: { [MANAGER_HEADER]: manager },
      });
      const text = await blob.text();
      if (ac.signal.aborted) return;
      setPhase({ kind: "ready", text, mime: blob.type });
    } catch (err) {
      if (ac.signal.aborted || isAbort(err)) return;
      const status = (err as { status?: number })?.status;
      setPhase({ kind: "error", message: errorText(err), notFound: status === 404 });
    }
    return () => ac.abort();
  }, [route.todoId, route.reportId, manager, attempt]);

  useEffect(() => {
    void load();
  }, [load]);

  const download = useCallback(() => {
    if (phase.kind !== "ready") return;
    const url = URL.createObjectURL(new Blob([phase.text], { type: phase.mime }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${route.reportId}.md`;
    a.click();
    URL.revokeObjectURL(url);
  }, [phase, route.reportId]);

  return (
    <main className="mx-auto flex min-h-dvh w-full max-w-3xl flex-col bg-bg px-4 py-6 sm:px-8">
      <header className="mb-4 flex items-center justify-between gap-3">
        <button
          type="button"
          onClick={() => navigate({ name: "todos", id: route.todoId }, true)}
          className="inline-flex min-w-0 items-center gap-1.5 rounded-control text-label font-medium text-accent-ink hover:underline"
        >
          <Icon name="back" size={14} />
          <span className="truncate">{t("report.back_to_task")}</span>
        </button>
        {phase.kind === "ready" && (
          <Button tone="secondary" icon="download" onClick={download}>
            {t("report.download")}
          </Button>
        )}
      </header>

      {phase.kind === "loading" && (
        <div className="flex flex-1 items-center justify-center py-24">
          <Loading label={t("report.loading")} />
        </div>
      )}

      {phase.kind === "error" && (
        <div className="flex flex-col items-center gap-3 py-24 text-center">
          <Icon name="info" size={22} className="text-red" />
          <p className="text-meta text-red" role="alert">
            {phase.notFound ? t("report.not_found") : t("report.failed", { error: phase.message })}
          </p>
          <div className="flex flex-wrap justify-center gap-2">
            <Button tone="primary" onClick={() => setAttempt((n) => n + 1)}>
              {t("report.retry")}
            </Button>
            <Button tone="secondary" onClick={() => navigate({ name: "todos", id: route.todoId }, true)}>
              {t("report.back_to_task")}
            </Button>
          </div>
        </div>
      )}

      {phase.kind === "ready" && (
        <article className="rounded-card bg-surface p-5 shadow-card sm:p-8">
          {phase.mime.includes("plain") ? (
            <pre className="whitespace-pre-wrap break-words font-mono text-[13px] leading-relaxed text-ink">{phase.text}</pre>
          ) : (
            <Markdown text={phase.text} />
          )}
        </article>
      )}
    </main>
  );
}
