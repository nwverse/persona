import { useId } from "react";
import { formatDate, t } from "../../i18n";
import { ago } from "../../lib/format";
import { isHardBlockedUpgrade, type HubUpdateBackup, type HubUpdateStatus } from "../../lib/hub-update";
import {
  canCheckHubUpdate, channelTitle, dockerSteps, latestWarning, runningChannelOf, updateGuidance, updateWorking,
  type UpdateGuidance, type UpdateView,
} from "../../lib/hub-update-settings";
import { Button, copyText, cx, IconButton } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill, Row, SettingMetaBadge, SettingsHint, settingsInputClass } from "./SettingsParts";
import { WhatsNewButton } from "./HubChangelogSettings";
import { HubUpdatePipeline, observeHubUpdate } from "./HubUpdatePipeline";
import { HubUpgradeStatusPanel, hubUpgradeGateReason, isRecoveryBlocked } from "./HubUpgradeStatus";
import { datedCommit, formatCurrentVersion, isServerCompatAfterBuildNote, updateDate } from "./hub-update-format";

type PipelineRun = ReturnType<typeof observeHubUpdate>;

export function HubVersionCard({
  status,
  view,
  run,
  showChangelog,
  backups,
  backupError,
  loadingBackups,
  selectedID,
  selectedBackup,
  activeBackup,
  checking,
  starting,
  savingSource,
  autoPausedForClients,
  onSelectVersion,
  onReloadBackups,
  onInspectBackup,
  onConfirmBackup,
  onCheck,
  onStartUpdate,
  onCancel,
  onConfirmNow,
}: {
  status: HubUpdateStatus;
  view: UpdateView;
  run: PipelineRun;
  showChangelog: boolean;
  backups: HubUpdateBackup[];
  backupError: string;
  loadingBackups: boolean;
  selectedID: string;
  selectedBackup?: HubUpdateBackup;
  activeBackup?: string;
  checking: boolean;
  starting: boolean;
  savingSource: boolean;
  autoPausedForClients: boolean;
  onSelectVersion: (id: string) => void;
  onReloadBackups: () => void;
  onInspectBackup: (snapshotId: string) => void;
  onConfirmBackup: () => void;
  onCheck: () => void;
  onStartUpdate: () => void;
  onCancel: () => Promise<void>;
  onConfirmNow: () => void;
}) {
  const upgradeGateId = useId();
  const working = updateWorking(status);
  const canCheck = canCheckHubUpdate(status);
  const source = status.source ?? "release";
  const runningChannel = runningChannelOf(status);
  const showUpdateVersion = source === "web-dev" && status.can_update;
  const release = source !== "web-dev" && view.kind !== "docker" ? status.latest : undefined;
  const released = release?.released;
  const releaseTime = released && released !== "0001-01-01T00:00:00Z" ? formatDate(released, { dateStyle: "medium", timeStyle: "short" }) : "";
  const candidate = (!selectedBackup || activeBackup) && (view.kind === "newer" || showUpdateVersion) ? status.latest : undefined;
  const visibleNotes = candidate?.notes && !(source === "web-dev" && isServerCompatAfterBuildNote(candidate.notes))
    ? candidate.notes
    : undefined;
  const warning = candidate && latestWarning(status);
  const guidance = updateGuidance(status, view);
  const upgradeGateReason = hubUpgradeGateReason(status.upgrade);
  const backupGateReason = hubUpgradeGateReason(status.upgrade, { backupRestore: true });
  const recoveryBlocked = isRecoveryBlocked(status.upgrade);
  const checkUnavailable = !canCheck && !recoveryBlocked ? t("settings-hubsettings.check_unavailable") : undefined;
  const hardBlocked = isHardBlockedUpgrade(status.upgrade);
  const showWebDevCompatHint = source === "web-dev" && !selectedBackup && view.kind === "newer" && !working && !status.upgrade?.risk && !(status.upgrade?.checks?.length);
  const isUpToDate = !selectedBackup && !guidance && view.kind === "current" && (source !== "web-dev" || Boolean(status.last_check)) && !status.error && !recoveryBlocked;
  const displayVersion = formatCurrentVersion(status);
  const showChannelPill = !status.development || (runningChannel !== source && runningChannel !== "web-dev");
  const activeGateReason = selectedBackup && !working
    ? backupGateReason
    : !selectedBackup && view.kind === "newer" && !working
      ? upgradeGateReason
      : undefined;
  const activeGateId = activeGateReason ? `${upgradeGateId}-${selectedBackup ? "backup" : "update"}` : undefined;
  const footerStatus = activeGateReason
    ?? checkUnavailable
    ?? (status.last_check ? t("settings-hubsettings.checked_ago", { time: ago(status.last_check) }) : undefined);

  return (
    <Group
      title={t("settings-hubsettings.version_and_updates")}
      right={<SettingMetaBadge kind="server" />}
      anchor="hub-update"
      footer={status.can_update ? t("settings-hubsettings.update_footer") : undefined}
    >
      <div data-row="" data-settings-row="hub-version" className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-4 py-3">
        <div className="min-w-0 flex-1">
          <div data-row-label="" className="text-submeta text-ink-3">{t("settings-hubsettings.current_version")}</div>
          <div className="mt-0.5 flex items-center gap-1">
            <span className="min-w-0 break-words text-meta font-medium text-ink tabular-nums" title={status.version || undefined}>
              {displayVersion}
            </span>
            {status.version && (
              <IconButton
                icon="copy"
                label={t("settings-hubsettings.copy_version")}
                title={status.version}
                size={24}
                iconSize={12}
                onClick={() => void copyText(status.version, { done: t("settings-hubsettings.copied") })}
              />
            )}
          </div>
          {showChannelPill && (
            <div className="mt-1" data-settings-row={!status.development ? "hub-channel" : undefined}>
              <Pill size="sm">{channelTitle(runningChannel)}</Pill>
            </div>
          )}
        </div>
        {showChangelog && <WhatsNewButton />}
      </div>

      {showUpdateVersion && (
        <>
          <UpdateTargetRow
            latest={status.latest}
            backups={backups}
            activeBackup={activeBackup}
            selectedID={selectedID}
            isUpToDate={isUpToDate}
            unchecked={view.kind === "unchecked" && !status.error}
            checking={checking || status.state === "checking"}
            disabled={working || checking || starting || savingSource || loadingBackups}
            onSelect={onSelectVersion}
          />
          {backupError && (
            <div className="flex items-center gap-3 px-4 py-2.5">
              <p role="alert" className="min-w-0 flex-1 text-label break-words text-red">{t("settings-hubsettings.backup_error", { error: backupError })}</p>
              <Button disabled={loadingBackups} onClick={onReloadBackups}>{t("settings-hubsettings.retry")}</Button>
            </div>
          )}
          {selectedBackup && (
            <>
              <Row label={t("settings-hubsettings.target_commit")} mono wrapValue>
                <span className="break-normal tabular-nums">{datedCommit(selectedBackup.commit, selectedBackup.updated_at)}</span>
              </Row>
              <Row label={t("settings-hubsettings.backup_created_at")} wrapValue>
                <span className="break-normal tabular-nums">{updateDate(selectedBackup.created_at)}</span>
              </Row>
              <SettingsHint>{t("settings-hubsettings.program_backup_hint")}</SettingsHint>
            </>
          )}
        </>
      )}

      {!showUpdateVersion && view.kind !== "docker" && (
        <ReleaseTargetRow
          view={view}
          release={release}
          released={released}
          releaseTime={releaseTime}
          isUpToDate={isUpToDate}
          checking={checking || status.state === "checking"}
          hasError={Boolean(status.error)}
        />
      )}

      {view.kind === "docker" && <DockerRows s={status} />}

      {(visibleNotes || warning) && (
        <div className="space-y-1 px-4 py-2.5">
          {visibleNotes && <p className="text-label leading-relaxed whitespace-pre-line break-words text-ink-2">{visibleNotes}</p>}
          {warning && (
            <p className="flex items-start gap-1.5 text-label leading-snug text-orange">
              <Icon name="info" size={13} className="mt-px shrink-0" />
              <span className="min-w-0 break-words">{warning}</span>
            </p>
          )}
        </div>
      )}

      <HubUpgradeStatusPanel upgrade={status.upgrade} autoPaused={autoPausedForClients} />

      {showWebDevCompatHint && (
        <div data-webdev-compat-hint="" className="px-4 py-2">
          <p className="flex items-start gap-1.5 text-submeta leading-snug text-ink-3">
            <Icon name="info" size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 break-words">{t("settings-hubsettings.webdev_compat_after_build")}</span>
          </p>
        </div>
      )}

      {status.state === "resolving" && !run && (
        <div role="status"><SettingsHint>{t("settings-hubsettings.resolving_latest")}</SettingsHint></div>
      )}

      {run && view.kind !== "docker" && (
        <HubUpdatePipeline s={status} run={run} onCancel={onCancel} nowDisabled={hardBlocked} onNow={onConfirmNow} />
      )}

      {guidance && <UpdateGuidanceCallout guidance={guidance} />}

      {status.error && !working && (
        <p role={status.state === "rolled_back" ? "status" : "alert"} className={cx("px-4 py-2.5 text-label break-words", status.state === "rolled_back" ? "text-orange" : "text-red")}>
          {status.error}
        </p>
      )}

      <div className="flex flex-wrap items-center justify-end gap-x-2.5 gap-y-2 px-4 py-2.5">
        {footerStatus && (
          <span
            id={activeGateId}
            data-upgrade-gate-reason={activeGateReason ? "" : undefined}
            className={cx(
              "mr-auto min-w-0 text-submeta leading-snug",
              activeGateReason ? "text-ink-2" : "text-ink-3",
              (selectedBackup || view.kind === "newer") && !working && "max-sm:w-full",
            )}
          >
            {footerStatus}
          </span>
        )}
        {selectedBackup && !working && (
          <Button tone="quiet" disabled={loadingBackups} onClick={() => onInspectBackup(selectedBackup.id)}>
            {t("settings-hubsettings.inspect_backup_contents")}
          </Button>
        )}
        <Button
          tone="secondary"
          icon="retry"
          busy={checking}
          disabled={!canCheck || checking || working || savingSource}
          title={checkUnavailable}
          onClick={onCheck}
        >
          {checking ? t("settings-hubsettings.checking") : t("settings-hubsettings.check")}
        </Button>
        {selectedBackup && !working ? (
          <Button
            tone="accent"
            busy={starting}
            disabled={starting || checking || savingSource || loadingBackups || Boolean(backupGateReason)}
            title={backupGateReason}
            aria-describedby={backupGateReason ? activeGateId : undefined}
            onClick={onConfirmBackup}
          >
            {t("settings-hubsettings.apply_backup")}
          </Button>
        ) : !selectedBackup && view.kind === "newer" && !working ? (
          <Button
            tone="accent"
            busy={starting}
            disabled={starting || checking || status.state === "checking" || Boolean(upgradeGateReason)}
            title={upgradeGateReason}
            aria-describedby={upgradeGateReason ? activeGateId : undefined}
            onClick={onStartUpdate}
          >
            {t("settings-hubsettings.update_hub")}
          </Button>
        ) : null}
      </div>
    </Group>
  );
}

function UpToDateInline() {
  return (
    <span role="status" className="inline-flex items-center gap-1.5 text-meta font-medium text-green">
      <Icon name="check" size={14} stroke={2.4} />
      {t("settings-hubsettings.up_to_date")}
    </span>
  );
}

function UpdateTargetRow({
  latest,
  backups,
  activeBackup,
  selectedID,
  isUpToDate,
  unchecked,
  checking,
  disabled,
  onSelect,
}: {
  latest?: HubUpdateStatus["latest"];
  backups: HubUpdateBackup[];
  activeBackup?: string;
  selectedID: string;
  isUpToDate: boolean;
  unchecked: boolean;
  checking: boolean;
  disabled: boolean;
  onSelect: (id: string) => void;
}) {
  const mainLabel = t("settings-hubsettings.latest_main");
  const backupLabel = t("settings-hubsettings.backup_version");
  const options = [
    { id: "", label: latest?.commit && !latest.backup_id ? `${mainLabel} · ${datedCommit(latest.commit, latest.updated_at)}` : mainLabel },
    ...backups.map((v) => ({ id: v.id, label: `${backupLabel} · ${datedCommit(v.commit, v.updated_at)}` })),
  ];
  if (activeBackup && !backups.some((v) => v.id === activeBackup)) {
    options.push({ id: activeBackup, label: `${backupLabel} · ${datedCommit(latest?.commit, latest?.updated_at)}` });
  }
  const selected = options.find((option) => option.id === selectedID) ?? options[0];

  if (options.length <= 1) {
    if (isUpToDate) {
      return (
        <Row label={t("settings-hubsettings.update_to")}>
          <UpToDateInline />
        </Row>
      );
    }
    if (unchecked) {
      return (
        <Row label={t("settings-hubsettings.update_to")}>
          <span role="status" className="text-label text-ink-3">
            {t(checking ? "settings-hubsettings.checking" : "settings-hubsettings.unchecked")}
          </span>
        </Row>
      );
    }
    return (
      <Row label={t("settings-hubsettings.update_to")} stackOnNarrow>
        <span className="min-w-0 break-words text-label text-ink tabular-nums">{selected.label}</span>
      </Row>
    );
  }

  return (
    <Row
      label={t("settings-hubsettings.update_to")}
      hint={isUpToDate ? (
        <span role="status" className="inline-flex items-center gap-1 text-green">
          <Icon name="check" size={12} stroke={2.4} />
          {t("settings-hubsettings.up_to_date")}
        </span>
      ) : undefined}
      stackOnNarrow
    >
      <div className="relative w-full min-w-0 max-w-full">
        <select
          aria-label={t("settings-hubsettings.update_version")}
          className={cx(settingsInputClass, "peer min-w-0 max-w-full tabular-nums max-sm:absolute max-sm:inset-0 max-sm:h-full max-sm:opacity-0 max-sm:disabled:opacity-0")}
          value={selected.id}
          disabled={disabled}
          onChange={(e) => onSelect(e.target.value)}
        >
          {options.map((option) => <option key={option.id} value={option.id}>{option.label}</option>)}
        </select>
        {/* Native select text is single-line. Paint its selected option with wrapping on narrow screens. */}
        <span aria-hidden className="pointer-events-none flex min-h-11 items-center gap-2 rounded-control bg-field px-2.5 py-1.5 text-label text-ink shadow-inset-field tabular-nums peer-focus:ring-1 peer-focus:ring-inset peer-focus:ring-accent peer-disabled:opacity-60 sm:hidden">
          <span className="min-w-0 flex-1 break-words">{selected.label.replaceAll(" · ", " ·\u00a0")}</span>
          <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
        </span>
      </div>
    </Row>
  );
}

function ReleaseTargetRow({
  view,
  release,
  released,
  releaseTime,
  isUpToDate,
  checking,
  hasError,
}: {
  view: UpdateView;
  release?: HubUpdateStatus["latest"];
  released?: string;
  releaseTime: string;
  isUpToDate: boolean;
  checking: boolean;
  hasError: boolean;
}) {
  if (view.kind === "newer" && release) {
    return (
      <Row label={t("settings-hubsettings.update_to")} stackOnNarrow>
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 sm:justify-end">
          <span className="min-w-0 break-words text-meta font-medium text-ink">
            {t("settings-hubsettings.new_version", { version: release.version })}
          </span>
          {releaseTime && <time dateTime={released} className="text-submeta text-ink-3">{t("settings-hubsettings.released", { time: releaseTime })}</time>}
        </div>
      </Row>
    );
  }
  if (isUpToDate) {
    return (
      <Row label={t("settings-hubsettings.update_to")} stackOnNarrow>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 sm:justify-end">
          <UpToDateInline />
          {releaseTime && <time dateTime={released} className="text-submeta text-ink-3">{t("settings-hubsettings.released", { time: releaseTime })}</time>}
        </div>
      </Row>
    );
  }
  if (view.kind === "unchecked" && !hasError) {
    return (
      <Row label={t("settings-hubsettings.update_to")}>
        <span role="status" className="text-label text-ink-3">
          {t(checking ? "settings-hubsettings.checking" : "settings-hubsettings.unchecked")}
        </span>
      </Row>
    );
  }
  if (release) {
    return (
      <Row label={t("settings-hubsettings.update_to")} stackOnNarrow>
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 sm:justify-end">
          <span className="min-w-0 break-words text-meta font-medium text-ink">
            {t("settings-hubsettings.latest_release", { version: release.version })}
          </span>
          {releaseTime && <time dateTime={released} className="text-submeta text-ink-3">{t("settings-hubsettings.released", { time: releaseTime })}</time>}
        </div>
      </Row>
    );
  }
  return null;
}

function UpdateGuidanceCallout({ guidance }: { guidance: UpdateGuidance }) {
  const caution = guidance.tone === "caution";
  return (
    <div className="px-4 py-3">
      <div
        role="status"
        data-update-guidance={guidance.tone}
        className={cx(
          "flex items-start gap-2.5 rounded-control px-3 py-2.5",
          caution ? "bg-orange-tint text-ink" : "bg-inset text-ink shadow-hairline",
        )}
      >
        <Icon name="info" size={14} className={cx("mt-0.5 shrink-0", caution ? "text-orange" : "text-ink-3")} />
        <div className="min-w-0 flex-1 space-y-1">
          <p className={cx("text-meta font-medium leading-snug break-words", caution ? "text-orange" : "text-ink")}>{guidance.title}</p>
          <p className="text-label leading-relaxed break-words text-ink-2">{guidance.body}</p>
          {guidance.nextStep && <p className="text-label leading-relaxed break-words text-ink-3">{guidance.nextStep}</p>}
        </div>
      </div>
    </div>
  );
}

function DockerRows({ s }: { s: HubUpdateStatus }) {
  const { headline, steps } = dockerSteps(s);
  return (
    <div className="px-4 py-3">
      {headline && <div className="mb-1.5 text-meta font-medium text-ink">{headline}</div>}
      {steps.map((st) => (
        <div key={st.copy} className="mb-2 last:mb-0">
          <p className="text-label leading-relaxed text-ink-3">{st.text}</p>
          <div className="mt-1 flex items-center gap-2 rounded-control bg-inset px-2.5 py-1.5 shadow-hairline">
            <code className="min-w-0 flex-1 truncate font-mono text-label text-ink select-all">{st.copy}</code>
            <IconButton icon="copy" label={t("settings-hubsettings.copy")} size={24} iconSize={12} onClick={() => void copyText(st.copy, { done: t("settings-hubsettings.copied") })} />
          </div>
        </div>
      ))}
    </div>
  );
}
