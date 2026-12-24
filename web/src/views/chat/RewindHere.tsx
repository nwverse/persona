// "Rewind to here" outside a message's own menu: on a turn that Persona drew as one line (task supervision, a relayed message, a
// schedule), and under a refused turn. Shown only where the conversation can be rewound to any point.
import { t } from "../../i18n";
import { Button, cx } from "../../ui/atoms";
import { useChatActions, type ChatActions } from "./chat-actions";

/** `quiet`: over the top corner of a message that is drawn in full, taking no room in the chat: it shows with the pointer or the
 *  focus on the message (`group/rewind`), and always on a touch screen. */
export function RewindHere({ itemId, quiet, className }: { itemId?: string; quiet?: boolean; className?: string }) {
  const rewind = useChatActions()?.rewindPoint;
  if (!rewind || !itemId || itemId.startsWith("line") || !itemId.includes("#")) return null;
  return (
    // rewinds to before a turn drawn as one line
    <Button tone="quiet" size="sm" icon="undo" testId="rewind-here" onClick={() => rewind.open(itemId)}
      className={cx("shrink-0", quiet && "absolute top-0 right-0 z-10 bg-surface group-hover/rewind:opacity-100 focus-visible:opacity-100 [@media(hover:hover)]:opacity-0", className)}>
      {t("rewind.menu")}
    </Button>
  );
}

/** The ways out of a refused turn: before it, or further back when the cause is an earlier one. `rewind`: the chat's, for the error
 *  over the composer, which stands outside the messages' context. */
export function RefusedTurnActions({ itemId, rewind: given }: { itemId?: string; rewind?: ChatActions["rewindPoint"] }) {
  const inChat = useChatActions()?.rewindPoint;
  const rewind = given ?? inChat;
  if (!rewind) return null;
  return (
    <>
      {itemId?.includes("#") && !itemId.startsWith("err-turn:") && (
        // goes back to before the refused turn
        <Button size="sm" icon="undo" className="touch-hit" testId="rewind-refused" onClick={() => rewind.open(itemId)}>{t("chat-rewind-list.refused_action")}</Button>
      )}
      {/* opens the turn list to go further back */}
      <Button size="sm" tone="quiet" className="touch-hit" testId="rewind-refused-more" onClick={() => rewind.open()}>{t("chat-rewind-list.refused_more")}</Button>
    </>
  );
}
