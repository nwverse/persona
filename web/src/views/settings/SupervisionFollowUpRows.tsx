import { useId } from "react";
import { t } from "../../i18n";
import { MinutesField } from "./SupervisionDigestRows";
import { Row, settingsFieldClass } from "./SettingsParts";

/** How often (#52130) and how closely (#52143) tasks are followed up. An older hub sends none of it. */
export interface SupervisionFollowUpState {
  supervision_frequency?: string;
  supervision_interval_minutes?: number;
  supervision_intensity?: string;
}

export type SupervisionFollowUpPatch =
  | { supervision_frequency: string }
  | { supervision_interval_minutes: number }
  | { supervision_intensity: string };

const FREQUENCIES = ["immediate", "every_10", "every_30", "every_60"] as const;
const INTENSITIES = ["light", "standard", "close"] as const;
/** What Custom starts from: an interval that is none of the choices, near the one most people pick. */
const CUSTOM_START_MINUTES = 20;

/** What one of the choices also changes, as the hub answered it: the minutes, the older digest switch and the message mode. */
export function followUpAnswer<T extends object>(saved: T): Partial<T> {
  const keys = ["supervision_frequency", "supervision_interval_minutes", "supervision_intensity", "supervision_digest_enabled", "auto_supervision_mode"];
  return Object.fromEntries(Object.entries(saved).filter(([key]) => keys.includes(key))) as Partial<T>;
}

export function supportsSupervisionFollowUp(info: SupervisionFollowUpState | null | undefined): boolean {
  return typeof info?.supervision_frequency === "string" || typeof info?.supervision_intensity === "string";
}

/** The two settings, shared by Settings v2 (`AutomationPage`) and the standalone Assistant settings. */
export function SupervisionFollowUpRows({ info, disabled, messagesOff, onSave }: {
  info: SupervisionFollowUpState | null | undefined;
  disabled?: boolean;
  /** Automatic supervision is off: neither setting does anything until it is on again. */
  messagesOff?: boolean;
  onSave: (patch: SupervisionFollowUpPatch) => void;
}) {
  const frequencyHint = useId();
  const intensityHint = useId();
  const frequency = info?.supervision_frequency;
  const minutes = info?.supervision_interval_minutes ?? 0;
  const intensity = info?.supervision_intensity;
  const off = t("settings-assistantsettings.follow_up_off_hint");
  return (
    <>
      {typeof frequency === "string" && (
        <Row
          label={t("settings-assistantsettings.follow_up_frequency")}
          hint={messagesOff ? off : t("settings-assistantsettings.follow_up_frequency_hint")}
          hintId={frequencyHint}
          muted={messagesOff}
          wrapHint
          stackOnNarrow
          anchor="supervision-frequency"
        >
          <select
            aria-label={t("settings-assistantsettings.follow_up_frequency")}
            aria-describedby={frequencyHint}
            value={frequency}
            disabled={disabled}
            className={settingsFieldClass}
            onChange={(e) => onSave(e.target.value === "custom"
              ? { supervision_interval_minutes: CUSTOM_START_MINUTES }
              : { supervision_frequency: e.target.value })}
          >
            {FREQUENCIES.map((f) => <option key={f} value={f}>{t(`settings-assistantsettings.follow_up_frequency_${f}`)}</option>)}
            <option value="custom">{t("settings-assistantsettings.follow_up_custom")}</option>
          </select>
        </Row>
      )}
      {frequency === "custom" && minutes > 0 && (
        <Row
          label={t("settings-assistantsettings.follow_up_minutes")}
          wrapLabel
          stackOnNarrow
          anchor="supervision-interval-minutes"
        >
          <MinutesField
            value={minutes}
            min={1}
            disabled={disabled}
            label={t("settings-assistantsettings.follow_up_minutes")}
            onCommit={(value) => onSave({ supervision_interval_minutes: value })}
          />
          <span className="whitespace-nowrap">{t("settings-assistantsettings.supervision_digest_minutes")}</span>
        </Row>
      )}
      {typeof intensity === "string" && (
        <Row
          label={t("settings-assistantsettings.follow_up_intensity")}
          hint={messagesOff ? off : t("settings-assistantsettings.follow_up_intensity_hint")}
          hintId={intensityHint}
          muted={messagesOff}
          wrapHint
          stackOnNarrow
          anchor="supervision-intensity"
        >
          <select
            aria-label={t("settings-assistantsettings.follow_up_intensity")}
            aria-describedby={intensityHint}
            value={intensity}
            disabled={disabled}
            className={settingsFieldClass}
            onChange={(e) => onSave({ supervision_intensity: e.target.value })}
          >
            {!INTENSITIES.some((level) => level === intensity) && (
              <option value={intensity} disabled>{intensity === "custom" ? t("settings-assistantsettings.follow_up_custom") : intensity}</option>
            )}
            {INTENSITIES.map((level) => <option key={level} value={level}>{t(`settings-assistantsettings.follow_up_intensity_${level}`)}</option>)}
          </select>
        </Row>
      )}
    </>
  );
}
