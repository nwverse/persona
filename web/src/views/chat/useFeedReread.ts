import { useEffect, useMemo, useRef, useState } from "react";
import { oweWholeRead, rereadFeed, type FeedItem } from "../../lib/feed";
import type { Transcript } from "./useTranscript";

type Items = Transcript["items"];
interface Seen {
  sid: string | undefined;
  history?: string;
  items: Items;
  /** The rows that went, until the hub has answered. */
  went: ReadonlySet<string>;
  /** Goes up with every rewrite. */
  rewrites: number;
  /** The last rewrite came with another history token, as every rewind does. */
  renamed: boolean;
}
const NONE: ReadonlySet<string> = new Set();
const rowsOf = (items: Items) => new Set(items.map((item) => item.id));
/** The same rows, whether or not it is the same list. */
const sameRows = (a: Items, b: Items) => a === b || a.length === b.length && a.every((item, i) => item.id === b[i]!.id);

/** Rewritten is a transcript that lost rows and has another history token, or lost its last one. */
function follow(was: Seen, sid: string | undefined, items: Items, history: string | undefined): Seen {
  if (was.sid !== sid) return { sid, history, items, went: NONE, rewrites: was.rewrites, renamed: false };
  const next = { ...was, history: history || was.history, items }, rows = rowsOf(items), last = was.items.at(-1);
  const lost = was.items.filter((item) => !rows.has(item.id)).map((item) => item.id);
  const renamed = Boolean(was.history && history && was.history !== history);
  if (!lost.length || !renamed && !(last && items.length && !rows.has(last.id))) return next;
  return { ...next, went: new Set([...was.went, ...lost].filter((id) => !rows.has(id))), rewrites: was.rewrites + 1, renamed };
}

/** When the feed is read after a rewrite, ms after the one before; and how long a card may be held for the answers. */
const READS = [0, 2_000, 8_000];
const HOLD_MOST = 12_000;

/** Which cards are left once rows of a chat went is the hub's to say: a rewind takes the cards of its turns, a newer page or
 *  a turn recorded anew takes none. So the newest cards are read whole again when the transcript was rewritten. The hub
 *  settles a rewind only after the rows changed: with another history token the feed is read once more, and again while a
 *  card is left that names one of the rows that went. Returns whether such a card waits for the answer; until then it is
 *  held. `sid`: a chat with a feed. */
export function useFeedReread(sid: string | undefined, main: boolean, { items, history }: Pick<Transcript, "items" | "history">, feed: readonly FeedItem[]): boolean {
  const [kept, setSeen] = useState<Seen>({ sid, history, items, went: NONE, rewrites: 0, renamed: false });
  let seen = kept;
  if (kept.sid !== sid || sid && (history && kept.history !== history || !sameRows(kept.items, items))) {
    // in this render already: a card is not drawn without its row for a moment
    seen = follow(kept, sid, items, history);
    setSeen(seen);
  }
  const { went, rewrites, renamed } = seen;
  const waiting = useMemo(() => {
    if (!went.size) return false;
    const rows = rowsOf(items), from = Date.parse(items[0]?.ts ?? ""); // a card of a turn that is not loaded waits for its page
    return feed.some(({ after_item_id: row, at }) => row && went.has(row) && !rows.has(row) && !(Date.parse(at) < from));
  }, [went, items, feed]);
  const now = useRef(waiting);
  now.current = waiting;
  const read = useRef(rewrites);
  useEffect(() => {
    if (!sid || read.current === rewrites && !waiting) return;
    // how many reads there have to be whatever they bring: with a rewind, one after the hub settled
    let due = read.current === rewrites ? 0 : renamed ? 2 : 1;
    read.current = rewrites;
    let gone = false, timer = 0;
    const ask = ([wait, ...rest]: number[]) => {
      timer = window.setTimeout(async () => {
        await rereadFeed(sid, main);
        if (gone) return;
        due--;
        if (rest.length && (now.current || due > 0)) ask(rest);
        else if (now.current) setSeen((was) => ({ ...was, went: NONE })); // the hub has them still: they stay
      }, wait);
    };
    ask(READS);
    return () => {
      gone = true;
      clearTimeout(timer);
      if (due > 0) oweWholeRead(sid); // whoever reads this chat next
    };
  }, [sid, main, rewrites, renamed, waiting]);
  useEffect(() => {
    if (!waiting) return;
    const limit = window.setTimeout(() => setSeen((was) => ({ ...was, went: NONE })), HOLD_MOST);
    return () => clearTimeout(limit);
  }, [waiting, rewrites]);
  return waiting;
}
