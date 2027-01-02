// Minimal first-screen forward state: opening the picker (ForwardHost listens) and the one-shot jump target when a
// forwarded card opens its original chat. Card formatting helpers stay in lib/forward.ts off the first screen.
import type { MessagePick } from "./message-pick";
import type { Item, Session } from "./types";

export const FORWARD_KIND = "forward";

/** Whose message it was: the user's own, Persona's, an Agent's, or another source's (a relay, another session's Claude). */
export type ForwardRole = "user" | "persona" | "agent" | "other";

/** Where the forwarded message is and who wrote it, as the chat it was picked in knows them. */
export interface ForwardSource {
  mid: string;
  sid: string;
  item: string;
  role: ForwardRole;
  /** Who wrote it, by name ("Persona", the Agent's "Claude"); the user's own is "Me" in the sender's language. */
  author: string;
  /** The chat's title. */
  chat: string;
  /** The Agent's project ("weather › tests"); none for Persona's chats. */
  project?: string;
  /** The computer's name (not its id); none for Persona's chats. */
  machine?: string;
  /** When the original was written (the item's ISO time). */
  time?: string;
}

/** A picked message on its way to the picker (ForwardDialog): where it is and who wrote it, its text as the chat holds
 *  it, whether the chat holds it cut (the whole is read when it goes), and the pictures of your own message. */
export interface ForwardDraft {
  source: ForwardSource;
  raw: string;
  /** The item the hub cut for the page (Item.full_size): `GET …/items/{id}/full` reads the whole when it goes. */
  cut?: string;
  /** Pictures sent with it (your own message's): image items of the transcript, and photos saved on its computer. */
  images?: Item[];
  photos?: string[];
  /** The chat's working folder, for photo paths relative to it. */
  cwd?: string;
}

/** The message whose Forward was picked, as its actions know it (views/shell/chat/MessageActions.tsx). */
export interface ForwardPick {
  itemId: string;
  /** Its words as the bubble shows them: what goes when the transcript no longer has the item. */
  text: string;
  isUser: boolean;
  ts?: string;
  /** Who wrote it when not the chat's Agent or Persona (a relayed message's source, another session's Claude). */
  from?: string;
  images?: Item[];
  photos?: string[];
}

/** The chat a message is forwarded from, as ChatView knows it when Forward is picked. */
export interface ForwardChat {
  mid: string;
  sid: string;
  /** A Persona conversation, not an Agent's. */
  assistant: boolean;
  title: string;
  items: readonly Item[];
  session?: Session;
  /** The computer's name. */
  machine?: string;
}

/** What Forward to opens with: the messages, in the chat's order (one from a message's Forward, or up to 30 picked
 *  with Select messages…). `select`: the chat can pick more (#3838), so Forward to offers Select messages…, which closes
 *  it, makes the picks with `first` picked (lib/message-pick.ts, a chunk that comes with Forward to) and hands them to
 *  `start`; `sent`: called once they went to a target. */
export interface ForwardBatch {
  drafts?: ForwardDraft[];
  /** Or the picks and their chat: Forward to's chunk makes the drafts (lib/forward-draft.ts, kept off the first screen). */
  from?: { chat: ForwardChat; picks: ForwardPick[] };
  select?: { first: ForwardPick; start: (pick: MessagePick) => void };
  /** The message menu's Select messages (#9469): start picking at once, without the picker. */
  now?: boolean;
  sent?: () => void;
}

const openers = new Set<(b: ForwardBatch) => void>();

/** Opens the picker for `batch` (the app shell's ForwardHost listens). */
export function openForward(batch: ForwardBatch) {
  openers.forEach((l) => l(batch));
}

export function onOpenForward(l: (b: ForwardBatch) => void): () => void {
  openers.add(l);
  return () => void openers.delete(l);
}

/** The chat a forward's card opened, and the message to bring into view once its transcript has it. */
let jump: { mid: string; sid: string; item: string } | null = null;

export function jumpWhenOpen(mid: string, sid: string, item: string) {
  jump = { mid, sid, item };
}

/** The item to go to in the chat `mid/sid` just opened, taken once; none when no card opened it. */
export function takeJump(mid: string, sid: string): string | undefined {
  if (!jump || jump.mid !== mid || jump.sid !== sid) return undefined;
  const item = jump.item;
  jump = null;
  return item;
}

export function peekJump(mid: string, sid: string): string | undefined {
  return jump && jump.mid === mid && jump.sid === sid ? jump.item : undefined;
}
