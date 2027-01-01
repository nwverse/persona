import { memo, Suspense, useCallback, useEffect, useMemo, useRef, type ComponentProps } from "react";
import { t } from "../../i18n";
import { stoppedClaudeModes } from "../../lib/model-switch";
import { onDemand } from "../../lib/on-demand";
import { modeTitle, nativeCodexModes } from "../../lib/session-actions";
import type { Session } from "../../lib/types";
import { askConfirm } from "../../ui/confirm";
import { applyModes } from "./SessionDialogs";
import type * as PermissionPickerMod from "./PermissionPicker";

const permissionPickerMod = onDemand(() => import("./PermissionPicker"));

export const preloadPermissionPicker = () => permissionPickerMod.load();

export const PermissionPicker = memo(function PermissionPicker(
  props: ComponentProps<typeof PermissionPickerMod.PermissionPicker>,
) {
  const mod = permissionPickerMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.PermissionPicker {...props} /></Suspense> : null;
});

const PLAN = "plan";

/** The + panel's Plan mode row (#5324): checked while the session plans; unchecking goes back to the mode it had before, as
 *  this page saw it (`leavePlanTo`). Undefined where the session has no modes to switch. */
export interface PlanMode {
  on: boolean;
  toggle: () => void;
}

// the mode each chat had before Plan mode, as this page saw it
const beforePlan = new Map<string, string>();

export function usePlanMode(session: Session | undefined, assistant?: boolean): PlanMode | undefined {
  const latest = useRef(session);
  latest.current = session;
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  const allowed = session?.capabilities?.permission_modes;
  const key = session && !nativeCodexModes(session) && (!allowed?.length || allowed.includes(PLAN)) &&
    (session.capabilities?.send !== false || stoppedClaudeModes(session)) ? `${session.machine_id}/${session.session_id}` : "";
  const mode = session?.permission_mode;
  useEffect(() => {
    if (key && mode && mode !== PLAN) beforePlan.set(key, mode);
  }, [key, mode]);
  const toggle = useCallback(() => {
    const s = latest.current;
    if (!s) return;
    void import("../../lib/header-mode").then(({ leavePlanTo, modeConfirmation }) => {
      const currentStart = latest.current ?? s;
      const to = currentStart.permission_mode === PLAN ? leavePlanTo(currentStart, beforePlan.get(`${currentStart.machine_id}/${currentStart.session_id}`), assistant) : PLAN;
      const apply = () => void applyModes(() => latest.current ?? currentStart, { permission_mode: to }, { permission_mode: currentStart.permission_mode });
      if (modeConfirmation(currentStart, to, assistant) !== "leave") return apply();
      const verb = t("chat-sessiondialogs.leave_bypass_confirm", { mode: modeTitle(to) });
      void askConfirm({ title: verb, message: t("chat-sessiondialogs.leave_bypass_detail"), confirmLabel: verb }).then((ok) => {
        const current = latest.current;
        if (ok && mounted.current && current?.machine_id === currentStart.machine_id && current.session_id === currentStart.session_id
          && current.permission_mode === currentStart.permission_mode) apply();
      });
    });
  }, [assistant]);
  const on = mode === PLAN;
  return useMemo(() => (key ? { on, toggle } : undefined), [key, on, toggle]);
}
