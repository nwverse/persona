// The page's whole stylesheet, in place of the first screen's part of it (src/first-screen-css.ts). It is asked for with
// the rest of the words (src/i18n/index.ts). The whole file goes right after the part it replaces: its rules keep their
// order among themselves and before the stylesheets that lazily loaded pages add.
//
// It can fail to come: the network goes, a deploy took the file away, nothing answers. The part has every rule of what
// the main conversation draws by itself, so that stays usable: the file is asked for again in the background, and only a
// page of its own (lib/lazy-page.ts `page`), which needs the other rules, says that it did not load.
import { StylesMissingError } from "./chunk-recovery";
import { restCatalogAskedByInput } from "./first-screen-gate";

/** A request without an answer for this long has failed. The next ones get twice and three times as long: a line too slow
 *  for the first would otherwise never finish one. */
const ANSWER_MS = 20_000;
/** The waits between requests; the last one repeats. */
const AGAIN_MS = [1_000, 4_000, 15_000, 30_000];
/** How long a piece of a drawn page, or an overlay, waits for the whole file, its words being in, before it goes on with
 *  the part. */
const PIECE_MS = 3_000;
/** On window, when the file failed again: a deploy may have taken it away (lib/new-version.ts looks). */
export const STYLES_MISSING = "persona:styles-missing";

interface Sheet {
  /** Resolves once the whole file applies. Never rejects. */
  arrived: Promise<void>;
  /** Asks now, unless a request is out. */
  ask: () => void;
  /** Called at each failure. */
  failures: Set<() => void>;
}

let sheet: Sheet | null | undefined; // null: the page has the whole file

function missing(): Sheet | null {
  if (sheet !== undefined) return sheet;
  const part = typeof document === "undefined" ? null : document.querySelector<HTMLLinkElement>("link[data-whole-href]");
  // the dev server and other addresses link the whole file themselves
  return (sheet = part && follow(part));
}

function follow(part: HTMLLinkElement): Sheet {
  const failures = new Set<() => void>();
  const events = new AbortController();
  let out: HTMLLinkElement | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let failed = 0;
  let unanswered = 0;
  let done!: () => void;
  const arrived = new Promise<void>((resolve) => { done = resolve; });
  const ask = () => {
    if (out) return;
    clearTimeout(timer);
    const link = (out = document.createElement("link"));
    link.rel = "stylesheet";
    link.crossOrigin = "";
    // Nothing drawn yet needs it, so what is still on its way goes first, unless a press asked for it: the page that opens
    // then waits for it.
    if (!failed && !restCatalogAskedByInput()) link.fetchPriority = "low";
    // A new address after a request that nothing answered: with the same one the browser waits on for that request.
    link.href = part.dataset.wholeHref! + (unanswered ? `?${unanswered}` : "");
    const fail = () => {
      if (out !== link) return; // given up on already
      clearTimeout(timer);
      link.remove();
      out = undefined;
      timer = setTimeout(again, AGAIN_MS[Math.min(failed, AGAIN_MS.length - 1)]);
      if (++failed > 1) dispatchEvent(new Event(STYLES_MISSING));
      [...failures].forEach((l) => l());
    };
    link.onload = () => {
      if (out !== link) return; // it came at the very end of its time, and is no longer in the page
      clearTimeout(timer);
      events.abort();
      part.remove();
      sheet = null;
      done();
    };
    link.onerror = fail;
    timer = setTimeout(() => {
      unanswered++;
      fail();
    }, ANSWER_MS * Math.min(failed + 1, 3));
    part.after(link);
  };
  // Nobody looks at a hidden page: it asks when it is shown.
  const again = () => {
    if (failed && document.visibilityState !== "hidden") ask();
  };
  addEventListener("online", again, { signal: events.signal });
  document.addEventListener("visibilitychange", again, { signal: events.signal });
  ask();
  return { arrived, ask, failures };
}

/** Asks for the whole file. Resolves once it applies, however long that takes; undefined when it does. Never rejects. */
export function wholeStyles(): Promise<void> | undefined {
  return missing()?.arrived;
}

/** As wholeStyles, for what can be drawn with the part: resolves without the file after PIECE_MS. */
export function pieceStyles(): Promise<void> | undefined {
  const whole = wholeStyles();
  return whole && Promise.race([whole, new Promise<void>((resolve) => { setTimeout(resolve, PIECE_MS); })]);
}

let page: Promise<void> | undefined;

/** For a page that needs the whole file: resolves once it applies. Asks at once, and rejects when that and another try
 *  failed, or nothing answered in ANSWER_MS. The next call tries again. Undefined when the file applies. */
export function pageStyles(): Promise<void> | undefined {
  const s = missing();
  if (!s || page) return page;
  return (page = new Promise<void>((resolve, reject) => {
    let failed = false;
    const end = (settle: () => void) => () => {
      clearTimeout(timer);
      s.failures.delete(onFailure);
      page = undefined;
      settle();
    };
    const giveUp = end(() => reject(new StylesMissingError()));
    const onFailure = () => {
      if (failed) return giveUp();
      failed = true;
      setTimeout(s.ask, AGAIN_MS[0]); // the background may be at its longest wait
    };
    const timer = setTimeout(giveUp, ANSWER_MS);
    s.failures.add(onFailure);
    void s.arrived.then(end(resolve));
    s.ask();
  }));
}
