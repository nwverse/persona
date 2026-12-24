// "Rewind to here" outside a message's own menu: on a message Persona drew without one (task supervision, a relayed message, a
// schedule) once it is turned on in Interface Layout, and the way out of a refused turn. Both only where the conversation can be
// rewound to any point.
import { useMemo } from "react";
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button, cx } from "../../ui/atoms";
import { NARROW_QUERY, useMedia } from "../../ui/overlay";
import { useChatActions, type ChatActions } from "./chat-actions";
import { projectRewind, REWIND_TURN } from "./rewind-placements";

/** `quiet`: over the top corner of a message that is drawn in full, taking no room in the chat: it shows with the pointer or the
 *  focus on the message (`group/rewind`), and always on a touch screen. */
export function RewindHere({ itemId, quiet, className }: { itemId?: string; quiet?: boolean; className?: string }) {
  const rewind = useChatActions()?.rewindPoint;
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW_QUERY);
  const placement = useMemo(() => projectRewind(publicPlacements, narrow ? "compact" : "regular"), [publicPlacements, narrow]);
  if (!rewind || !itemId || itemId.startsWith("line") || !itemId.includes("#")) return null;
  return (
    <>
      {placement.showTurn && (
        <Button tone="quiet" size="sm" icon="undo" testId="rewind-here" data-ui-placement={REWIND_TURN} onClick={() => rewind.open(itemId)}
          className={cx("shrink-0", quiet && "absolute top-0 right-0 z-10 bg-surface group-hover/rewind:opacity-100 focus-visible:opacity-100 [@media(hover:hover)]:opacity-0", className)}>
          {t("rewind.menu")}
        </Button>
      )}
    </>
  );
}

/** The way out of a refused turn. What was refused stays in the conversation, so every later turn is refused too until it goes back
 *  to before the cause: this recovers it, and the confirmation leads further back when the cause is an earlier turn. `rewind`: the
 *  chat's, for the error over the composer, which stands outside the messages' context. */
export function RefusedTurnRecovery({ itemId, rewind: given }: { itemId?: string; rewind?: ChatActions["rewindPoint"] }) {
  const inChat = useChatActions()?.rewindPoint;
  const rewind = given ?? inChat;
  if (!rewind || !itemId?.includes("#") || itemId.startsWith("err-turn:")) return null;
  const recover = () => rewind.open(itemId);
  return <Button size="sm" icon="undo" className="touch-hit" testId="rewind-refused" onClick={recover}>{t("chat-rewind-list.refused_action")}</Button>;
}
