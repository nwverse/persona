// Subordinate module controls nested under the tasks_kernel Labs card (#19908).
// Shows Personal To-dos and Task Workspace with a clear subordinate/greyed-out state when
// tasks_kernel is off, explains that Manager module enablement takes effect on Manager restart,
// and preserves existing data.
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

interface SubordinateModuleSpec {
  id: string;
  feature: string;
  openPath: string;
  hasSidebarPage: boolean;
  noteTestId: string;
  openTestId: string;
  keys: {
    title: string;
    hint: string;
    requiresKernelBadge: string;
    statusActive: string;
    statusHidden: string;
    restartBadge: string;
    requiresKernel: string;
    restartNote: string;
    pendingRestart: string;
    openLabel: string;
  };
}

const SUBORDINATE_MODULES: readonly SubordinateModuleSpec[] = [
  {
    id: "personal-todos",
    feature: moduleFeature("personal-todos"),
    openPath: "/personal-todos",
    hasSidebarPage: true,
    noteTestId: "personal-todos-module-note",
    openTestId: "personal-todos-open-module",
    keys: {
      title: "settings-labs.personal_todos_module_title",
      hint: "settings-labs.personal_todos_module_hint",
      requiresKernelBadge: "settings-labs.personal_todos_requires_kernel_badge",
      statusActive: "settings-labs.personal_todos_status_active",
      statusHidden: "settings-labs.personal_todos_status_hidden",
      restartBadge: "settings-labs.personal_todos_restart_badge",
      requiresKernel: "settings-labs.personal_todos_requires_kernel",
      restartNote: "settings-labs.personal_todos_restart_note",
      pendingRestart: "settings-labs.personal_todos_pending_restart",
      openLabel: "settings-labs.personal_todos_open",
    },
  },
  {
    id: "task-workspace",
    feature: moduleFeature("task-workspace"),
    openPath: "/tasks",
    hasSidebarPage: false,
    noteTestId: "task-workspace-module-note",
    openTestId: "task-workspace-open-module",
    keys: {
      title: "settings-labs.task_workspace_module_title",
      hint: "settings-labs.task_workspace_module_hint",
      requiresKernelBadge: "settings-labs.personal_todos_requires_kernel_badge",
      statusActive: "settings-labs.personal_todos_status_active",
      statusHidden: "settings-labs.personal_todos_status_hidden",
      restartBadge: "settings-labs.personal_todos_restart_badge",
      requiresKernel: "settings-labs.task_workspace_requires_kernel",
      restartNote: "settings-labs.task_workspace_restart_note",
      pendingRestart: "settings-labs.task_workspace_pending_restart",
      openLabel: "settings-labs.task_workspace_open",
    },
  },
];

function SubordinateModuleRow({
  spec,
  kernelSupported,
  kernelOn,
  onSaved,
  onSaveError,
}: {
  spec: SubordinateModuleSpec;
  kernelSupported: boolean;
  kernelOn: boolean;
  onSaved: () => void;
  onSaveError: (msg: string | null) => void;
}) {
  const browserOff = useSyncExternalStore(
    subscribeModules,
    () => moduleSwitchedOff(spec.id),
    () => false,
  );
  const offeredByManager = useStore((s) => hubServes(spec.feature, s));

  const canToggle = kernelOn && offeredByManager;
  const active = canToggle && !browserOff;
  const openable = active && moduleOn(spec.id);

  const handleToggle = (nextOn: boolean) => {
    if (!canToggle) return;
    onSaveError(null);
    const ok = setModuleSwitchedOff(spec.id, !nextOn);
    if (!ok) {
      onSaveError(t("settings-labs.save_failed"));
      return;
    }
    if (nextOn && spec.hasSidebarPage) showTurnedOnPage(spec.id);
    onSaved();
  };

  return (
    <div
      data-tasks-kernel-module={spec.id}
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
              {t(spec.keys.title)}
            </span>
            {!kernelOn ? (
              <Pill>{t(spec.keys.requiresKernelBadge)}</Pill>
            ) : offeredByManager ? (
              <Pill tone={active ? "green" : undefined}>
                {active ? t(spec.keys.statusActive) : t(spec.keys.statusHidden)}
              </Pill>
            ) : (
              <Pill>{t(spec.keys.restartBadge)}</Pill>
            )}
          </div>
          <p className="mt-0.5 text-submeta leading-snug text-ink-2">
            {t(spec.keys.hint)}
          </p>
        </div>
        <Switch
          on={active}
          onChange={handleToggle}
          disabled={!canToggle}
          label={t(spec.keys.title)}
        />
      </div>

      <p
        data-testid={spec.noteTestId}
        className="text-submeta leading-relaxed text-ink-3"
      >
        {!kernelSupported
          ? t("settings-labs.tasks_kernel_unsupported")
          : !kernelOn
            ? t(spec.keys.requiresKernel)
            : offeredByManager
              ? t(spec.keys.restartNote)
              : t(spec.keys.pendingRestart)}
      </p>

      {openable && (
        <div className="flex justify-end pt-0.5">
          <Button
            size="sm"
            tone="secondary"
            icon="arrowUpRight"
            testId={spec.openTestId}
            onClick={() => navigate(parse(spec.openPath))}
          >
            {t(spec.keys.openLabel)}
          </Button>
        </div>
      )}
    </div>
  );
}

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
  const [savedNotice, setSavedNotice] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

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

      <div className="flex flex-col gap-2.5">
        {SUBORDINATE_MODULES.map((spec) => (
          <SubordinateModuleRow
            key={spec.id}
            spec={spec}
            kernelSupported={kernelSupported}
            kernelOn={kernelOn}
            onSaved={() => setSavedNotice(true)}
            onSaveError={(msg) => {
              setSaveError(msg);
              if (msg) setSavedNotice(false);
            }}
          />
        ))}
      </div>
    </div>
  );
}
