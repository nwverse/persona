// Switch all models (docs/assistant/model-config.md "Switch all models"): one action on the Everyday models card that
// moves the defaults to another model source after a preview, with one Undo. The hub plans and writes everything; the
// card only gathers the choice, shows the hub's preview and sends it back with the revision it previewed.
import { useEffect, useMemo, useState } from "react";
import { formatNumber, t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { restoreModelOverrides } from "../../lib/model-config-execution";
import { modelSwitchSources, switchAllModels } from "../../lib/model-switch-all";
import type { ModelSwitchAllRequest, ModelSwitchAllResult, ModelSwitchBinding, ModelSwitchSource } from "../../lib/model-switch-all-wire";
import { Button } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { pickerInputClass } from "./ModelBindingPickers";

interface Options {
  includeOverrides: boolean;
  includeTiers: boolean;
  clearRoutines: boolean;
  followDefaults: boolean;
}

const NO_OPTIONS: Options = { includeOverrides: false, includeTiers: false, clearRoutines: false, followDefaults: false };

function bindingText(b: ModelSwitchBinding): string {
  const parts = [b.provider_name || b.provider || "", b.model || t("settings-modelconfiguration.switch_all_source_default")];
  if (b.effort) parts.push(b.effort);
  return parts.filter(Boolean).join(" · ");
}

export function ModelSwitchAllCard({ manager, revision, onChanged }: { manager?: string; revision: string; onChanged: () => void }) {
  const [open, setOpen] = useState(false);
  const [sources, setSources] = useState<ModelSwitchSource[] | null>(null);
  const [provider, setProvider] = useState("");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [options, setOptions] = useState<Options>(NO_OPTIONS);
  const [preview, setPreview] = useState<ModelSwitchAllResult | null>(null);
  const [applied, setApplied] = useState<ModelSwitchAllResult | null>(null);
  const [busy, setBusy] = useState<"" | "preview" | "apply" | "undo">("");
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open || sources) return;
    let live = true;
    modelSwitchSources(manager).then(
      (body) => live && setSources(body.sources ?? []),
      (e) => live && setError(errorText(e)),
    );
    return () => { live = false; };
  }, [open, sources, manager]);

  const source = sources?.find((s) => s.provider === provider);
  const efforts = useMemo(() => source?.models.find((m) => m.id === model)?.efforts ?? [], [source, model]);
  const choose = (next: () => void) => { next(); setPreview(null); setError(""); };

  const request = (dry: boolean, rev: string): ModelSwitchAllRequest => ({
    provider, model: model || undefined, effort: effort || undefined, include_overrides: options.includeOverrides,
    include_tiers: options.includeTiers, clear_routine_overrides: options.clearRoutines, follow_defaults: options.followDefaults,
    dry_run: dry, expected_revision: rev,
  });

  const fail = (e: unknown) => {
    setError(e instanceof ApiError && e.status === 409 ? t("settings-modelconfiguration.switch_all_conflict") : errorText(e));
    if (e instanceof ApiError && e.status === 409) setPreview(null);
  };

  async function runPreview() {
    setBusy("preview"); setError(""); setApplied(null);
    try { setPreview(await switchAllModels(request(true, revision), manager)); } catch (e) { fail(e); } finally { setBusy(""); }
  }

  async function runApply() {
    setBusy("apply"); setError("");
    try {
      const result = await switchAllModels(request(false, revision), manager);
      setApplied(result); setPreview(null); setOpen(false); onChanged();
    } catch (e) { fail(e); } finally { setBusy(""); }
  }

  async function runUndo() {
    if (!applied?.undo_receipt) return;
    setBusy("undo"); setError("");
    try {
      await restoreModelOverrides(applied.undo_receipt, manager);
      setApplied(null); onChanged();
    } catch (e) { fail(e); } finally { setBusy(""); }
  }

  if (!open) {
    return (
      <div className="mt-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-1 border-t border-line pt-2">
        {applied ? <AppliedBanner result={applied} busy={busy === "undo"} onUndo={() => void runUndo()} /> : (
          <span className="min-w-0 text-submeta text-ink-3">{t("settings-modelconfiguration.switch_all_hint")}</span>
        )}
        <Button tone="quiet" size="sm" testId="switch-all-open" onClick={() => setOpen(true)}>
          {t("settings-modelconfiguration.switch_all_open")}
        </Button>
      </div>
    );
  }

  const check = (key: keyof Options, label: string, hint?: string) => (
    <label className="flex items-start gap-2 py-1 text-meta text-ink">
      <input type="checkbox" className="mt-1" checked={options[key]} data-testid={`switch-all-${key}`}
        onChange={(e) => choose(() => setOptions((o) => ({ ...o, [key]: e.target.checked })))} />
      <span className="min-w-0">
        {label}
        {hint && <span className="block text-submeta text-ink-3">{hint}</span>}
      </span>
    </label>
  );

  return (
    <section data-testid="switch-all-panel" aria-label={t("settings-modelconfiguration.switch_all_title")} className="mt-2 border-t border-line pt-3">
      <div className="mb-2 flex items-center justify-between gap-2">
        <h4 className="text-label font-semibold text-ink">{t("settings-modelconfiguration.switch_all_title")}</h4>
        <Button tone="quiet" size="sm" onClick={() => { setOpen(false); setPreview(null); setError(""); }}>
          {t("settings-modelconfiguration.switch_all_close")}
        </Button>
      </div>
      <p className="mb-3 text-submeta leading-relaxed text-ink-3">{t("settings-modelconfiguration.switch_all_intro")}</p>
      {!sources && !error && <p className="text-meta text-ink-3">{t("settings-modelconfiguration.switch_all_loading")}</p>}
      {sources && (
        <div className="grid gap-2 sm:grid-cols-3">
          <select aria-label={t("settings-modelconfiguration.switch_all_source")} data-testid="switch-all-source" className={pickerInputClass}
            value={provider} onChange={(e) => choose(() => { setProvider(e.target.value); setModel(""); setEffort(""); })}>
            <option value="">{t("settings-modelconfiguration.switch_all_pick_source")}</option>
            {(["launcher", "managed", "api"] as const).map((group) => {
              const list = sources.filter((s) => s.group === group);
              return list.length > 0 && (
                <optgroup key={group} label={t(`settings-modelconfiguration.switch_all_group_${group}`)}>
                  {list.map((s) => (
                    <option key={s.provider} value={s.provider} disabled={s.health === "down"}>
                      {s.health === "ok" ? s.name : `${s.name} (${s.health_note || t(`settings-modelconfiguration.switch_all_health_${s.health}`)})`}
                    </option>
                  ))}
                </optgroup>
              );
            })}
          </select>
          <select aria-label={t("settings-modelconfiguration.switch_all_model")} data-testid="switch-all-model" className={pickerInputClass}
            value={model} disabled={!source} onChange={(e) => choose(() => { setModel(e.target.value); setEffort(""); })}>
            <option value="">{t("settings-modelconfiguration.switch_all_source_default")}</option>
            {source?.models.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
          </select>
          <select aria-label={t("settings-modelconfiguration.switch_all_effort")} data-testid="switch-all-effort" className={pickerInputClass}
            value={effort} disabled={!source} onChange={(e) => choose(() => setEffort(e.target.value))}>
            <option value="">{t("settings-modelconfiguration.switch_all_keep_effort")}</option>
            {efforts.map((level) => <option key={level} value={level}>{level}</option>)}
          </select>
        </div>
      )}
      <div className="mt-2">
        {check("includeOverrides", t("settings-modelconfiguration.switch_all_include_overrides"))}
        {check("includeTiers", t("settings-modelconfiguration.switch_all_include_tiers"))}
        {check("clearRoutines", t("settings-modelconfiguration.switch_all_clear_routines"))}
        {check("followDefaults", t("settings-modelconfiguration.switch_all_follow"), t("settings-modelconfiguration.switch_all_follow_hint"))}
      </div>
      {error && <p role="alert" className="mt-2 text-meta text-red">{error}</p>}
      {preview && <PreviewList result={preview} />}
      <div className="mt-3 flex flex-wrap justify-end gap-2">
        <Button tone="secondary" size="sm" testId="switch-all-preview" disabled={!provider || busy !== ""} busy={busy === "preview"} onClick={() => void runPreview()}>
          {t("settings-modelconfiguration.switch_all_preview")}
        </Button>
        <Button tone="primary" size="sm" testId="switch-all-apply" disabled={!preview || preview.changes.length === 0 && preview.conversations.length === 0 || busy !== ""}
          busy={busy === "apply"} onClick={() => void runApply()}>
          {t("settings-modelconfiguration.switch_all_apply", { count: formatNumber(preview?.changes.length ?? 0) })}
        </Button>
      </div>
    </section>
  );
}

function PreviewList({ result }: { result: ModelSwitchAllResult }) {
  return (
    <div data-testid="switch-all-preview-list" className="mt-3 rounded-control bg-inset px-3 py-2">
      <p className="mb-1 text-submeta font-medium text-ink-2">
        {result.changes.length === 0
          ? t("settings-modelconfiguration.switch_all_nothing")
          : t("settings-modelconfiguration.switch_all_changes", { count: formatNumber(result.changes.length) })}
      </p>
      <ul className="divide-y divide-line">
        {result.changes.map((c) => (
          <li key={`${c.kind}:${c.id}`} className="py-1.5 text-submeta">
            <span className="text-ink">{c.name}</span>
            <span className="block break-words text-ink-3">{bindingText(c.before)} → {bindingText(c.after)}</span>
          </li>
        ))}
      </ul>
      {result.conversations.length > 0 && (
        <p className="mt-1 text-submeta text-ink-2">
          {t("settings-modelconfiguration.switch_all_conversations", { count: formatNumber(result.conversations.length) })}
        </p>
      )}
      {result.skipped.length > 0 && (
        <DisclosureSection lazy className="mt-1" testId="switch-all-skipped" headerClassName="touch-hit flex w-full min-w-0 items-center gap-2 text-submeta text-ink-3"
          header={t("settings-modelconfiguration.switch_all_skipped", { count: formatNumber(result.skipped.length) })}>
          <ul>
            {result.skipped.map((s) => (
              <li key={`${s.kind}:${s.id}`} className="py-1 text-submeta text-ink-3">
                <span className="text-ink-2">{s.name}</span>: {s.reason}
              </li>
            ))}
          </ul>
        </DisclosureSection>
      )}
    </div>
  );
}

function AppliedBanner({ result, busy, onUndo }: { result: ModelSwitchAllResult; busy: boolean; onUndo: () => void }) {
  return (
    <span role="status" className="flex min-w-48 flex-1 flex-wrap items-center gap-x-2 text-submeta text-ink-2">
      {t("settings-modelconfiguration.switch_all_done", { count: formatNumber(result.changes.length) })}
      {result.undo_receipt && (
        <Button tone="quiet" size="sm" testId="switch-all-undo" busy={busy} onClick={onUndo}>
          {t("settings-modelconfiguration.switch_all_undo")}
        </Button>
      )}
    </span>
  );
}
