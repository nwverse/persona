// The conversation's title, renamed in place in its header (ChatView.tsx): off the first screen, in the chunk fetched
// after the first paint (views/after-paint.tsx).
import { useState } from "react";
import { t } from "../../i18n";
import type { Session } from "../../lib/types";
import { useTitleEditor } from "./SessionDialogs";

/** The title being renamed in place (#5421, cindy's SessionRenameInput): Enter or leaving the field saves, Esc cancels
 *  (and keeps Esc from stopping the Agent). An unchanged or empty title saves nothing (useTitleEditor, which a sidebar
 *  row's field shares, #36309). */
export function TitleEditor({ session, title, onClose }: { session: Session; title: string; onClose: () => void }) {
  const [value, setValue] = useState(title);
  const field = useTitleEditor(session, title, value, onClose);
  return (
    <input
      ref={field.input}
      value={value}
      aria-label={t("chat-chatview.rename_title")}
      data-chat-title-input
      onChange={(e) => setValue(e.target.value)}
      onBlur={field.commit}
      onKeyDown={field.keys}
      className="h-7 w-72 max-w-[40vw] min-w-0 rounded-control bg-surface px-2 text-[14px] font-medium text-ink shadow-btn outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
    />
  );
}
