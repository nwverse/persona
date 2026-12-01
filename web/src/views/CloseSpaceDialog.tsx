// Close Space… (#19207): the hub's preview of closing a whole space (lib/space-close.ts), then the destructive button, as
// the iPhone's sheet (CloseSpace.swift). Each Agent says what happens to it, the workspace whether it closes and what stays;
// a busy Agent keeps the button off. Closed, the toast offers Undo for the hub's ten minutes; after that each Agent comes
// back from Archived Agents. Its own chunk, loaded when the menu opens it (CloseSpaceHost).
import { useCallback, useEffect, useState } from "react";
import { t } from "../i18n";
import { ApiError, errorText } from "../lib/api";
import { confirmSpaceClose, previewSpaceClose, undoSpaceClose, type SpaceCloseAgent, type SpaceCloseDone, type SpaceClosePreview, type SpaceCloseTarget } from "../lib/space-close";
import { refresh } from "../lib/store";
import { Button, cx, Dialog, Loading, toast } from "../ui/atoms";

type Phase = { k: "loading" } | { k: "ready"; preview: SpaceClosePreview } | { k: "failed"; message: string };

/** An error as the dialog says it: a hub without the route is told to update. */
function describe(e: unknown): string {
  return e instanceof ApiError && (e.status === 404 || e.status === 405) ? t("space-close.too_old") : errorText(e);
}

/** What happens to an Agent: the hub's reason when it gives one. */
function outcome(a: SpaceCloseAgent): string {
  if (a.outcome === "close") return t("space-close.agent_closes");
  if (a.outcome === "archive") return t("space-close.agent_archives");
  if (a.outcome === "gone") return t("space-close.agent_gone");
  return a.reason || t("space-close.agent_stays");
}

/** The toast after the close: closed, or what is still open and why. */
function doneText(d: SpaceCloseDone): string {
  const open = d.agents.find((a) => !["closed", "not_running", "gone"].includes(a.outcome));
  const reason = open?.reason ?? (d.workspace?.action === "keep" ? d.workspace.reason : undefined);
  return reason ? t("space-close.done_with", { reason }) : t("space-close.done");
}

async function undo(mid: string, token: string) {
  try {
    const r = await undoSpaceClose(mid, token);
    if (r.failed?.length) toast(t("space-close.undone_partly"), "error");
    else toast(t("space-close.restored", { count: r.restored.length }), "ok");
  } catch (e) {
    toast(describe(e), "error");
  }
  void refresh();
}

export function CloseSpaceDialog({ open, onClose, target }: { open: boolean; onClose: () => void; target: SpaceCloseTarget }) {
  const [phase, setPhase] = useState<Phase>({ k: "loading" });
  const [closing, setClosing] = useState(false);
  const load = useCallback(() => {
    setPhase({ k: "loading" });
    previewSpaceClose(target).then((preview) => setPhase({ k: "ready", preview }), (e) => setPhase({ k: "failed", message: describe(e) }));
  }, [target]);
  useEffect(() => { if (open) load(); }, [open, load]);

  const confirm = async () => {
    if (phase.k !== "ready" || !phase.preview.ready || !phase.preview.token) return;
    setClosing(true);
    try {
      const done = await confirmSpaceClose(target.machineId, phase.preview.token);
      onClose();
      void refresh();
      const token = done.undo_token;
      toast(doneText(done), "ok", token ? { label: t("space-close.undo"), run: () => void undo(target.machineId, token), durationMs: 15_000 } : undefined);
    } catch (e) {
      // busy since, the list changed, or the preview expired: the preview is read again to say so
      if (e instanceof ApiError && (e.status === 409 || e.status === 410)) load();
      else toast(describe(e), "error");
    } finally {
      setClosing(false);
    }
  };

  const ready = phase.k === "ready" && phase.preview.ready && Boolean(phase.preview.token);
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("space-close.title", { name: target.name })}
      width={480}
      footer={
        <div className="flex justify-end gap-2">
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="danger" disabled={!ready || closing} busy={closing} onClick={() => void confirm()}>{t("space-close.confirm")}</Button>
        </div>
      }
    >
      {phase.k === "loading" && <Loading />}
      {phase.k === "failed" && (
        <div className="flex flex-col items-start gap-3">
          <p className="text-meta text-red">{t("space-close.failed")}: {phase.message}</p>
          <Button size="sm" onClick={load}>{t("app.retry")}</Button>
        </div>
      )}
      {phase.k === "ready" && (
        <div className="flex flex-col gap-4">
          <section>
            <h3 className="mb-1.5 text-label font-semibold text-ink-3">{t("space-close.agents")}</h3>
            <ul className="flex flex-col">
              {phase.preview.agents.map((a) => (
                <li key={a.session_id} className="flex items-baseline gap-3 border-t border-line py-2 first:border-t-0">
                  <span className="min-w-0 flex-1 truncate text-meta text-ink">{a.title || t("space-close.an_agent")}</span>
                  <span className={cx("max-w-1/2 shrink-0 text-right text-label", a.outcome === "blocked" ? "font-medium text-orange" : "text-ink-3")}>{outcome(a)}</span>
                </li>
              ))}
            </ul>
          </section>
          {phase.preview.workspace && (
            <section>
              <h3 className="mb-1.5 text-label font-semibold text-ink-3">{t("space-close.workspace")}</h3>
              <p className="text-meta text-ink-2">{phase.preview.workspace.action === "close" ? t("space-close.workspace_closes") : phase.preview.workspace.reason || t("space-close.workspace_stays")}</p>
              {phase.preview.workspace.action === "close" && (phase.preview.workspace.dirty ?? 0) > 0 && (
                <p className="mt-1 text-meta text-orange">{t("space-close.dirty", { count: phase.preview.workspace.dirty ?? 0 })}</p>
              )}
            </section>
          )}
          <p className={cx("text-label", phase.preview.ready ? "text-ink-3" : "font-medium text-orange")}>{phase.preview.ready ? t("space-close.footer") : t("space-close.blocked")}</p>
        </div>
      )}
    </Dialog>
  );
}
