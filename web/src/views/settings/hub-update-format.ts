import { t } from "../../i18n";
import { isAutoUpdatePausedForClients, type HubUpdateStatus } from "../../lib/hub-update";
import { channelTitle, runningChannelOf } from "../../lib/hub-update-settings";

const twoDigits = (value: number) => String(value).padStart(2, "0");

export const CHECK_INTERVAL_PRESETS = [15, 30, 60, 360, 720, 1440] as const;

const WEB_DEV_VERSION_COMMIT = /^web-dev-([0-9a-f]{7,40})(?:-\d{12})?$/i;

// Exact localized strings the hub server puts in `latest.notes` for undiscovered web-dev commits
// (`server/internal/hub/updateprogram/view_build.go`: `compatibility_after_build`).
// Other clients still read `latest.notes`, so deduplication stays client-side here.
const SERVER_COMPAT_AFTER_BUILD_NOTES = new Set([
  "Device compatibility will be checked after the build.",
  "构建后检查设备兼容性。", // i18n-ignore: exact hub server i18n text deduplicated on Web
  "ビルド後に端末の互換性を確認します。", // i18n-ignore: exact hub server i18n text deduplicated on Web
]);

export function updateDate(value?: string): string {
  const iso = typeof value === "string" ? value : "";
  const stamp = iso.match(/^(\d{4}-\d{2}-(\d{2}))T\d{2}:\d{2}:\d{2}/i);
  const date = new Date(iso);
  // Date normalizes impossible days such as February 30.
  if (!stamp || Number.isNaN(date.getTime()) || new Date(`${stamp[1]}T00:00:00Z`).getUTCDate() !== Number(stamp[2])) {
    return t("settings-hubsettings.unknown");
  }
  const day = `${String(date.getFullYear()).padStart(4, "0")}-${twoDigits(date.getMonth() + 1)}-${twoDigits(date.getDate())}`;
  const time = `${twoDigits(date.getHours())}:${twoDigits(date.getMinutes())}:${twoDigits(date.getSeconds())}`;
  return `${day} ${time}`;
}

export function datedCommit(commit?: string, date?: string): string {
  if (!commit) return t("settings-hubsettings.unknown");
  const short = commit.slice(0, 12);
  return date ? `${updateDate(date)} · ${short}` : short;
}

export function checkIntervalLabel(minutes: number): string {
  if (minutes % 60 === 0) {
    const hours = minutes / 60;
    return hours === 1
      ? t("settings-hubsettings.check_interval_hour")
      : t("settings-hubsettings.check_interval_hours", { count: hours });
  }
  return t("settings-hubsettings.check_interval_minutes", { count: minutes });
}

export function formatCurrentVersion(status: Pick<HubUpdateStatus, "version" | "channel" | "development">): string {
  if (runningChannelOf(status) === "web-dev") {
    const label = channelTitle("web-dev");
    const commit = status.development?.current_commit;
    if (commit) {
      return `${label} · ${datedCommit(commit, status.development?.current_commit_at)}`;
    }
    const parsed = WEB_DEV_VERSION_COMMIT.exec(status.version);
    if (parsed) {
      return `${label} · ${parsed[1].slice(0, 12)}`;
    }
    return status.version ? `${label} · ${status.version}` : label;
  }
  return status.version || t("settings-hubsettings.unknown");
}

export function isServerCompatAfterBuildNote(notes?: string): boolean {
  const trimmed = notes?.trim();
  if (!trimmed) return false;
  return SERVER_COMPAT_AFTER_BUILD_NOTES.has(trimmed) || trimmed === t("settings-hubsettings.webdev_compat_after_build").trim();
}

export function formatUpdateSettingsSummary(status: HubUpdateStatus, autoPaused: boolean): string {
  const parts: string[] = [];
  const source = status.source ?? "release";
  if (status.development) {
    parts.push(channelTitle(source));
    if (source === "web-dev" && status.development.branch) {
      parts.push(status.development.branch);
    }
  }
  if (status.check_interval_minutes !== undefined) {
    parts.push(t("settings-hubsettings.summary_check_every", { interval: checkIntervalLabel(status.check_interval_minutes) }));
  }
  if (status.can_update) {
    if (autoPaused || isAutoUpdatePausedForClients(status)) {
      parts.push(t("settings-hubsettings.summary_auto_paused"));
    } else {
      parts.push(t(status.auto ? "settings-hubsettings.summary_auto_on" : "settings-hubsettings.summary_auto_off"));
    }
  } else if (status.auto_update_nodes !== undefined) {
    parts.push(t(status.auto_update_nodes ? "settings-hubsettings.summary_computer_auto_on" : "settings-hubsettings.summary_computer_auto_off"));
  }
  return parts.join(" · ");
}
