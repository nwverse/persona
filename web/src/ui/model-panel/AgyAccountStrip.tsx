import { t } from "../../i18n";
import { agyBindings } from "../../lib/agy-account-group";
import type { AgyProfileView } from "../../lib/agy-profiles";
import type { PanelProvider, PanelRow } from "../../lib/model-panel";
import type { LauncherQuotaAnswer } from "../../lib/quota";
import { cx } from "../atoms";
import { AgyProfileBadge } from "./AgyProfileBadge";

interface AccountProps {
  accounts: PanelProvider[];
  profiles: readonly AgyProfileView[];
  quotas?: Readonly<Record<string, LauncherQuotaAnswer>>;
  selected?: string;
  model?: string;
  frozen?: boolean;
  onSelect: (provider: PanelProvider) => void;
  onManage?: () => void;
  rows?: PanelRow[];
}

function usage(profile?: AgyProfileView, answer?: LauncherQuotaAnswer) {
  const readings = [];
  if (profile?.gemini_5h != null) readings.push(`Gemini ${Math.round(profile.gemini_5h)}%`);
  if (profile?.claude_gpt_5h != null) readings.push(`Claude/GPT ${Math.round(profile.claude_gpt_5h)}%`);
  if (!readings.length) {
    for (const window of answer?.quota?.budget ?? []) {
      if (/\b5\s*h\b|5\s*(小时|時間)/i.test(window.label) && window.used_ratio != null) {
        readings.push(`${window.label} ${Math.round(window.used_ratio * 100)}%`);
      }
    }
  }
  return t("agy-profiles.used", { value: readings.join(" · ") || "—" });
}

export function AgyAccountStrip({ accounts, profiles, quotas, selected, model, frozen, onSelect, onManage, rows }: AccountProps) {
  const bindings = agyBindings(profiles);
  return (
    <div role="group" aria-label={t("agy-profiles.accounts")} data-agy-accounts="" className="flex flex-wrap items-center gap-1.5 border-b border-line px-2 py-2">
      {accounts.map(provider => {
        const profile = profiles.find(item => item.launcher === provider.id);
        const related = bindings.related(provider.id);
        const target = model ? provider.models?.find(item => item.id === model)
          ?? provider.models?.find(item => item.resolved === model)
          : rows?.find(row => row.provider.id === provider.id)?.model;
        const reason = provider.unavailable || provider.locked || provider.error || target?.unavailable
          || (model && model !== "default" && provider.models?.length && !target ? t("agy-profiles.unsupported") : "");
        const signed = profile?.signed_in;
        const label = signed === undefined ? provider.status || t("agy-profiles.unknown") : signed ? t("agy-profiles.signed_in") : t("agy-profiles.signed_out");
        const content = <>
          <span className="flex min-w-0 items-center gap-1">
            <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", reason || signed === false ? "bg-orange" : signed ? "bg-green" : "bg-ink-3")} />
            <AgyProfileBadge id={provider.id} />
            <span className="truncate">{profile?.display_name || label}</span>
            {profile?.display_name && <span className="shrink-0">{label}</span>}
          </span>
          <span className="break-words tabular-nums text-ink-2">{usage(profile, quotas?.[provider.id])}</span>
          {reason && <span className="break-words text-orange">{reason}</span>}
          {related.length > 0 && <span data-duplicate-binding="" className="break-words text-orange">
            {t("agy-profiles.duplicate_of", { launcher: related.join(", ") })}
          </span>}
        </>;
        const style = "flex min-w-0 max-w-full flex-col gap-1 text-left text-submeta text-ink";
        return accounts.length === 1 && !rows
          ? <div key={provider.id} className={style}>{content}</div>
          : <button key={provider.id} type="button" data-agy-account={provider.id} aria-pressed={provider.id === selected}
              disabled={frozen || Boolean(rows && (reason || !target || signed === false || profile?.enabled === false))}
              onClick={() => onSelect(provider)}
              className={cx(style, "min-h-11 rounded-control border px-2 py-1 hover:bg-hover disabled:cursor-not-allowed",
                selected === provider.id ? "border-accent bg-accent-tint" : "border-line bg-surface")}>{content}</button>;
      })}
      {onManage && <button type="button" disabled={frozen} onClick={onManage}
        className="min-h-11 whitespace-nowrap text-meta text-accent-ink hover:underline">{t("agy-profiles.manage")}</button>}
    </div>
  );
}
