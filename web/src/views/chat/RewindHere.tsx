// "Rewind to here" on a message Persona drew without a menu (task supervision, a relayed message, a schedule), where the conversation
// can be rewound to any point. Off until it is turned on in Interface Layout: the chat works that out once for all its messages
// (`rewind.onMessages`), and none of them mounts this until then.
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button } from "../../ui/atoms";
import { useChatActions } from "./chat-actions";
import { projectRewind, REWIND_TURN } from "./rewind-placements";

export function RewindHere({ itemId }: { itemId?: string }) {
  const rewind = useChatActions()?.rewind;
  const placement = projectRewind(usePublicUIPlacements(), rewind?.onMessages ?? "regular");
  const open = rewind?.open;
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
