// Which cards of a Persona chat go with a rewind, and which come back. The hub takes the cards of the turns it cut out of
// its feed for good (docs/protocol/protocol.md "Clear floor and branch rewind for the feed"); this is what the page does
// until it has read that. A card whose row is only not loaded is held, not taken (U7-ANCHOR-RESOLUTION).
import type { FeedItem } from "./feed";
import type { Item } from "./types";

/** What the chat shows of a conversation: its rows in order, the token of the history they are from, and whether older
 *  ones are left to load. */
interface Shown {
  history: string;
  items: readonly Item[];
  hasMore?: boolean;
}

/** A card that went with a row. */
export interface TakenCard {
  card: FeedItem;
  row: string;
}

/** Whether a row begins a turn: a message of the user's. */
const asks = (item: Item) => item.role === "user" && item.kind !== "tool_result";

/** Whether two rows are the same message of the user's: sent under one id, or the same words within a minute. */
const sameMessage = (a: Item, b: Item) => (a.client_msg_id && b.client_msg_id ? a.client_msg_id === b.client_msg_id
  : (a.text ?? "") === (b.text ?? "") && Math.abs(Date.parse(a.ts ?? "") - Date.parse(b.ts ?? "")) <= 60_000);

/** The rows that a change took back. A rewind cuts the end: rows gone from before one that stayed only made way for the
 *  newest page or were folded, and they come back as the reader goes up. When no row stayed, only those count that the
 *  rows shown now reach back to. Under another history one line less or more before them gives every row a new number and
 *  id (docs/web/web.md), so there a row is known by its time. Nor is a turn cut that is still there in other rows: what an
 *  Agent wrote live gets other ids, numbers and times once it is recorded, after every turn. */
export function rowsTakenBack(before: Shown, now: Shown): Set<string> {
  const rewritten = before.history !== "" && now.history !== "" && before.history !== now.history;
  const name = (item: Item) => (rewritten && item.ts ? `${item.ts} ${item.role} ${item.kind}` : item.id);
  const place = (item: Item) => (rewritten ? Date.parse(item.ts ?? "") : item.seq);
  const here = new Set(now.items.map(name));
  const kept = before.items.findLastIndex((item) => here.has(name(item)));
  const from = kept < 0 && now.hasMore && now.items.length ? place(now.items[0]) : undefined;
  const folds = now.items.flatMap((item) => (item.fold ? [[place(item), rewritten ? Date.parse(item.fold.until ?? "") : item.fold.through_seq]] : []));
  const taken = before.items.slice(kept + 1).filter((item) =>
    (from === undefined || place(item) >= from) && !folds.some(([start, end]) => start <= place(item) && place(item) <= end));
  if (!taken.length) return new Set();
  const had = new Set(before.items.map(name));
  const came = now.items.slice(now.items.findLastIndex((item) => had.has(name(item))) + 1);
  const asked = came.filter(asks);
  let there = came.length > 0 && !asks(came[0]); // other steps in the turn that stayed
  return new Set(taken.filter((item) => {
    if (asks(item)) {
      const same = asked.findIndex((one) => sameMessage(one, item));
      there = same >= 0;
      asked.splice(0, same + 1);
    }
    return !there;
  }).map((item) => item.id));
}

/** The cards that go with these rows: those after one of them, or of a turn that one of them began. */
export function cardsTaken(cards: readonly FeedItem[], rows: ReadonlySet<string>, now: readonly Item[]): TakenCard[] {
  const here = new Set(now.map((item) => item.id));
  return cards.flatMap((card) => {
    if (!card.after_item_id || here.has(card.after_item_id)) return [];
    const row = [card.after_item_id, card.turn_id].find((id) => id && rows.has(id));
    return row ? [{ card, row }] : [];
  });
}

/** Of the cards that went, those whose row is shown again: it was no rewind after all, or one that was undone. */
export function cardsBack(taken: readonly TakenCard[], now: readonly Item[]): TakenCard[] {
  if (!taken.length) return [];
  const here = new Set(now.map((item) => item.id));
  return taken.filter(({ row }) => here.has(row));
}
