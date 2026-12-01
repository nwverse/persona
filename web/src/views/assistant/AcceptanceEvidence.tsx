import { formatDate, t } from "../../i18n";
import { fileThumbURL } from "../../lib/api";
import { evidenceAuthorLabel } from "../../lib/evidence-author";
import { fileName, isWindowsDrivePath } from "../../lib/files";
import { openPanel } from "../../lib/panel";
import type { ChecklistEntry } from "../../lib/supervision";
import { normalizedPR, PR_STATUS_FRESH_MS, type Todo } from "../../lib/todos";
import { Markdown } from "../../ui/Markdown";
import { ReplyFiles } from "../chat/FileCards";

export function evidenceURL(value?: string): string | undefined {
  try {
    const url = new URL(value ?? "");
    return ["http:", "https:"].includes(url.protocol) && !url.username && !url.password ? url.href : undefined;
  } catch { return undefined; }
}

/** Keep claims and dated external observations side by side; never infer a merge from prose. */
export function AcceptanceEvidence({ todo, entry }: { todo: Todo; entry: ChecklistEntry }) {
  const artifacts = entry.artifacts ?? [];
  const urls = new Set([
    ...(entry.evidence?.match(/https?:\/\/[^\s<>"')]+/g) ?? []),
    ...artifacts.filter((a) => a.kind === "pr").map((a) => a.url ?? ""),
  ].map(normalizedPR));
  const facts = [todo.pr_status, ...(todo.other_prs ?? [])].filter((p) => p && urls.has(normalizedPR(p.url)));
  const agent = todo.agents?.find((a) => !a.dismissed_at && entry.by === `agent:${a.machine_id}/${a.session_id}`);
  return (
    <div className="flex min-w-0 flex-col gap-2 text-meta text-ink-2 select-text [overflow-wrap:anywhere]">
      {entry.evidence && <Markdown text={entry.evidence} small />}
      {agent && entry.evidence && <ReplyFiles text={entry.evidence} mid={agent.machine_id} cwd={agent.cwd} onOpenFile={(file) => openPanel({ kind: "file", mid: agent.machine_id, path: file.path, readOnly: true })} />}
      {entry.by && <span>{entry.by.startsWith("agent:") ? t("todos.acceptance_agent") : entry.by.startsWith("supervisor:") ? t("todos.acceptance_supervisor") : evidenceAuthorLabel(entry.by)}</span>}
      {facts.map((p) => {
        if (!p) return null;
        const age = Date.now() - Date.parse(p.checked_at);
        const known = p.state === "merged" || age >= 0 && age <= PR_STATUS_FRESH_MS;
        const state = !known ? "unknown" : p.state === "merged" ? "merged" : p.state === "closed" ? "closed" : p.conflicts ? "conflicts" : "review";
        return <div key={p.url} data-testid="acceptance-pr" className="flex flex-wrap gap-2">
          <a href={evidenceURL(p.url)} target="_blank" rel="noopener noreferrer" className="text-accent underline">{p.title || p.url}</a>
          <span>{t(`todos.acceptance_${state}`)}</span>
          <time dateTime={p.checked_at}>{t("todos.acceptance_observed", { time: formatDate(p.checked_at, { dateStyle: "short", timeStyle: "short" }) })}</time>
        </div>;
      })}
      {artifacts.map((a, i) => {
        const url = evidenceURL(a.url);
        // Files use the normal authenticated viewer and only a computer linked to this task.
        const linked = todo.agents?.find((agent) => agent.machine_id === a.machine_id && !agent.dismissed_at);
        if ((a.kind === "file" || a.kind === "image") && linked && a.path && (a.path.startsWith("/") || isWindowsDrivePath(a.path) || /^\\\\[^\\/]+[\\/][^\\/]+/.test(a.path))) {
          const path = a.path;
          return <button key={i} type="button" className="touch-hit flex min-w-0 flex-col items-start gap-1 text-accent" onClick={() => openPanel({ kind: "file", mid: linked.machine_id, path, readOnly: true })}>
            {a.kind === "image" && <img src={fileThumbURL(linked.machine_id, path)} alt={a.label || fileName(path) || ""} loading="lazy" className="h-24 max-w-full rounded-control object-contain" />}
            <span>{a.label || fileName(path)}</span>
          </button>;
        }
        if (a.kind === "deploy") return <span key={i}>{t("todos.acceptance_build")}: <code>{a.current_build || t("todos.acceptance_unknown")}</code>{a.build && <span> · {t("todos.acceptance_recorded_build")}: <code>{a.build}</code></span>}</span>;
        if (url && a.kind === "pr" && !facts.some((p) => p && normalizedPR(p.url) === normalizedPR(url))) return <div key={i}><a href={url} target="_blank" rel="noopener noreferrer" className="text-accent underline">{a.label || url}</a> · {t("todos.acceptance_unknown")}</div>;
        if (url && a.kind !== "pr") return <a key={i} href={url} target="_blank" rel="noopener noreferrer" className="text-accent underline">{a.label || url}</a>;
        return null;
      })}
    </div>
  );
}
