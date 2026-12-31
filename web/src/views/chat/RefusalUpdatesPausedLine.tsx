// Single compact status line shown over the composer when automatic deliveries to an assistant conversation are
// paused after a provider safety refusal. Loaded lazily so non-refused conversations pay no initial bundle cost.
import { useEffect, useId, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, enc } from "../../lib/api";
import type { Session } from "../../lib/types";
import { Button, Dialog, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { isAccountRestrictedSession, startRelayDeliverFlight, useRelayDeliverInFlight } from "./relay-deliver-flight";

export function RefusalUpdatesPausedLine({
  session,
  canEdit = true,
  offline = false,
  accountRestricted = false,
}: {
  session: Session;
  canEdit?: boolean;
  offline?: boolean;
  accountRestricted?: boolean;
}) {
  const [confirmOpen, setConfirmOpen] = useState(false);
  const confirmDescId = useId();
  const resuming = useRelayDeliverInFlight(session.session_id);
  const canResume = canEdit && !(accountRestricted || isAccountRestrictedSession(session));
  // The conversation shown now: an answer that comes after the owner moved on is not told in another conversation.
  const shown = useRef<string | null>(null);
  useEffect(() => {
    shown.current = session.session_id;
    setConfirmOpen(false);
    return () => {
      shown.current = null;
    };
  }, [session.session_id]);
  useEffect(() => {
    if ((!canResume || offline) && !resuming) setConfirmOpen(false);
  }, [canResume, offline, resuming]);
  if (!session.assistant || !session.updates_paused) return null;
  const count = Math.max(0, session.updates_paused_count ?? 0);
  const pausedLabel = t("chat-refusal.updates_paused");
  const waitingLabel = count > 0 ? t("chat-refusal.updates_waiting", { count }) : "";
  const openConfirm = () => {
    if (!canResume || offline || resuming) return;
    setConfirmOpen(true);
  };
  const closeConfirm = () => {
    if (resuming) return;
    setConfirmOpen(false);
  };
  const recover = async () => {
    if (!canResume || offline) return;
    const asked = session.session_id;
    const releaseFlight = startRelayDeliverFlight(asked, "resume");
    if (!releaseFlight) return;
    try {
      await api<{ queued_count: number }>(
        `/assistant/conversations/${enc(asked)}/relays/deliver`,
        { method: "POST" },
      );
      if (shown.current === asked) {
        setConfirmOpen(false);
        toast(t("chat-refusal.updates_resumed"), "ok");
      }
    } catch {
      if (shown.current === asked) {
        setConfirmOpen(false);
        toast(t("chat-refusal.updates_resume_failed"), "error");
      }
    } finally {
      releaseFlight();
    }
  };
  return (
    <>
      <div
        role="status"
        data-testid="refusal-updates-paused"
        className="flex min-h-9 shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-1.5 rounded-card bg-surface px-3 py-1.5 text-label text-ink-2 shadow-hairline"
      >
        <span className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 leading-snug">
          <Icon name="warning" size={13} className="shrink-0 text-attention" />
          <span data-testid="refusal-paused-label">{pausedLabel}</span>
          {waitingLabel && (
            <span data-testid="refusal-waiting-count" className="shrink-0 whitespace-nowrap font-medium text-ink">
              · {waitingLabel}
            </span>
          )}
        </span>
        {/* Dedicated action cluster leaving room for a sibling rewind action beside Resume updates; wraps cleanly when narrow. */}
        <span data-testid="refusal-updates-actions" className="ml-auto flex shrink-0 flex-wrap items-center justify-end gap-1.5">
          {canResume && (
            <Button
              size="sm"
              tone="secondary"
              className="touch-hit whitespace-nowrap"
              testId="resume-updates"
              busy={resuming}
              disabled={offline || resuming}
              onClick={openConfirm}
            >
              {t("chat-refusal.resume_updates")}
            </Button>
          )}
        </span>
      </div>
      <Dialog
        open={confirmOpen && canResume && (!offline || resuming)}
        onClose={closeConfirm}
        closeOnBack
        title={t("chat-refusal.resume_updates_confirm_title")}
        describedBy={confirmDescId}
        footer={
          <>
            <Button
              tone="quiet"
              testId="cancel-resume-updates"
              disabled={resuming}
              onClick={closeConfirm}
            >
              {t("common.cancel")}
            </Button>
            <Button
              tone="primary"
              testId="confirm-resume-updates"
              busy={resuming}
              disabled={offline || resuming}
              onClick={() => void recover()}
            >
              {t("chat-refusal.resume_updates")}
            </Button>
          </>
        }
      >
        <p id={confirmDescId} data-testid="resume-updates-confirm-body" className="text-meta leading-relaxed text-ink-2">
          {t("chat-refusal.resume_updates_confirm_body")}
        </p>
      </Dialog>
    </>
  );
}
