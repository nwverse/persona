// A deferred edge-sign-in reload: shown only when a draft, attachment or in-flight message made an immediate document
// reload unsafe. It keeps the current page alive and lets the owner finish durable writes before choosing to reload.
import { useSyncExternalStore, useState } from "react";
import { t } from "../i18n";
import { reloadForSignIn } from "../lib/edge-auth";
import {
  dismissSignInRequired,
  finishSignInPreservation,
  signInPreservationState,
  subscribeSignInPreservation,
} from "../lib/sign-in-preservation";
import { Button } from "../ui/atoms";

export function EdgeAuthBanner() {
  const state = useSyncExternalStore(subscribeSignInPreservation, signInPreservationState, signInPreservationState);
  const [busy, setBusy] = useState(false);
  if (!state.required) return null;
  const recover = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await finishSignInPreservation();
      reloadForSignIn(Date.now(), undefined, undefined, true);
    } finally {
      setBusy(false);
    }
  };
  const dismiss = () => dismissSignInRequired();
  return (
    <div
      role="status"
      data-edge-auth-banner=""
      className="flex shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-line bg-inset px-3 py-1.5 text-xs text-ink-2"
    >
      <span className="min-w-0">
        {state.saving || busy ? t("app.edge_auth_saving") : t("app.edge_auth_required")}
      </span>
      <span className="flex shrink-0 items-center gap-2">
        <Button tone="secondary" size="sm" disabled={busy} onClick={() => void recover()}>
          {t("app.edge_auth_sign_in")}
        </Button>
        <button type="button" className="whitespace-nowrap text-ink-3 hover:text-ink-2" onClick={dismiss}>
          {t("app.edge_auth_dismiss")}
        </button>
      </span>
    </div>
  );
}
