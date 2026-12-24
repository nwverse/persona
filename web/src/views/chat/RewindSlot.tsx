// Where "Rewind to here" sits on a message Persona drew without a menu. A chunk of its own: the first screen does not wait for it.
import { cx } from "../../ui/atoms";
import { RewindHere } from "./RewindHere";

/** `corner`: over the top corner of a message that is drawn in full, taking no room in the chat; it shows with the pointer or the
 *  focus on the message (`group/rewind`), and always on a touch screen. Otherwise a line of its own inside the opened row. */
export function RewindSlot({ itemId, corner }: { itemId?: string; corner: boolean }) {
  return (
    <div className={cx("empty:hidden", corner
      ? "absolute top-0 right-0 z-10 rounded-control bg-surface group-hover/rewind:opacity-100 focus-within:opacity-100 [@media(hover:hover)]:opacity-0"
      : "-ml-2 self-start")}>
      <RewindHere itemId={itemId} />
    </div>
  );
}
