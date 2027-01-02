// Small unmanaged leaf for the remote preview handoff banner (RFC #51948 Stage A1 Slice 4). Like
// RemotePrivateConfirm this is intentionally not a placement-gated toolbar entry: the handoff banner sits in the
// existing bar area and its single action is atomic (onConfirm), so it adds no toolbar placement.
import { useState } from "react";
import { Button } from "../../ui/atoms";
import { t } from "../../i18n";
import { openHandoffInBrowser, safeHandoffHTTPURL } from "../../lib/preview-handoff";

/** One-click handoff to the target computer's real browser with in-flight/opened/error states. */
export function PreviewHandoffControl({ mid, url, supportsOpenURL, allowPrivate }: {
  mid: string;
  url: string;
  supportsOpenURL: boolean;
  allowPrivate: boolean;
}) {
  const [state, setState] = useState<{ status: "idle" | "sending" | "opened" | "error"; error?: string }>({ status: "idle" });
  const safe = safeHandoffHTTPURL(url);
  if (!safe || !supportsOpenURL) return null;
  const onConfirm = async () => {
    if (state.status === "sending") return;
    setState({ status: "sending" });
    const result = await openHandoffInBrowser(mid, safe, allowPrivate === true);
    if (result.ok) setState({ status: "opened" });
    else setState({ status: "error", error: result.error || result.code || "" });
  };
  return (
    <span
      data-preview-handoff-open
      data-preview-handoff-status={state.status}
      className="inline-flex min-w-0 shrink-0 items-center gap-2"
    >
      {state.status === "opened" ? (
        <span className="text-label text-ink-2">{t("preview.handoff_opened")}</span>
      ) : (
        <Button tone="secondary" className="touch-hit" disabled={state.status === "sending"} onClick={onConfirm}>
          {state.status === "sending" ? t("preview.handoff_opening") : t("preview.handoff_open_browser")}
        </Button>
      )}
      {state.status === "error" && (
        <span role="alert" className="line-clamp-2 min-w-0 max-w-64 text-label text-red" title={state.error}>
          {t("preview.handoff_open_failed", { error: state.error || "" })}
        </span>
      )}
    </span>
  );
}
