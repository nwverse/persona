import { useEffect, useMemo, useRef, useState } from "react";
import { rereadFeed, type FeedItem } from "../../lib/feed";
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
}
const NONE: ReadonlySet<string> = new Set();
const rowsOf = (items: Items) => new Set(items.map((item) => item.id));
/** The same rows, whether or not it is the same list. */
const sameRows = (a: Items, b: Items) => a === b || a.length === b.length && a.every((item, i) => item.id === b[i]!.id);

/** Rewritten is a transcript with another history token, or one whose last row is not there any more. */
function follow(was: Seen, sid: string | undefined, items: Items, history: string | undefined): Seen {
  if (was.sid !== sid) return { sid, history, items, went: NONE, rewrites: was.rewrites };
  const next = { ...was, history: history || was.history, items }, rows = rowsOf(items), last = was.items.at(-1);
  if (!(was.history && history && was.history !== history) && !(last && items.length && !rows.has(last.id))) return next;
  return { ...next, went: new Set([...was.went, ...was.items.map((item) => item.id)].filter((id) => !rows.has(id))), rewrites: was.rewrites + 1 };
}

/** Which cards are left once rows of a chat went is the hub's to say: a rewind takes the cards of its turns, a newer page or
 *  a turn recorded anew takes none. So the feed is read again when the transcript was rewritten. The hub settles a rewind
 *  only after the rows changed: while a card is left that names one of the rows that went, the feed is read up to twice
 *  more, further apart. Returns whether such a card waits for the answer; until then it is held. `sid`: a chat with a feed. */
export function useFeedReread(sid: string | undefined, main: boolean, { items, history }: Pick<Transcript, "items" | "history">, feed: readonly FeedItem[]): boolean {
  const [kept, setSeen] = useState<Seen>({ sid, history, items, went: NONE, rewrites: 0 });
  let seen = kept;
  if (kept.sid !== sid || history && kept.history !== history || !sameRows(kept.items, items)) {
    // in this render already: a card is not drawn without its row for a moment
    seen = follow(kept, sid, items, history);
    setSeen(seen);
  }
  const { went, rewrites } = seen;
  const waiting = useMemo(() => {
    if (!went.size) return false;
    const rows = rowsOf(items), from = Date.parse(items[0]?.ts ?? ""); // a card of a turn that is not loaded waits for its page
    return feed.some(({ after_item_id: row, at }) => row && went.has(row) && !rows.has(row) && !(Date.parse(at) < from));
  }, [went, items, feed]);
  const now = useRef(waiting);
  now.current = waiting;
  const read = useRef(rewrites);
  useEffect(() => {
    if (read.current === rewrites && !waiting) return;
    read.current = rewrites;
    if (!sid) return;
    let gone = false, timer = 0;
    const ask = ([wait, ...rest]: number[]) => {
      timer = window.setTimeout(async () => {
        await rereadFeed(sid, main);
        if (gone) return;
        if (now.current && rest.length) ask(rest);
        else if (now.current) setSeen((was) => ({ ...was, went: NONE })); // the hub has them still: they stay
      }, wait);
    };
    ask([0, 2_000, 8_000]);
    return () => { gone = true; clearTimeout(timer); };
  }, [sid, main, rewrites, waiting]);
  return waiting;
}
