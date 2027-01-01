import { useContext, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import type { HubUpdateStatus } from "../../lib/hub-update";
import { updateWorking, type UpdateView } from "../../lib/hub-update-settings";
import { cx } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { Pill, Row, SettingsAdvancedReveal, SettingsHint, settingsInputClass, Switch } from "./SettingsParts";
import { InsideTocGroupContext, SETTINGS_TOC_REVEAL_EVENT, useTocItem } from "./SettingsToc";
import { HubChangelogPreference, type ChangelogLoadState } from "./HubChangelogSettings";
import { CHECK_INTERVAL_PRESETS, checkIntervalLabel, formatUpdateSettingsSummary } from "./hub-update-format";

export function HubUpdateSettingsGroup({
  status,
  view,
  showChangelog,
  autoPausedForClients,
  settingsError,
  starting,
  savingSource,
  savingInterval,
  savingAuto,
  savingHideNotice,
  onSetSource,
  onSetCheckInterval,
  onSetAuto,
  onSetHideUpdateNotice,
}: {
  status: HubUpdateStatus;
  view: UpdateView;
  showChangelog: boolean;
  autoPausedForClients: boolean;
  settingsError: string;
  starting: boolean;
  savingSource: boolean;
  savingInterval: boolean;
  savingAuto: boolean;
  savingHideNotice: boolean;
  onSetSource: (source: "release" | "beta" | "web-dev") => void;
  onSetCheckInterval: (minutes: number) => void;
  onSetAuto: (on: boolean, computers?: boolean) => void;
  onSetHideUpdateNotice: (hide: boolean) => void;
}) {
  const [changelogState, setChangelogState] = useState<ChangelogLoadState>("loading");
  const [changelogError, setChangelogError] = useState("");

  const hasSource = Boolean(status.development);
  const hasInterval = status.check_interval_minutes !== undefined;
  const hasAutoUpdate = Boolean(status.can_update);
  const hasComputerAuto = status.auto_update_nodes !== undefined;
  const hasHideNotice = status.hide_update_notice !== undefined;
  const hasChangelog = showChangelog && changelogState !== "unavailable";
  const hasAnySetting = hasSource || hasInterval || hasAutoUpdate || hasComputerAuto || hasHideNotice || hasChangelog;

  const source = status.source ?? "release";
  const working = updateWorking(status);
  const sourceIssue = Boolean(
    hasSource && (
      (source === "web-dev" && !status.development?.configured)
      || view.kind === "cannot"
      || view.kind === "source_behind"
    ),
  );
  const activeError = settingsError || changelogError || (hasChangelog && changelogState === "failed" ? t("whats-new.load_failed") : "");
  const needsAttention = Boolean(activeError || sourceIssue || autoPausedForClients);
  const summary = formatUpdateSettingsSummary(status, autoPausedForClients);

  const fallbackId = useId();
  const panelId = useId();
  const sectionRef = useRef<HTMLElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  const titleRef = useRef<HTMLHeadingElement>(null);
  const [open, setOpen] = useState(false);
  const revealModified = useContext(SettingsAdvancedReveal);
  const revealedHash = useRef("");
  const title = t("settings-hubsettings.update_settings");

  const { mode, autoGroupToc, activeAnchor } = useTocItem(
    `group-hub-update-settings-${fallbackId}`,
    sectionRef,
    titleRef,
    hasAnySetting,
    title,
    title,
  );

  useLayoutEffect(() => {
    if (hasAnySetting && revealModified) setOpen(true);
  }, [hasAnySetting, revealModified]);

  useLayoutEffect(() => {
    if (!hasAnySetting || typeof window === "undefined") return;
    const target = activeAnchor || window.location.hash.slice(1);
    if (!target) {
      revealedHash.current = "";
      return;
    }
    if (revealedHash.current === target) return;
    const containsTarget = Array.from(
      bodyRef.current?.querySelectorAll<HTMLElement>(
        "[data-settings-row], [data-settings-group], [data-settings-chapter], [id]",
      ) ?? [],
    ).some((el) =>
      el.id === target || el.dataset.settingsRow === target || el.dataset.settingsGroup === target
      || el.dataset.settingsChapter === target,
    );
    if (target !== "hub-update-settings" && !containsTarget) {
      revealedHash.current = "";
      return;
    }
    revealedHash.current = target;
    if (!open) setOpen(true);
  });

  useEffect(() => {
    const section = sectionRef.current;
    if (!hasAnySetting || !section) return;
    const reveal = () => setOpen(true);
    section.addEventListener(SETTINGS_TOC_REVEAL_EVENT, reveal);
    return () => section.removeEventListener(SETTINGS_TOC_REVEAL_EVENT, reveal);
  }, [hasAnySetting]);

  useLayoutEffect(() => {
    if (hasAnySetting && needsAttention) setOpen(true);
  }, [hasAnySetting, needsAttention]);

  useEffect(() => {
    const body = bodyRef.current;
    if (!hasAnySetting || !body) return;
    const hasAlert = () => Array.from(body.querySelectorAll('[role="alert"]'))
      .some((element) => Boolean(element.textContent?.trim()));
    let hadAlert = hasAlert();
    if (hadAlert) setOpen(true);
    if (typeof MutationObserver === "undefined") return;
    const observer = new MutationObserver(() => {
      const nextHasAlert = hasAlert();
      if (!hadAlert && nextHasAlert) setOpen(true);
      hadAlert = nextHasAlert;
    });
    observer.observe(body, { childList: true, subtree: true, characterData: true, attributes: true });
    return () => observer.disconnect();
  }, [hasAnySetting]);

  if (!hasAnySetting) return null;

  const attentionBadge = autoPausedForClients
    ? <Pill tone="orange" size="sm">{t("settings-hubsettings.upgrade_auto_paused_badge")}</Pill>
    : sourceIssue
      ? <Pill tone="orange" size="sm">{t("settings-hubsettings.source_attention")}</Pill>
      : null;

  return (
    <section
      ref={sectionRef}
      className={cx("mb-6", autoGroupToc && (mode === "pills" ? "scroll-mt-14" : "scroll-mt-6"))}
      data-group=""
      data-settings-group="hub-update-settings"
      data-settings-advanced=""
    >
      <div className="mb-1.5 flex items-start gap-2 px-1">
        <h2 ref={titleRef} data-group-title="" className="min-w-0 flex-1 text-label font-medium text-ink-3">
          <DisclosureHeader
            open={open}
            onToggle={() => setOpen((value) => !value)}
            controls={panelId}
            className={cx(
              "touch-hit flex w-full min-w-0 gap-2 text-left pointer-coarse:min-h-11",
              !open && summary ? "items-start" : "items-center",
            )}
            chevronClassName={cx("text-ink-3", !open && summary && "mt-1")}
          >
            <span className="min-w-0 flex-1">
              <span className="block whitespace-nowrap">{title}</span>
              {!open && summary && (
                <span data-group-summary="" className="mt-0.5 block text-submeta font-normal leading-snug break-words text-ink-3 sm:truncate">
                  {summary}
                </span>
              )}
            </span>
          </DisclosureHeader>
        </h2>
        {attentionBadge && <div className="shrink-0 pt-0.5">{attentionBadge}</div>}
      </div>

      {activeError && (
        <p role="alert" data-update-settings-error="" className="mb-2 rounded-control bg-danger-wash px-3 py-2 text-label break-words text-red">
          {activeError}
        </p>
      )}

      <DisclosureBody open={open} id={panelId}>
        <InsideTocGroupContext.Provider value={true}>
          <div ref={bodyRef} className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
            {status.development && (
              <>
                <Row
                  label={t("settings-hubsettings.source")}
                  hint={source === "beta"
                    ? t("settings-hubsettings.beta_scope")
                    : source === "web-dev"
                      ? t("settings-hubsettings.dev_scope")
                      : undefined}
                  wrapHint
                  anchor="hub-channel"
                  stackOnNarrow
                >
                  <select
                    aria-label={t("settings-hubsettings.source")}
                    className={settingsInputClass}
                    value={source}
                    disabled={working || starting || savingSource || savingAuto}
                    onChange={(e) => onSetSource(e.target.value as "release" | "beta" | "web-dev")}
                  >
                    <option value="release">{t("lib-hub-update.channel_release")}</option>
                    <option value="beta">{t("settings-hubsettings.beta_channel")}</option>
                    <option value="web-dev" disabled={!status.development.configured}>{t("settings-hubsettings.web_dev")}</option>
                  </select>
                </Row>
                {!status.development.configured && (
                  <SettingsHint>{status.development.why || t("settings-hubsettings.dev_setup")}</SettingsHint>
                )}
                {source === "web-dev" && status.development.branch && (
                  <Row label={t("settings-hubsettings.branch")} wrapValue>{status.development.branch}</Row>
                )}
              </>
            )}

            {status.check_interval_minutes !== undefined && (
              <Row label={t("settings-hubsettings.check_interval")} anchor="hub-check-interval">
                <select
                  aria-label={t("settings-hubsettings.check_interval")}
                  className={cx(settingsInputClass, "pointer-coarse:min-h-11")}
                  value={String(status.check_interval_minutes)}
                  disabled={savingInterval}
                  onChange={(e) => onSetCheckInterval(Number(e.target.value))}
                >
                  {[...new Set([...CHECK_INTERVAL_PRESETS, status.check_interval_minutes])]
                    .sort((a, b) => a - b)
                    .map((minutes) => <option key={minutes} value={minutes}>{checkIntervalLabel(minutes)}</option>)}
                </select>
              </Row>
            )}

            {status.can_update && (
              <Row
                label={t("settings-hubsettings.auto_update")}
                hint={t(source === "web-dev" ? "settings-hubsettings.dev_auto_footer" : "settings-hubsettings.auto_footer")}
                wrapHint
                anchor="hub-auto-update"
              >
                <Switch
                  on={status.auto}
                  disabled={savingAuto || savingSource}
                  onChange={(on) => onSetAuto(on)}
                  label={t("settings-hubsettings.auto_update")}
                />
              </Row>
            )}

            {status.auto_update_nodes !== undefined && (
              <Row
                label={t("settings-hubsettings.computer_auto")}
                hint={t(source === "web-dev"
                  ? "settings-hubsettings.computer_auto_footer"
                  : "settings-hubsettings.computer_auto_release_footer")}
                wrapHint
                anchor="hub-computer-auto-update"
              >
                <Switch
                  on={status.auto_update_nodes}
                  disabled={working || savingSource || savingAuto}
                  label={t("settings-hubsettings.computer_auto")}
                  onChange={(on) => onSetAuto(on, true)}
                />
              </Row>
            )}

            {status.hide_update_notice !== undefined && (
              <Row
                label={t("settings-hubsettings.hide_update_notice")}
                hint={t("settings-hubsettings.hide_update_notice_footer")}
                wrapHint
                anchor="hub-hide-update-notice"
              >
                <Switch
                  on={status.hide_update_notice}
                  disabled={savingHideNotice || savingSource}
                  onChange={(on) => onSetHideUpdateNotice(on)}
                  label={t("settings-hubsettings.hide_update_notice")}
                />
              </Row>
            )}

            {showChangelog && (
              <HubChangelogPreference
                onStateChange={setChangelogState}
                onSaveError={setChangelogError}
              />
            )}
          </div>
        </InsideTocGroupContext.Provider>
      </DisclosureBody>
    </section>
  );
}
