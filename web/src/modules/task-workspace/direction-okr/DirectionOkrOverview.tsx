// All-directions OKR overview shown in the default Task Workspace summary. It is a compact, scannable list of the
// directions that actively enable OKR: name, objective and a short KR summary (title, optional scale and status badge).
// It never shows direction-level status lights, scores, percentages or ranking, and it reads no notes, observations or
// task details. The same pinned placement and slot host as the single-direction section decide visibility.
import { useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import {
  fetchDirectionOkrOverview,
  isOkrUnavailableError,
  type OkrOverviewItem,
} from "../api";
import { okrKRStatusLabel, okrKRStatusTone } from "./OkrKeyResultList";

export interface DirectionOkrOverviewProps {
  manager?: string;
  owner: string;
  refreshTick: number;
  onSelectDirection: (directionId: string) => void;
  "data-ui-placement"?: string;
}

export function DirectionOkrOverview(props: DirectionOkrOverviewProps) {
  // Every identity-scoped value belongs to this instance; remounting on identity change clears state synchronously and
  // makes in-flight response guards fail.
  const identityKey = `${props.manager ?? ""}\u0000${props.owner}`;
  return <DirectionOkrOverviewInner key={identityKey} {...props} />;
}

function DirectionOkrOverviewInner({
  manager,
  owner,
  refreshTick,
  onSelectDirection,
  "data-ui-placement": dataUiPlacement,
}: DirectionOkrOverviewProps) {
  const [items, setItems] = useState<OkrOverviewItem[] | null>(null);
  const [loading, setLoading] = useState(true);
  const [unavailable, setUnavailable] = useState(false);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [reloadNonce, setReloadNonce] = useState(0);

  const aliveRef = useRef(true);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    setLoading(true);
    setLoadError(null);
    fetchDirectionOkrOverview({ manager, owner, signal: ac.signal })
      .then((data) => {
        if (ac.signal.aborted || !aliveRef.current) return;
        setUnavailable(false);
        setItems(data);
        setLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted || !aliveRef.current) return;
        if (isOkrUnavailableError(err)) {
          setUnavailable(true);
          setItems(null);
        } else {
          setLoadError(err);
        }
        setLoading(false);
      });
    return () => ac.abort();
  }, [manager, owner, refreshTick, reloadNonce]);

  const reload = () => setReloadNonce((n) => n + 1);

  // Host without the module storage or route: stay quiet exactly like the single-direction section.
  if (unavailable) return null;
  // First read in flight: no placeholder card.
  if (loading && items === null) return null;
  // Transient error before any content: a compact inline retry bar rather than a loud card.
  if (items === null && loadError) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-overview-error-bar"
        aria-label={t("task-workspace.okr_overview_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_load_error")}</span>
        </div>
        <Button tone="quiet" size="sm" icon="retry" onClick={reload} testId="tw-okr-overview-retry">
          {t("task-workspace.retry")}
        </Button>
      </section>
    );
  }
  // No enabled OKR direction: render nothing, never an empty big card.
  if (!items || items.length === 0) return null;

  return (
    <section
      className="tw-okr-overview"
      data-ui-placement={dataUiPlacement}
      data-testid="tw-okr-overview"
      aria-label={t("task-workspace.okr_overview_heading")}
    >
      <h3 className="tw-overview-heading">{t("task-workspace.okr_overview_heading")}</h3>
      <ul className="tw-okr-overview-list">
        {items.map((item) => (
          <li key={item.direction_id} className="tw-okr-overview-item">
            <button
              type="button"
              className="tw-okr-overview-row"
              data-testid={`tw-okr-overview-dir-${item.direction_id}`}
              onClick={() => onSelectDirection(item.direction_id)}
            >
              <span className="tw-okr-overview-top">
                <span className="tw-okr-overview-name min-w-0">
                  <Icon name="target" size={13} className="shrink-0 text-ink-3" />
                  <span className="truncate">{item.direction_name}</span>
                </span>
                {item.legacy_changed && (
                  <span
                    className="tw-okr-overview-legacy shrink-0"
                    data-testid={`tw-okr-overview-legacy-${item.direction_id}`}
                    title={t("task-workspace.okr_overview_legacy_hint")}
                  >
                    <Icon name="info" size={12} className="shrink-0" />
                    <span className="tw-okr-overview-legacy-text">
                      {t("task-workspace.okr_overview_legacy_hint")}
                    </span>
                  </span>
                )}
                <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />
              </span>

              {item.objective.trim() && (
                <span className="tw-okr-overview-objective">{item.objective}</span>
              )}

              {item.key_results.length > 0 && (
                <span className="tw-okr-overview-krs">
                  {item.key_results.map((kr) => (
                    <span
                      key={kr.id}
                      className="tw-okr-overview-kr"
                      data-testid={`tw-okr-overview-kr-${item.direction_id}-${kr.id}`}
                    >
                      {kr.status && (
                        <span className="tw-okr-pill shrink-0" data-tone={okrKRStatusTone(kr.status)}>
                          {okrKRStatusLabel(kr.status)}
                        </span>
                      )}
                      {kr.scale && (
                        <span className="tw-okr-pill shrink-0" data-tone="muted">
                          {kr.scale}
                        </span>
                      )}
                      <span className="tw-okr-overview-kr-title min-w-0">{kr.title}</span>
                    </span>
                  ))}
                </span>
              )}
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}
