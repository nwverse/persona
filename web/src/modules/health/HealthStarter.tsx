// Health's starter (#36574): what a new health chat opens on, in both layouts. It is the main chat's new-conversation
// screen (views/chat/ChatEmptyState.tsx) with Health's own icon, words and prompts: what the page is for, a few questions
// to start with, the checkup-report upload, and where sleep, steps and heart rate come from. A prompt fills the box and
// is not sent, so an example such as a weight can be changed first.
import type { ReactNode } from "react";
import { t } from "../../i18n";
import { Icon } from "../../ui/icons";
import { ChatEmptyState } from "../../views/chat/ChatEmptyState";

export const HEALTH_PINK = "var(--hue-pink)";

export function HealthStarter({ onPick, onUpload, uploading, uploadDisabled, inline, children }: {
  onPick: (prompt: string) => void;
  onUpload: () => void;
  uploading: boolean;
  uploadDisabled: boolean;
  /** In the home's own flow, between Today and the box. */
  inline?: boolean;
  /** Under the source line: a read that failed, with Retry. */
  children?: ReactNode;
}) {
  return (
    <ChatEmptyState
      icon="heart"
      iconColor={HEALTH_PINK}
      title={t("health.starter_title")}
      subtitle={t("health.starter_body")}
      starters={[t("health.suggestion_sleep"), t("health.suggestion_steps"), t("health.suggestion_log")]}
      actions={[{
        key: "report",
        icon: "upload",
        label: t(uploading ? "health.report_uploading" : "health.report_upload"),
        onClick: onUpload,
        disabled: uploadDisabled || uploading,
        testId: "health-starter-upload",
      }]}
      canCompose
      onPick={onPick}
      inline={inline}
      testId="health-starter"
    >
      <p className="mt-4 flex items-center justify-center gap-1.5 text-xs text-ink-3">
        <Icon name="smartphone" size={13} className="shrink-0" />
        {t("health.starter_phone")}
      </p>
      {children}
    </ChatEmptyState>
  );
}
