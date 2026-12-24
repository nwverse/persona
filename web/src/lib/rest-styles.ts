// The page's whole stylesheet, in place of the first screen's part of it (src/first-screen-css.ts). It is asked for with
// the rest of the words (src/i18n/index.ts). The whole file goes right after the part it replaces: its rules keep their
// order among themselves and before the stylesheets that lazily loaded pages add.
//
// It can fail to come: the network goes, a deploy took the file away, nothing answers. The part has every rule of what
// the main conversation draws by itself, so that stays usable: the file is asked for again in the background, and only a
// page of its own (lib/lazy-page.ts `page`), which needs the other rules, says that it did not load.
import { StylesMissingError } from "./chunk-recovery";
import { restCatalogAskedByInput } from "./first-screen-gate";

/** A request that brought nothing for this long has failed. One that still brings something goes on. */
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
  let out = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let failed = 0;
  let done!: () => void;
  const arrived = new Promise<void>((resolve) => { done = resolve; });
  const ask = () => {
    if (out) return;
    out = true;
    const request = new AbortController();
    const heard = (more = 0) => {
      clearTimeout(timer);
      timer = setTimeout(() => request.abort(), ANSWER_MS + more);
    };
    heard();
    // Nothing drawn yet needs it, so what is still on its way goes first, unless a press asked for it: the page that opens
    // then waits for it.
    Promise.race([
      bring(part, failed || restCatalogAskedByInput() ? "auto" : "low", request.signal, heard),
      new Promise((_, reject) => { request.signal.addEventListener("abort", reject); }),
    ]).then(() => {
      clearTimeout(timer);
      events.abort();
      sheet = null;
      done();
    }, () => {
      clearTimeout(timer);
      request.abort(); // an answer it did not read to the end
      out = false;
      timer = setTimeout(again, AGAIN_MS[Math.min(failed, AGAIN_MS.length - 1)]);
      if (++failed > 1) dispatchEvent(new Event(STYLES_MISSING));
      [...failures].forEach((l) => l());
    });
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

/** Downloads the whole file, then links it in place of `part`, from the browser's cache. A link alone cannot be given up
 *  on: its request goes on without it, holds a connection, and another link to the same address waits for it too. */
async function bring(part: HTMLLinkElement, priority: RequestPriority, signal: AbortSignal, heard: (more?: number) => void): Promise<void> {
  const href = part.dataset.wholeHref!;
  // One that the service worker keeps needs no download (sw.ts), and comes when the hub cannot be reached.
  if (!navigator.serviceWorker?.controller || !(await caches.match(href, { ignoreVary: true }).catch(() => undefined))) {
    const began = performance.now();
    const response = await fetch(href, { priority, signal });
    if (!response.ok) throw new Error(`${href}: ${response.status}`);
    const reader = response.body!.getReader();
    do heard(); while (!(await reader.read()).done);
    heard(performance.now() - began); // a browser that keeps no files downloads it again for the link
  }
  if (signal.aborted) return; // failed already
  await new Promise<void>((resolve, reject) => {
    const link = document.createElement("link");
    const fail = () => {
      link.remove();
      reject(new Error(`${href} did not load`));
    };
    link.rel = "stylesheet";
    link.crossOrigin = "";
    link.href = href;
    link.onload = () => {
      if (signal.aborted) return; // it came at the very end of its time, and is no longer in the page
      part.remove();
      resolve();
    };
    link.onerror = fail;
    signal.addEventListener("abort", fail);
    part.after(link);
  });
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
