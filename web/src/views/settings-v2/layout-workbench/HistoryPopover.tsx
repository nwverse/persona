// Local Layout History popover dialog for the Interface Layout workbench toolbar.
import { t } from "../../../i18n";
import type { UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import type { LayoutHistoryEntry } from "../interface-layout-history";
import { scopeLabelFor } from "./useWorkbenchNavigation";
import {
  formatHistoryExactTime,
  formatHistoryRelativeTime,
  formatHistorySummary,
  historyReasonLabel,
} from "./workbenchFormatters";

export interface HistoryPopoverProps {
  effectiveScope: UIPlacementScope;
  alignRight: boolean;
  historyEntries: readonly LayoutHistoryEntry[];
  currentPayloadFingerprint: string;
  confirmClearHistory: boolean;
  setConfirmClearHistory: (v: boolean) => void;
  busy: boolean;
  onClearHistory: () => void;
  onRemoveEntry: (id: string) => void;
  onRollbackSnapshot: (entry: LayoutHistoryEntry) => void;
  onClose: () => void;
}

export function HistoryPopover({
  effectiveScope,
  alignRight,
  historyEntries,
  currentPayloadFingerprint,
  confirmClearHistory,
  setConfirmClearHistory,
  busy,
  onClearHistory,
  onRemoveEntry,
  onRollbackSnapshot,
  onClose,
}: HistoryPopoverProps) {
  const nowMs = Date.now();
  return (
    <div
      className="uil-locate-menu uil-history-popover"
      data-testid="uil-history-popover"
      data-align={alignRight ? "right" : undefined}
      role="dialog"
      aria-label={t("settings-ui-layout.history_title")}
    >
      <div className="uil-pop-header">
        <div className="uil-pop-title-group">
          <Icon name="history" size={13} stroke={1.9} />
          <span className="uil-pop-title">{t("settings-ui-layout.history_title")}</span>
          <span className="uil-pop-scope-pill">{scopeLabelFor(effectiveScope)}</span>
        </div>
        <div className="uil-pop-header-actions">
          {historyEntries.length > 0 &&
            (confirmClearHistory ? (
              <>
                <button
                  type="button"
                  className="uil-pop-danger-link"
                  data-testid="uil-history-clear-confirm"
                  onClick={onClearHistory}
                >
                  {t("settings-ui-layout.history_clear_confirm")}
                </button>
                <button
                  type="button"
                  className="uil-subtle-btn"
                  onClick={() => setConfirmClearHistory(false)}
                >
                  {t("settings-ui-layout.nav_group_cancel")}
                </button>
              </>
            ) : (
              <button
                type="button"
                className="uil-subtle-btn"
                data-testid="uil-history-clear"
                onClick={() => setConfirmClearHistory(true)}
              >
                {t("settings-ui-layout.history_clear_btn")}
              </button>
            ))}
          <button
            type="button"
            className="uil-float-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onClose}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>
      </div>

      <p className="uil-pop-hint">
        {t("settings-ui-layout.history_hint", { scope: scopeLabelFor(effectiveScope) })}
      </p>

      {historyEntries.length === 0 ? (
        <p className="uil-pop-empty" data-testid="uil-history-empty">
          {t("settings-ui-layout.history_empty", { scope: scopeLabelFor(effectiveScope) })}
        </p>
      ) : (
        <div className="uil-history-list" role="list" data-testid="uil-history-list">
          {historyEntries.map((entry) => {
            const isCurrent = entry.fingerprint === currentPayloadFingerprint;
            const exact = formatHistoryExactTime(entry.createdAt, nowMs);
            const rel = formatHistoryRelativeTime(entry.createdAt, nowMs);
            const summaryText = formatHistorySummary(entry);
            return (
              <div
                key={entry.id}
                role="listitem"
                className="uil-history-item"
                data-history-entry={entry.id}
                data-history-reason={entry.reason}
                data-current={isCurrent ? "true" : undefined}
              >
                <div className="uil-history-item-main">
                  <div className="uil-history-item-top">
                    <span className="uil-history-reason">{historyReasonLabel(entry.reason)}</span>
                    <span className="uil-history-time" title={exact.full}>
                      {rel} · {exact.short}
                    </span>
                  </div>
                  <div className="uil-history-summary" title={summaryText}>
                    {summaryText}
                  </div>
                </div>
                <div className="uil-history-item-actions">
                  {isCurrent ? (
                    <span className="uil-history-current-pill">
                      {t("settings-ui-layout.history_current_badge")}
                    </span>
                  ) : (
                    <button
                      type="button"
                      className="uil-history-restore-btn"
                      data-history-restore={entry.id}
                      disabled={busy}
                      onClick={() => onRollbackSnapshot(entry)}
                    >
                      {t("settings-ui-layout.history_restore_btn")}
                    </button>
                  )}
                  <button
                    type="button"
                    className="uil-history-del-btn"
                    data-history-delete={entry.id}
                    aria-label={t("settings-ui-layout.history_delete_entry")}
                    title={t("settings-ui-layout.history_delete_entry")}
                    disabled={busy}
                    onClick={() => onRemoveEntry(entry.id)}
                  >
                    <Icon name="trash" size={11} />
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
