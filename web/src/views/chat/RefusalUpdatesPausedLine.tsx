// Single compact status line shown over the composer when automatic deliveries to an assistant conversation are
// paused after a provider safety refusal. Loaded lazily so non-refused conversations pay no initial bundle cost.
import { useState } from "react";
import { t } from "../../i18n";
import { api, enc } from "../../lib/api";
import type { Session } from "../../lib/types";
import { Button, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function RefusalUpdatesPausedLine({
  session,
  canEdit = true,
  offline = false,
}: {
  session: Session;
  canEdit?: boolean;
  offline?: boolean;
}) {
  const [resuming, setResuming] = useState(false);
  if (!session.assistant || !session.updates_paused) return null;
  const count = Math.max(0, session.updates_paused_count ?? 0);
  const pausedLabel = t("chat-refusal.updates_paused");
  const waitingLabel = count > 0 ? t("chat-refusal.updates_waiting", { count }) : "";
  const fullLabel = waitingLabel ? `${pausedLabel} · ${waitingLabel}` : pausedLabel;
  const recover = async () => {
    if (resuming) return;
    setResuming(true);
    try {
      await api<{ queued_count: number }>(
        `/assistant/conversations/${enc(session.session_id)}/relays/deliver`,
        { method: "POST" },
      );
      toast(t("chat-refusal.updates_resumed"), "ok");
    } catch {
      toast(t("chat-refusal.updates_resume_failed"), "error");
    } finally {
      setResuming(false);
    }
  };
  return (
    <div
      role="status"
      data-testid="refusal-updates-paused"
      className="flex min-h-9 shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 rounded-card bg-surface px-3 py-1.5 text-label text-ink-2 shadow-hairline"
    >
      <span className="flex min-w-0 flex-1 items-center gap-1.5" title={fullLabel}>
        <Icon name="warning" size={13} className="shrink-0 text-attention" />
        <span className="min-w-0 truncate">{pausedLabel}</span>
        {waitingLabel && (
          <span data-testid="refusal-waiting-count" className="shrink-0 whitespace-nowrap font-medium text-ink">
            · {waitingLabel}
          </span>
        )}
      </span>
      {/* Dedicated action cluster leaving room for a sibling rewind action beside Resume updates. */}
      <span data-testid="refusal-updates-actions" className="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
        {canEdit && (
          <Button
            size="sm"
            tone="secondary"
            className="touch-hit whitespace-nowrap"
            testId="resume-updates"
            busy={resuming}
            disabled={offline}
            onClick={() => void recover()}
          >
            {t("chat-refusal.resume_updates")}
          </Button>
        )}
      </span>
    </div>
  );
}
