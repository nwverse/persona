// A deferred edge-sign-in reload uses the existing sticky global toast: it stays until the owner closes it or uses
// its action, and it needs no new shell slot. The action waits for draft/outbox image writes, then continues to the
// sign-in layer. Repeated interceptions while the notice is already open do not stack more toasts.
import { t } from "../i18n";
import { dropToastsSaying, toast } from "../ui/atoms";
import { reloadForSignIn } from "./edge-auth";
import { finishSignInPreservation, signInPreservationState, subscribeSignInPreservation } from "./sign-in-preservation";

let shown = false;

export function watchEdgeAuthPreservation(): () => void {
  const update = () => {
    const state = signInPreservationState();
    if (!state.required) {
      if (shown) dropToastsSaying(t("app.edge_auth_required"));
      shown = false;
      return;
    }
    if (shown) return;
    shown = true;
    toast(t("app.edge_auth_required"), "info", {
      label: t("app.edge_auth_sign_in"),
      sticky: true,
      run: () => {
        void (async () => {
          await finishSignInPreservation();
          reloadForSignIn(Date.now(), undefined, undefined, true);
        })();
      },
    });
  };
  update();
  return subscribeSignInPreservation(update);
}

/** Test isolation for the single-notice guard. */
export function resetEdgeAuthNoticeForTests(): void {
  shown = false;
}
