// Under a card this page can't answer (#7497): why, and the one way to answer it here where there is one (Live link,
// the ⋯ menu's action). Once linked, the session's new row can approve, the card answers and this line goes. Off the
// first screen and the idle tier: Interactions.tsx loads it (lazyPage) with the first card that is blocked, its strings
// (`chat-cardblocked`) in the rest of the catalog.
import { useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { attachLive } from "../../lib/attach-live";
import { sessionCan } from "../../lib/format";
import { getSession, useStore } from "../../lib/store";
import type { Interaction } from "../../lib/types";
import { Button, toast } from "../../ui/atoms";

/** Stop button for a card only another app takes the answer to (#41220): interrupting the turn still works from here. */
export function CardToReadStop({ ix }: { ix: Interaction }) {
  const canStop = useStore((s) => s.conn !== "offline" && sessionCan(getSession(ix.machine_id, ix.session_id), "interrupt"));
  const [stopping, setStopping] = useState(false);
  if (!canStop) return null;
  const stop = () => {
    setStopping(true);
    void import("../../lib/interrupt-agent")
      .then(({ interruptAgent }) => interruptAgent(ix.machine_id, ix.session_id))
      .then(() => { toast(t("chat-chatview.interrupted")); })
      .catch((e) => { toast(t("chat-chatview.interrupt_failed", { error: errorText(e) }), "error"); })
      .finally(() => { setStopping(false); });
  };
  return (
    <Button size="sm" className="touch-hit shrink-0" busy={stopping} disabled={stopping} onClick={stop}>
      {t("chat-cardblocked.stop")}
    </Button>
  );
}

export function CardBlockedLine({ ix, block }: { ix: Interaction; block: "attach" | "computer" }) {
  const [linking, setLinking] = useState(false);
  const link = async () => {
    setLinking(true);
    try {
      await attachLive(ix);
    } finally {
      setLinking(false);
    }
  };
  return (
    <div data-card-blocked={block} role="status" className="mt-1 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 px-1 text-xs text-attention">
      <p className="min-w-0 flex-1 basis-64 [overflow-wrap:anywhere]">{t(ix.terminal_only && ix.kind === "screen" ? "chat-cardblocked.hooks_review" : ix.question_source_unavailable ? "chat-cardblocked.source_unavailable" : block === "attach" ? "chat-cardblocked.attach" : "chat-cardblocked.computer")}</p>
      {block === "attach" && (
        <Button size="sm" icon="link" busy={linking} disabled={linking} onClick={() => void link()}>
          {t("chat-chatview.attach")}
        </Button>
      )}
    </div>
  );
}
