import { t } from "../../i18n";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { ItemsErrorKind } from "./useTranscript";

/** Pinned above the chat scroller when the newest `/items` page fails or times out so feed cards cannot hide it. While
 *  the computer is being updated (kind `updating`, #35788) it is not a failure: a status with a neutral mark that says
 *  so and when the chat comes back, instead of the read's error. */
export function ItemsLoadErrorNotice({
  error,
  kind = "failed",
  retrying = false,
  autoRetryPending = false,
  onRetry,
}: {
  error: string;
  kind?: ItemsErrorKind;
  retrying?: boolean;
  autoRetryPending?: boolean;
  onRetry: () => void;
}) {
  const updating = kind === "updating";
  const headline = t(
    updating
      ? "chat-chatview.items_updating"
      : kind === "timeout"
        ? "chat-chatview.items_load_timeout"
        : kind === "unavailable"
          ? "chat-chatview.items_load_unavailable"
          : "chat-chatview.items_load_failed",
  );
  const detail = updating ? t("chat-chatview.items_updating_detail") : error;
  const showDetail = Boolean(detail && detail !== headline);
  // While updating, the detail already says the chat comes back by itself.
  const showAutoRetry = autoRetryPending && !retrying && !updating;
  return (
    <div
      role={updating ? "status" : "alert"}
      data-testid="chat-items-load-error"
      data-error-kind={kind}
      className="flex shrink-0 items-start gap-2 border-b border-line bg-inset px-4 py-2 text-xs text-ink-2"
    >
      <span aria-hidden className={updating ? "mt-0.5 inline-flex shrink-0 text-ink-3" : "mt-0.5 inline-flex shrink-0 text-red"}>
        <Icon name={updating ? "clock" : "alertCircle"} size={14} />
      </span>
      <div className="min-w-0 flex-1 leading-snug">
        <div className="font-medium text-ink">{headline}</div>
        {(showDetail || showAutoRetry) && (
          <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 break-words text-ink-2">
            {showDetail && <span data-testid="chat-items-load-error-detail">{detail}</span>}
            {showAutoRetry && (
              <span data-testid="chat-items-auto-retry" className="text-ink-3">
                {t("chat-chatview.items_auto_retrying")}
              </span>
            )}
          </div>
        )}
      </div>
      <Button
        size="sm"
        tone="secondary"
        icon="retry"
        busy={retrying}
        testId="chat-items-retry"
        onClick={onRetry}
      >
        {t(retrying ? "chat-chatview.items_retrying" : "chat-chatview.retry")}
      </Button>
    </div>
  );
}

/** The middle of a chat whose first page failed to load (#28383): a page left blank under the notice reads as broken,
 *  so it says what still works, with a Retry where a thumb reaches it on a phone (the notice's is in the top corner). */
export function ItemsLoadErrorHint({
  canCompose,
  updating = false,
  retrying = false,
  onRetry,
}: {
  canCompose: boolean;
  /** The computer is being updated (#35788): nothing failed, the messages are still there. */
  updating?: boolean;
  retrying?: boolean;
  onRetry: () => void;
}) {
  return (
    <div data-testid="chat-items-load-hint" className="flex flex-col items-center gap-3 px-6 py-16 text-center">
      <p className="max-w-[32rem] text-meta leading-relaxed text-ink-3">
        {t(updating ? "chat-chatview.items_updating_hint" : canCompose ? "chat-chatview.items_load_hint_compose" : "chat-chatview.items_load_hint")}
      </p>
      <Button size="sm" tone="secondary" icon="retry" busy={retrying} testId="chat-items-retry-inline" onClick={onRetry}>
        {t(retrying ? "chat-chatview.items_retrying" : "chat-chatview.retry")}
      </Button>
    </div>
  );
}
