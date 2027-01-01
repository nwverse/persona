// The system Back of Android. Browsers there send the page no key for it: they go back in the history. So while the
// remote is in use, each thing Back would undo holds one history entry, on the same stack as the phone overlays
// (lib/back-close.ts); a Back takes one entry off and undoes one thing, and with none left it leaves the page as always.
//
// The entries are added as the user goes in, not one again after each Back: Chrome passes over an entry that was added
// without a press in between, and Back would then leave the page with things still open.
import { openOverlay, overlayDepth } from "../lib/back-close";

export const onAndroid = (nav: Pick<Navigator, "userAgent"> = navigator): boolean => /\bAndroid\b/.test(nav.userAgent);

interface Entry {
  release: () => void;
}

export interface BackEntries {
  /** `steps`: how many things Back undoes on the page and in each layer over it, bottom to top. Only the top level is
   *  brought up or down to its number; what lies under it waits as it was. */
  sync: (steps: readonly number[]) => void;
}

/** `onBack` runs once for a Back that took one of these entries off. */
export function backEntries(onBack: () => void): BackEntries {
  /** `others`: the overlays' own entries there were when the level was last on top. */
  const levels: { entries: Entry[]; others: number }[] = [];
  let told = false;
  const mine = () => levels.reduce((n, l) => n + l.entries.length, 0);
  /** Entries on the stack that an overlay of the app opened for itself. */
  const others = () => Math.max(0, overlayDepth() - mine());

  const add = (to: Entry[]) => {
    const entry: Entry = { release: () => {} };
    to.push(entry);
    entry.release = openOverlay((navigating) => {
      const at = to.indexOf(entry);
      if (at < 0) return;
      to.splice(at, 1);
      if (navigating || told) return; // a link took the page elsewhere; or one jump went over several entries
      told = true;
      queueMicrotask(() => {
        told = false;
        onBack();
      });
    });
  };
  const drop = (from: Entry[], keep: number) => {
    for (const entry of from.splice(keep).reverse()) entry.release();
  };

  return {
    sync(steps) {
      while (levels.length > steps.length) drop(levels.pop()!.entries, 0);
      while (levels.length < steps.length) levels.push({ entries: [], others: 0 });
      const top = levels[levels.length - 1];
      if (!top) return;
      // A layer that made an entry of its own (every overlay of a narrow screen does) needs none from here to close.
      const below = levels[levels.length - 2];
      top.others = others();
      const own = below && top.others <= below.others ? 1 : 0;
      const want = steps[steps.length - 1]! + own;
      if (top.entries.length > want) drop(top.entries, want);
      while (top.entries.length < want) add(top.entries);
    },
  };
}
