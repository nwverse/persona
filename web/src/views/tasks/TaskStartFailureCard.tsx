// The task page's "Start failed" card (#24265), for everyone whose task did not start: why in plain words, by its code
// first, as the to-do surfaces say it (lib/start-retry startFailureCodeLine, then lib/start-failure startFailurePlain),
// what helps when a plain Retry cannot, "Use … instead" when the hub suggests another launcher of that computer
// (#10365), Retry only where the hub says it can help, and the facts with the hub's own words under Details › Original
// (docs/design/DESIGN_SYSTEM.md 3.10.1, "Failed-start remedies"). An older hub sends no start_failure: its card says
// what the text says and keeps Retry, as before.
import { useState } from "react";
import type { TaskStartFailure } from "../../features/tasks";
import { t } from "../../i18n";
import { startFailurePlain } from "../../lib/start-failure";
import { retryLauncher, startFailureCodeLine, startFailureHelp } from "../../lib/start-retry";
import { useStore } from "../../lib/store";
import { Button } from "../../ui/atoms";
import { Disclosure, DisclosureButton, DisclosurePanel } from "../../ui/Disclosure";
import { ErrorDetailsText } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";

export function TaskStartFailureCard({
  startError,
  failure,
  retryWith,
  canWrite,
  busy,
  onRetry,
}: {
  /** The hub's words for why it did not start (the task's start_error). */
  startError: string;
  /** Its code, computer and whether Retry can help; absent from an older hub. */
  failure?: TaskStartFailure | null;
  /** The other launchers of its computer a Retry may start it with. */
  retryWith?: string[];
  canWrite: boolean;
  /** The page's action on its way ("retry", "retry-launcher"), if any. */
  busy: string | null;
  /** Retry, on `launcher` when given ("Use … instead"). */
  onRetry: (launcher?: string) => void;
}) {
  const features = useStore((s) => s.features);
  const [open, setOpen] = useState(false);
  const coded = failure?.code ? { error_code: failure.code, error_args: failure.args } : undefined;
  const plain = startFailurePlain(startError);
  const line = startFailureCodeLine(coded, failure?.machine) ?? plain ?? t("tasks-core.start_failed_unknown");
  const help = startFailureHelp(coded);
  const instead = failure ? retryLauncher({ retry_with: retryWith }, features) : undefined;
  const canRetry = failure ? failure.retry : true;
  const facts = [
    failure?.machine && { label: t("tasks-core.start_detail_computer"), value: failure.machine },
    failure?.args?.launcher && { label: t("tasks-core.start_detail_launcher"), value: failure.args.launcher },
    failure?.args?.directory && { label: t("tasks-core.start_detail_folder"), value: failure.args.directory },
  ].filter((f): f is { label: string; value: string } => Boolean(f));
  // the hub's words are already the line (its own sentence, nothing coded): nothing more to unfold
  const original = startError.trim() && startError.trim() !== line ? startError : undefined;
  const hasDetails = facts.length > 0 || original !== undefined;
  const actions = canWrite && (instead || canRetry);
  return (
    <section className="tasks-core-card flex flex-col gap-2" data-emphasis="danger" data-testid="task-start-error" data-start-code={failure?.code || undefined}>
      <div className="flex items-center gap-2 text-meta font-semibold text-ink">
        <Icon name="alertCircle" size={15} className="shrink-0 text-red" />
        <span>{t("tasks-core.start_failed_title")}</span>
      </div>
      <p className="text-meta text-ink [overflow-wrap:anywhere]" data-testid="task-start-error-line">{line}</p>
      {help && <p className="text-meta text-ink-2 [overflow-wrap:anywhere]" data-testid="task-start-error-help">{help}</p>}
      {(actions || hasDetails) && (
        <div className="flex flex-wrap items-center gap-2 pt-1">
          {canWrite && instead && (
            <Button tone="secondary" size="sm" icon="retry" busy={busy === "retry-launcher"} disabled={busy !== null && busy !== "retry-launcher"} onClick={() => onRetry(instead)} data-retry-launcher={instead}>
              {t("assistant-task-actions.use_launcher_instead", { launcher: instead })}
            </Button>
          )}
          {canWrite && canRetry && (
            <Button tone="secondary" size="sm" icon="retry" busy={busy === "retry"} disabled={busy !== null && busy !== "retry"} onClick={() => onRetry()} testId="task-start-retry">
              {t("tasks-core.retry_start")}
            </Button>
          )}
          {hasDetails && (
            <DisclosureButton kind={facts.length ? "details" : "raw"} open={open} onToggle={() => setOpen((o) => !o)} testId="task-start-error-details" />
          )}
        </div>
      )}
      {hasDetails && (
        <DisclosurePanel open={open}>
          {facts.length ? (
            <div className="flex flex-col gap-1.5" data-testid="task-start-error-facts">
              {facts.map((f) => (
                <div key={f.label} className="flex min-w-0 items-center gap-2 text-label leading-5">
                  <span className="w-20 shrink-0 truncate text-ink-3">{f.label}</span>
                  <span className="min-w-0 truncate text-ink-2">{f.value}</span>
                </div>
              ))}
              {original && (
                <Disclosure kind="raw" className="mt-0.5" testId="task-start-error-original">
                  <ErrorDetailsText text={original} />
                </Disclosure>
              )}
            </div>
          ) : (
            original && <ErrorDetailsText text={original} />
          )}
        </DisclosurePanel>
      )}
    </section>
  );
}
