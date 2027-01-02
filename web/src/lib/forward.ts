// Forwarding a message (#3899, the web's side of #3807; iOS Forward.swift; docs/protocol/protocol.md "Forwarded messages"):
// a message's actions › Forward › a target, and that chat opens with the message over its box as a card. Several at once
// (#3838): Forward to's Select messages… picks more in the chat (lib/message-pick.ts), one block each, in the chat's order;
// which make one card and their words are lib/forward-group.ts, which only their own chunk loads. What goes out
// is the user's own message there: a `<persona-context kind="forward">` block (the original and where it came from)
// before the note typed under it, sent with the chat's usual send (lib/links.ts withContexts). Nothing is written back
// to the original chat. The picker is views/chat/ForwardDialog.tsx, its lists lib/forward-targets.ts; this file is what
// the chat itself needs: the block's card words and the event that opens the picker (the picked message as a forward is
// lib/forward-draft.ts, which only the chunks that forward load);
// writing the block is lib/forward-block.ts, which only the picker loads. No DOM here.
import { t } from "../i18n";
import { isAppLink } from "./compatibility";
import { clock } from "./format";
import { plainMarkdownLines } from "./plain-markdown";

export {
  FORWARD_KIND,
  jumpWhenOpen,
  onOpenForward,
  openForward,
  peekJump,
  takeJump,
  type ForwardBatch,
  type ForwardChat,
  type ForwardDraft,
  type ForwardPick,
  type ForwardRole,
  type ForwardSource,
} from "./forward-state";

/** A forward's attributes, read or written: what the block carries besides kind, title, url and text. */
type Attrs = Record<string, string | undefined> | undefined;

/** The session and item a forward's `url` names (`msg` when the link has no item); null when it names none. */
export function forwardOrigin(url: string, msg?: string): { machine: string; session: string; item?: string } | null {
  if (!isAppLink(url)) return null;
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return null;
  }
  if (u.host !== "session") return null;
  let parts: string[];
  try {
    parts = u.pathname.split("/").filter(Boolean).map(decodeURIComponent);
  } catch {
    return null;
  }
  if (parts.length !== 2) return null;
  const item = u.searchParams.get("at") || msg || undefined;
  return { machine: parts[0], session: parts[1], ...(item ? { item } : {}) };
}

/** The author as this device names it: the user's own message is "Me" in this browser's language. */
export function shownAuthor(a: Attrs): string {
  if (a?.role === "user") return t("chat-forward.me");
  return a?.author || t("chat-forward.messages");
}

/** The card's first line: "Forwarded from Claude · Network tests". */
export function forwardHeading(a: Attrs): string {
  const who = shownAuthor(a);
  return a?.chat ? t("chat-forward.heading_chat", { who, chat: a.chat }) : t("chat-forward.heading", { who });
}

/** The card's second line: the computer and when ("MacBook Pro · 10:24"); "" when it knows neither. */
export function forwardMeta(a: Attrs): string {
  return [a?.machine, clock(a?.time)].filter(Boolean).join(" · ");
}

/** A forward's words in its card: its own lines without their Markdown marks, blank ones dropped. */
export function forwardSummary(text: string): string {
  return plainMarkdownLines(text, 1200) || t("chat-forward.no_content");
}
