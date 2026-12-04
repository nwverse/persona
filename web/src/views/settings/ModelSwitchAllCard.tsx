import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { ALL_EFFORTS, providerModels, type AgentModel } from "../../lib/launcher-models";
import {
  formatBindingSummary,
  modelOverrides,
  resetModelOverrides,
  switchAllModels,
  type ModelOverridesSummary,
  type ModelResetOverridesResponse,
  type ModelSwitchAllResponse,
} from "../../lib/model-bulk";
import { modelProviderTitle, type ModelProvider } from "../../lib/model-config";
import { rollbackModelProfile } from "../../lib/model-profiles";
import { effortTitle } from "../../lib/session-actions";
import { onHubEvent } from "../../lib/store";
import { Button, Dialog, toast } from "../../ui/atoms";
import { Pill, settingsInputClass } from "./SettingsParts";

const CUSTOM_MODEL_SENTINEL = "__custom__";

export interface ModelSwitchAllCardProps {
  manager?: string;
  providers: ModelProvider[];
  activeProfileName?: string;
  onChanged: () => void;
}

export function ModelSwitchAllCard({ manager, providers, activeProfileName, onChanged }: ModelSwitchAllCardProps) {
  const selectableProviders = useMemo(
    () => providers.filter((p) => !p.hidden && p.kind !== "plugin"),
    [providers],
  );
  const [supported, setSupported] = useState<boolean | null>(null);
  const [overrides, setOverrides] = useState<ModelOverridesSummary>({ conversation_picks: [], routine_overrides: [] });
  const [providerId, setProviderId] = useState("");
  const [modelMode, setModelMode] = useState<string>("");
  const [customModel, setCustomModel] = useState("");
  const [effort, setEffort] = useState("");
  const [includeSubPurposes, setIncludeSubPurposes] = useState(true);
  const [includeTiers, setIncludeTiers] = useState(Boolean(activeProfileName));
  const [clearPicks, setClearPicks] = useState(false);
  const [clearRoutines, setClearRoutines] = useState(false);
  const [listedModels, setListedModels] = useState<{ provider: string; items: { id: string; label: string }[]; loading: boolean }>({
    provider: "",
    items: [],
    loading: false,
  });
  const [preview, setPreview] = useState<ModelSwitchAllResponse | null>(null);
  const [previewBusy, setPreviewBusy] = useState(false);
  const [applyBusy, setApplyBusy] = useState(false);
  const [error, setError] = useState("");

  const [resetPreview, setResetPreview] = useState<ModelResetOverridesResponse | null>(null);
  const [resetBusy, setResetBusy] = useState(false);
  const [resetPicks, setResetPicks] = useState(true);
  const [resetRoutines, setResetRoutines] = useState(true);
  const [resetError, setResetError] = useState("");

  const activeTouched = useRef(false);
  useEffect(() => {
    if (!activeTouched.current) setIncludeTiers(Boolean(activeProfileName));
  }, [activeProfileName]);

  useEffect(() => {
    if (selectableProviders.length === 0) return;
    if (!providerId || !selectableProviders.some((p) => p.id === providerId)) {
      setProviderId(selectableProviders[0].id);
      setModelMode("");
      setCustomModel("");
      setEffort("");
    }
  }, [selectableProviders, providerId]);

  const loadOverrides = async (signal?: AbortSignal) => {
    try {
      const res = await modelOverrides(manager, signal);
      if (signal?.aborted) return;
      if (res === null) {
        setSupported(false);
        return;
      }
      setSupported(true);
      setOverrides(res);
    } catch (e) {
      if (signal?.aborted) return;
      if (e instanceof ApiError && e.status === 404) {
        setSupported(false);
      }
    }
  };

  useEffect(() => {
    setSupported(null);
    const ac = new AbortController();
    void loadOverrides(ac.signal);
    return () => ac.abort();
  }, [manager]);

  useEffect(() => {
    if (!supported) return;
    return onHubEvent("model_profile", () => {
      void loadOverrides();
    });
  }, [supported, manager]);

  const selectedProvider = useMemo(
    () => selectableProviders.find((p) => p.id === providerId),
    [selectableProviders, providerId],
  );

  useEffect(() => {
    if (!supported || !selectedProvider) return;
    if (selectedProvider.kind === "api") {
      const items = (selectedProvider.models ?? []).map((m) => ({
        id: m.id,
        label: m.name && m.name !== m.id ? `${m.name} (${m.id})` : m.id,
      }));
      setListedModels({ provider: selectedProvider.id, items, loading: false });
      return;
    }
    const ac = new AbortController();
    setListedModels({ provider: selectedProvider.id, items: [], loading: true });
    void providerModels(selectedProvider.id, { manager, signal: ac.signal })
      .then((res) => {
        if (ac.signal.aborted) return;
        const items = (res?.models ?? []).map((m: AgentModel) => ({
          id: m.id,
          label: m.name && m.name !== m.id ? `${m.name} (${m.id})` : m.id,
        }));
        setListedModels({ provider: selectedProvider.id, items, loading: false });
      })
      .catch(() => {
        if (!ac.signal.aborted) setListedModels({ provider: selectedProvider.id, items: [], loading: false });
      });
    return () => ac.abort();
  }, [supported, selectedProvider?.id, selectedProvider?.kind, manager]);

  if (!supported || selectableProviders.length === 0) return null;

  const chosenModel = modelMode === CUSTOM_MODEL_SENTINEL ? customModel.trim() : modelMode;
  const effortOptions = selectedProvider?.kind === "api" ? ["off", ...ALL_EFFORTS] : ALL_EFFORTS;
  const totalOverrides = overrides.conversation_picks.length + overrides.routine_overrides.length;

  const buildRequest = (dryRun: boolean) => ({
    provider: providerId,
    model: chosenModel || undefined,
    effort: effort || undefined,
    include_sub_purposes: includeSubPurposes,
    include_tiers: includeTiers,
    clear_conversation_picks: clearPicks,
    clear_routine_overrides: clearRoutines,
    dry_run: dryRun,
  });

  const openPreview = async () => {
    if (!providerId || previewBusy) return;
    setPreviewBusy(true);
    setError("");
    try {
      const res = await switchAllModels(buildRequest(true), manager);
      setPreview(res);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setPreviewBusy(false);
    }
  };

  const confirmSwitch = async () => {
    if (!preview || applyBusy) return;
    setApplyBusy(true);
    setError("");
    try {
      const res = await switchAllModels(buildRequest(false), manager);
      setPreview(null);
      onChanged();
      void loadOverrides();
      const changedTotal = res.purposes.length + res.tiers.length;
      const clearedTotal = res.conversation_picks.length + res.routine_overrides.length;
      const message =
        changedTotal > 0 && clearedTotal > 0
          ? t("settings-modelconfiguration.bulk_applied_with_overrides", { changed: changedTotal, cleared: clearedTotal })
          : changedTotal > 0
            ? t("settings-modelconfiguration.bulk_applied", { count: changedTotal })
            : t("settings-modelconfiguration.bulk_overrides_cleared", { count: clearedTotal });
      let undone = false;
      toast(
        message,
        "ok",
        res.rollback_available
          ? {
              label: t("settings-modelconfiguration.undo"),
              run: () => {
                if (undone) return;
                undone = true;
                void rollbackModelProfile(manager)
                  .then(() => {
                    onChanged();
                    void loadOverrides();
                    toast(t("settings-modelconfiguration.bulk_rolled_back"), "ok");
                  })
                  .catch((e) => {
                    undone = false;
                    toast(errorText(e), "error");
                  });
              },
            }
          : undefined,
      );
    } catch (e) {
      setError(errorText(e));
    } finally {
      setApplyBusy(false);
    }
  };

  const openResetDialog = async () => {
    setResetBusy(true);
    setResetError("");
    try {
      const res = await resetModelOverrides(
        { clear_conversation_picks: true, clear_routine_overrides: true, dry_run: true },
        manager,
      );
      setResetPicks(res.conversation_picks.length > 0);
      setResetRoutines(res.routine_overrides.length > 0);
      setResetPreview(res);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setResetBusy(false);
    }
  };

  const confirmResetOverrides = async () => {
    if (!resetPreview || resetBusy) return;
    setResetBusy(true);
    setResetError("");
    try {
      const res = await resetModelOverrides(
        { clear_conversation_picks: resetPicks, clear_routine_overrides: resetRoutines, dry_run: false },
        manager,
      );
      setResetPreview(null);
      onChanged();
      void loadOverrides();
      const count = res.conversation_picks.length + res.routine_overrides.length;
      toast(t("settings-modelconfiguration.bulk_overrides_cleared", { count }), "ok");
    } catch (e) {
      setResetError(errorText(e));
    } finally {
      setResetBusy(false);
    }
  };

  const previewChangeCount = preview
    ? preview.purposes.length + preview.tiers.length + preview.conversation_picks.length + preview.routine_overrides.length
    : 0;
  const resetSelectedCount =
    (resetPicks ? resetPreview?.conversation_picks.length ?? 0 : 0) +
    (resetRoutines ? resetPreview?.routine_overrides.length ?? 0 : 0);
  const fmt = (b?: { provider?: string; provider_name?: string; model?: string; effort?: string }) =>
    formatBindingSummary(b, effortTitle, t("settings-modelconfiguration.provider_default"));

  return (
    <div data-testid="model-switch-all-card" className="mb-4 rounded-card bg-surface px-3.5 py-3 shadow-card">
      <div className="mb-2 flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 flex-1">
          <h3 className="text-label font-semibold text-ink">{t("settings-modelconfiguration.bulk_title")}</h3>
          <p className="mt-0.5 text-submeta leading-relaxed text-ink-3">{t("settings-modelconfiguration.bulk_hint")}</p>
        </div>
        <Button
          tone="quiet"
          size="sm"
          testId="reset-overrides-btn"
          busy={resetBusy && !resetPreview}
          onClick={() => void openResetDialog()}
        >
          {totalOverrides > 0
            ? t("settings-modelconfiguration.bulk_reset_overrides_count", { count: totalOverrides })
            : t("settings-modelconfiguration.bulk_reset_overrides")}
        </Button>
      </div>

      <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
        <label className="flex flex-col gap-1">
          <span className="text-submeta font-medium text-ink-2">{t("settings-modelconfiguration.model_provider")}</span>
          <select
            aria-label={t("settings-modelconfiguration.model_provider")}
            data-testid="switch-all-provider"
            value={providerId}
            onChange={(e) => {
              setProviderId(e.target.value);
              setModelMode("");
              setCustomModel("");
              setEffort("");
              setError("");
            }}
            className={settingsInputClass}
          >
            {selectableProviders.map((p) => (
              <option key={p.id} value={p.id}>
                {modelProviderTitle(p)}
                {p.kind === "api" ? ` (${t("settings-modelconfiguration.bulk_kind_api")})` : ""}
              </option>
            ))}
          </select>
        </label>

        <label className="flex flex-col gap-1">
          <span className="text-submeta font-medium text-ink-2">{t("settings-modelconfiguration.specific_model")}</span>
          <select
            aria-label={t("settings-modelconfiguration.specific_model")}
            data-testid="switch-all-model"
            value={modelMode}
            onChange={(e) => setModelMode(e.target.value)}
            className={settingsInputClass}
          >
            <option value="">
              {selectedProvider?.model
                ? t("settings-modelconfiguration.bulk_provider_default_named", { model: selectedProvider.model })
                : t("settings-modelconfiguration.provider_default")}
            </option>
            {listedModels.provider === providerId &&
              listedModels.items.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.label}
                </option>
              ))}
            <option value={CUSTOM_MODEL_SENTINEL}>{t("settings-modelconfiguration.api_model_other")}</option>
          </select>
        </label>

        <label className="flex flex-col gap-1">
          <span className="text-submeta font-medium text-ink-2">{t("settings-modelconfiguration.effort")}</span>
          <select
            aria-label={t("settings-modelconfiguration.effort")}
            data-testid="switch-all-effort"
            value={effort}
            onChange={(e) => setEffort(e.target.value)}
            className={settingsInputClass}
          >
            <option value="">{t("settings-modelconfiguration.follow_default")}</option>
            {effortOptions.map((level) => (
              <option key={level} value={level}>
                {level === "off" ? t("settings-modelconfiguration.api_effort_off") : effortTitle(level)}
              </option>
            ))}
          </select>
        </label>
      </div>

      {modelMode === CUSTOM_MODEL_SENTINEL && (
        <div className="mt-2">
          <input
            type="text"
            value={customModel}
            onChange={(e) => setCustomModel(e.target.value)}
            placeholder={t("settings-modelconfiguration.api_model_id")}
            aria-label={t("settings-modelconfiguration.api_model_id")}
            data-testid="switch-all-custom-model"
            className={settingsInputClass}
          />
        </div>
      )}

      <div className="mt-3 flex flex-col gap-1.5 text-submeta text-ink-2">
        <label className="flex cursor-pointer items-center gap-2">
          <input
            type="checkbox"
            data-testid="switch-all-opt-sub"
            checked={includeSubPurposes}
            onChange={(e) => setIncludeSubPurposes(e.target.checked)}
          />
          <span>{t("settings-modelconfiguration.bulk_opt_sub_purposes")}</span>
        </label>
        <label className="flex cursor-pointer items-center gap-2">
          <input
            type="checkbox"
            data-testid="switch-all-opt-tiers"
            checked={includeTiers}
            onChange={(e) => {
              activeTouched.current = true;
              setIncludeTiers(e.target.checked);
            }}
          />
          <span>
            {activeProfileName
              ? t("settings-modelconfiguration.bulk_opt_tiers_named", { profile: activeProfileName })
              : t("settings-modelconfiguration.bulk_opt_tiers")}
          </span>
        </label>
        <label className="flex cursor-pointer items-center gap-2">
          <input
            type="checkbox"
            data-testid="switch-all-opt-picks"
            checked={clearPicks}
            onChange={(e) => setClearPicks(e.target.checked)}
          />
          <span>
            {t("settings-modelconfiguration.bulk_opt_clear_picks", { count: overrides.conversation_picks.length })}
          </span>
        </label>
        <label className="flex cursor-pointer items-center gap-2">
          <input
            type="checkbox"
            data-testid="switch-all-opt-routines"
            checked={clearRoutines}
            onChange={(e) => setClearRoutines(e.target.checked)}
          />
          <span>
            {t("settings-modelconfiguration.bulk_opt_clear_routines", { count: overrides.routine_overrides.length })}
          </span>
        </label>
      </div>

      {error && (
        <p role="alert" className="mt-2 text-submeta text-red">
          {error}
        </p>
      )}

      <div className="mt-3 flex items-center justify-between gap-2">
        <span className="text-submeta text-ink-3">{t("settings-modelconfiguration.bulk_next_turn_note")}</span>
        <Button
          tone="primary"
          size="sm"
          testId="switch-all-preview-btn"
          busy={previewBusy}
          disabled={!providerId || previewBusy}
          onClick={() => void openPreview()}
        >
          {t("settings-modelconfiguration.bulk_preview_action")}
        </Button>
      </div>

      <Dialog
        open={Boolean(preview)}
        onClose={() => !applyBusy && setPreview(null)}
        title={t("settings-modelconfiguration.bulk_preview_title")}
        width={520}
        footer={
          <>
            <Button tone="quiet" disabled={applyBusy} onClick={() => setPreview(null)}>
              {t("settings-modelconfiguration.bulk_cancel")}
            </Button>
            <Button
              tone="primary"
              testId="switch-all-confirm-btn"
              busy={applyBusy}
              disabled={applyBusy || previewChangeCount === 0}
              onClick={() => void confirmSwitch()}
            >
              {t("settings-modelconfiguration.bulk_confirm_action")}
            </Button>
          </>
        }
      >
        {preview && (
          <div className="flex flex-col gap-3 text-label">
            <div className="rounded-control bg-inset px-3 py-2">
              <div className="text-submeta text-ink-3">{t("settings-modelconfiguration.bulk_target_label")}</div>
              <div className="font-medium text-ink" data-testid="switch-all-preview-target">
                {fmt(preview.target)}
              </div>
            </div>

            {previewChangeCount === 0 && (
              <p className="text-submeta text-ink-3" data-testid="switch-all-no-changes">
                {t("settings-modelconfiguration.bulk_nothing_to_change")}
              </p>
            )}

            {preview.purposes.length > 0 && (
              <div data-testid="switch-all-preview-purposes">
                <div className="mb-1 text-submeta font-semibold text-ink-2">
                  {t("settings-modelconfiguration.bulk_section_purposes", { count: preview.purposes.length })}
                </div>
                <div className="divide-y divide-line rounded-control bg-inset px-3">
                  {preview.purposes.map((item) => (
                    <div key={item.purpose_id} className="py-2">
                      <div className="flex items-center gap-1.5 font-medium text-ink">
                        <span>{item.name}</span>
                        {item.sub_purpose && <Pill>{t("settings-modelconfiguration.bulk_sub_badge")}</Pill>}
                      </div>
                      <div className="mt-0.5 text-submeta text-ink-3">
                        {fmt(item.before)} → <span className="text-ink">{fmt(item.after)}</span>
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {preview.tiers.length > 0 && (
              <div data-testid="switch-all-preview-tiers">
                <div className="mb-1 text-submeta font-semibold text-ink-2">
                  {t("settings-modelconfiguration.bulk_section_tiers", {
                    count: preview.tiers.length,
                    profile: preview.active_profile_name || preview.active_profile_id || "",
                  })}
                </div>
                <div className="divide-y divide-line rounded-control bg-inset px-3">
                  {preview.tiers.map((item) => (
                    <div key={item.tier} className="py-2">
                      <div className="font-medium text-ink">{item.tier}</div>
                      <div className="mt-0.5 text-submeta text-ink-3">
                        {fmt(item.before)} → <span className="text-ink">{fmt(item.after)}</span>
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {preview.conversation_picks.length > 0 && (
              <div data-testid="switch-all-preview-picks">
                <div className="mb-1 text-submeta font-semibold text-ink-2">
                  {t("settings-modelconfiguration.bulk_section_picks", { count: preview.conversation_picks.length })}
                </div>
                <div className="divide-y divide-line rounded-control bg-inset px-3">
                  {preview.conversation_picks.map((item) => (
                    <div key={item.session_id} className="py-2">
                      <div className="font-medium text-ink">{item.title}</div>
                      <div className="text-submeta text-ink-3">{fmt(item.current)}</div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {preview.routine_overrides.length > 0 && (
              <div data-testid="switch-all-preview-routines">
                <div className="mb-1 text-submeta font-semibold text-ink-2">
                  {t("settings-modelconfiguration.bulk_section_routines", { count: preview.routine_overrides.length })}
                </div>
                <div className="divide-y divide-line rounded-control bg-inset px-3">
                  {preview.routine_overrides.map((item) => (
                    <div key={item.task_id} className="py-2">
                      <div className="font-medium text-ink">{item.title}</div>
                      <div className="text-submeta text-ink-3">{fmt(item.current)}</div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {preview.skipped.length > 0 && (
              <div data-testid="switch-all-preview-skipped">
                <div className="mb-1 text-submeta font-semibold text-ink-2">
                  {t("settings-modelconfiguration.bulk_section_skipped", { count: preview.skipped.length })}
                </div>
                <div className="divide-y divide-line rounded-control bg-inset px-3">
                  {preview.skipped.map((item, idx) => {
                    const warn = item.code !== "already_matches";
                    return (
                      <div key={`${item.purpose_id || item.tier || item.name}-${idx}`} className="py-2">
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-medium text-ink">{item.name}</span>
                          <Pill tone={warn ? "orange" : undefined}>
                            {warn
                              ? t("settings-modelconfiguration.bulk_skip_badge")
                              : t("settings-modelconfiguration.bulk_same_badge")}
                          </Pill>
                        </div>
                        <div className={`mt-0.5 text-submeta ${warn ? "text-orange" : "text-ink-3"}`}>{item.reason}</div>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}

            {preview.rollback_available && (
              <p className="text-submeta text-ink-3">{t("settings-modelconfiguration.bulk_rollback_hint")}</p>
            )}
          </div>
        )}
      </Dialog>

      <Dialog
        open={Boolean(resetPreview)}
        onClose={() => !resetBusy && setResetPreview(null)}
        title={t("settings-modelconfiguration.bulk_reset_dialog_title")}
        width={480}
        footer={
          <>
            <Button tone="quiet" disabled={resetBusy} onClick={() => setResetPreview(null)}>
              {t("settings-modelconfiguration.bulk_cancel")}
            </Button>
            <Button
              tone="primary"
              testId="reset-overrides-confirm-btn"
              busy={resetBusy}
              disabled={resetBusy || resetSelectedCount === 0}
              onClick={() => void confirmResetOverrides()}
            >
              {t("settings-modelconfiguration.bulk_reset_confirm_action")}
            </Button>
          </>
        }
      >
        {resetPreview && (
          <div className="flex flex-col gap-3 text-label">
            <p className="text-submeta text-ink-3">{t("settings-modelconfiguration.bulk_reset_dialog_hint")}</p>
            {resetPreview.conversation_picks.length === 0 && resetPreview.routine_overrides.length === 0 ? (
              <p className="text-submeta text-ink-2" data-testid="reset-overrides-empty">
                {t("settings-modelconfiguration.bulk_reset_none")}
              </p>
            ) : (
              <>
                {resetPreview.conversation_picks.length > 0 && (
                  <div className="rounded-control bg-inset px-3 py-2">
                    <label className="flex cursor-pointer items-center gap-2 font-medium text-ink">
                      <input
                        type="checkbox"
                        data-testid="reset-dialog-picks"
                        checked={resetPicks}
                        onChange={(e) => setResetPicks(e.target.checked)}
                      />
                      <span>
                        {t("settings-modelconfiguration.bulk_section_picks", {
                          count: resetPreview.conversation_picks.length,
                        })}
                      </span>
                    </label>
                    <div className="mt-1.5 divide-y divide-line">
                      {resetPreview.conversation_picks.map((item) => (
                        <div key={item.session_id} className="py-1.5">
                          <div className="text-label text-ink">{item.title}</div>
                          <div className="text-submeta text-ink-3">{fmt(item.current)}</div>
                        </div>
                      ))}
                    </div>
                  </div>
                )}
                {resetPreview.routine_overrides.length > 0 && (
                  <div className="rounded-control bg-inset px-3 py-2">
                    <label className="flex cursor-pointer items-center gap-2 font-medium text-ink">
                      <input
                        type="checkbox"
                        data-testid="reset-dialog-routines"
                        checked={resetRoutines}
                        onChange={(e) => setResetRoutines(e.target.checked)}
                      />
                      <span>
                        {t("settings-modelconfiguration.bulk_section_routines", {
                          count: resetPreview.routine_overrides.length,
                        })}
                      </span>
                    </label>
                    <div className="mt-1.5 divide-y divide-line">
                      {resetPreview.routine_overrides.map((item) => (
                        <div key={item.task_id} className="py-1.5">
                          <div className="text-label text-ink">{item.title}</div>
                          <div className="text-submeta text-ink-3">{fmt(item.current)}</div>
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </>
            )}
            {resetError && (
              <p role="alert" className="text-submeta text-red">
                {resetError}
              </p>
            )}
          </div>
        )}
      </Dialog>
    </div>
  );
}
