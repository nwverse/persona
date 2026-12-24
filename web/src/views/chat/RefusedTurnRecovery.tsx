// The way out of a refused turn. What was refused stays in the conversation, so every later turn is refused too until it goes back to
// before the cause: this recovers it, and the confirmation leads further back when the cause is an earlier turn.
import { t } from "../../i18n";
import { Button } from "../../ui/atoms";
import { useChatActions } from "./chat-actions";

/** `onRewindTo`: the chat's, for the error over the composer, which stands outside the messages' context. */
export function RefusedTurnRecovery({ itemId, onRewindTo }: { itemId?: string; onRewindTo?: (itemId: string) => void }) {
  const inChat = useChatActions()?.rewind?.open;
  const open = onRewindTo ?? inChat;
  if (!open || !itemId?.includes("#") || itemId.startsWith("err-turn:")) return null;
  const recover = () => open(itemId);
  return <Button size="sm" icon="undo" className="touch-hit" testId="rewind-refused" onClick={recover}>{t("chat-rewind-list.refused_action")}</Button>;
}
