// Explicit one-shot confirmation for opening a private or local-network URL in the remote URL browser, or for
// continuing to a private URL after the node blocked it. This is intentionally a small unmanaged leaf rather than a
// placement-gated control: the optional link-routing picker placement (`core/link-routing.choose-machine`) starts
// hidden, and a rule-driven `open_mode: in_app` link never reads that projection, so gating this action there made the
// private-network confirmation unreachable in the default configuration. Its actions are atomic (`onConfirm`,
// `onDismiss`).
import { Button, IconButton } from "../../ui/atoms";
import { t } from "../../i18n";

export function RemotePrivateConfirm({ onConfirm, onDismiss, secondary }: { onConfirm: () => void; onDismiss?: () => void; secondary?: boolean }) {
  return (
    <>
      <Button icon="web" tone={secondary ? "secondary" : undefined} className={secondary ? "touch-hit" : undefined} onClick={onConfirm}>
        {t("preview.allow_private")}
      </Button>
      {onDismiss && <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onDismiss} />}
    </>
  );
}
