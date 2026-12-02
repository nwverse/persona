// Subordinate module controls nested under the tasks_kernel Labs card (#19908).
// Shows Personal To-dos with a clear subordinate/greyed-out state when tasks_kernel is off,
// explains that Manager module enablement takes effect on Manager restart, and preserves existing data.
import { useState, useSyncExternalStore } from "react";
import { moduleFeature } from "../../core/module-flags";
import { hubServes, moduleOn, subscribeModules, useModuleStates } from "../../core/module-host";
import { moduleSwitchedOff } from "../../core/module-switch";
import { setModuleSwitchedOff } from "../../core/module-switch-write";
import { t } from "../../i18n";
import { getTasksKernelState, subscribeTasksKernelState } from "../../lib/labs-tasks-kernel";
import { sameManager, shownManager } from "../../lib/manager-choice";
import { navigate, parse } from "../../lib/router";
import { showTurnedOnPage } from "../../lib/sidebar-pages";
import { useStore } from "../../lib/store";
import { Button, Pill, cx } from "../../ui/atoms";
import { Switch } from "./SettingsParts";

const PERSONAL_TODOS_ID = "personal-todos";
const PERSONAL_TODOS_FEATURE = moduleFeature(PERSONAL_TODOS_ID);

export function TasksKernelModules({ manager }: { manager: string }) {
  const snapshot = useSyncExternalStore(
    subscribeTasksKernelState,
    () => getTasksKernelState(manager),
    () => null,
  );
  const storeAssistant = useStore((s) => s.assistant);
  const fallbackMatches = storeAssistant !== null && sameManager(storeAssistant.manager ?? shownManager(), manager);
  const kernelSupported = snapshot
    ? snapshot.supported
    : fallbackMatches && typeof storeAssistant.tasks_kernel === "boolean";
  const kernelOn = snapshot
    ? snapshot.enabled
    : fallbackMatches && storeAssistant.tasks_kernel === true;

  // Subscribe to hub feature updates and browser module switch changes.
  useModuleStates();
  const browserOff = useSyncExternalStore(
    subscribeModules,
    () => moduleSwitchedOff(PERSONAL_TODOS_ID),
    () => false,
  );
  const offeredByManager = useStore((s) => hubServes(PERSONAL_TODOS_FEATURE, s));
  const [savedNotice, setSavedNotice] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const canToggle = kernelOn && offeredByManager;
  const active = canToggle && !browserOff;
  const openable = active && moduleOn(PERSONAL_TODOS_ID);

  const handleToggle = (nextOn: boolean) => {
    if (!canToggle) return;
    setSaveError(null);
    const ok = setModuleSwitchedOff(PERSONAL_TODOS_ID, !nextOn);
    if (!ok) {
      setSaveError(t("settings-labs.save_failed"));
      setSavedNotice(false);
      return;
    }
    if (nextOn) showTurnedOnPage(PERSONAL_TODOS_ID);
    setSavedNotice(true);
  };

  return (
    <div
      data-tasks-kernel-modules=""
      data-kernel-enabled={kernelOn ? "true" : "false"}
      className="border-t border-line bg-inset px-4 py-3"
    >
      <div className="mb-2 flex items-center justify-between gap-2">
        <h3 className="text-label font-medium text-ink-2">
          {t("settings-labs.tasks_kernel_modules_title")}
        </h3>
        <span aria-live="polite" className={savedNotice ? "text-submeta text-green" : "sr-only"}>
          {savedNotice && t("settings-configuration.saved")}
        </span>
      </div>

      {saveError && (
        <p role="alert" className="mb-2 text-submeta leading-snug text-red">
          {saveError}
        </p>
      )}

      <div
        data-tasks-kernel-module={PERSONAL_TODOS_ID}
        data-subordinate-disabled={!kernelOn ? "true" : undefined}
        className={cx(
          "flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5 transition-opacity",
          !kernelOn && "opacity-60",
        )}
      >
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-meta font-medium text-ink">
                {t("settings-labs.personal_todos_module_title")}
              </span>
              {!kernelOn ? (
                <Pill>{t("settings-labs.personal_todos_requires_kernel_badge")}</Pill>
              ) : offeredByManager ? (
                <Pill tone={active ? "green" : undefined}>
                  {active ? t("settings-labs.personal_todos_status_active") : t("settings-labs.personal_todos_status_hidden")}
                </Pill>
              ) : (
                <Pill>{t("settings-labs.personal_todos_restart_badge")}</Pill>
              )}
            </div>
            <p className="mt-0.5 text-submeta leading-snug text-ink-2">
              {t("settings-labs.personal_todos_module_hint")}
            </p>
          </div>
          <Switch
            on={active}
            onChange={handleToggle}
            disabled={!canToggle}
            label={t("settings-labs.personal_todos_module_title")}
          />
        </div>

        <p
          data-testid="personal-todos-module-note"
          className="text-submeta leading-relaxed text-ink-3"
        >
          {!kernelSupported
            ? t("settings-labs.tasks_kernel_unsupported")
            : !kernelOn
              ? t("settings-labs.personal_todos_requires_kernel")
              : offeredByManager
                ? t("settings-labs.personal_todos_restart_note")
                : t("settings-labs.personal_todos_pending_restart")}
        </p>

        {openable && (
          <div className="flex justify-end pt-0.5">
            <Button
              size="sm"
              tone="secondary"
              icon="arrowUpRight"
              testId="personal-todos-open-module"
              onClick={() => navigate(parse("/personal-todos"))}
            >
              {t("settings-labs.personal_todos_open")}
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
