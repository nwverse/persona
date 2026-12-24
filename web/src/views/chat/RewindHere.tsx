// "Rewind to here" outside a message's own menu: on a message Persona drew without one (task supervision, a relayed message, a
// schedule) once it is turned on in Interface Layout, where the conversation can be rewound to any point.
import { useMemo } from "react";
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button } from "../../ui/atoms";
import { NARROW_QUERY, useMedia } from "../../ui/overlay";
import { useChatActions } from "./chat-actions";
import { projectRewind, REWIND_TURN } from "./rewind-placements";

export function RewindHere({ itemId }: { itemId?: string }) {
  const open = useChatActions()?.rewind?.open;
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW_QUERY);
  const placement = useMemo(() => projectRewind(publicPlacements, narrow ? "compact" : "regular"), [publicPlacements, narrow]);
  if (!open || !itemId || itemId.startsWith("line") || !itemId.includes("#")) return null;
  return (
    <>
      {placement.showTurn && (
        <Button tone="quiet" size="sm" icon="undo" testId="rewind-here" data-ui-placement={REWIND_TURN} onClick={() => open(itemId)}>
          {t("rewind.menu")}
        </Button>
      )}
    </>
  );
}
