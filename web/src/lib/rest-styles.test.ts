// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { StylesMissingError } from "./chunk-recovery";

const PART = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
const links = () => [...document.head.querySelectorAll("link")].map((l) => l.getAttribute("href"));
const whole = () => document.head.querySelector<HTMLLinkElement>('link[href^="./all.css"]');
const load = () => import("./rest-styles");
const comes = () => whole()!.onload!(new Event("load"));
const fails = () => void whole()!.dispatchEvent(new Event("error"));
const later = (ms: number) => vi.advanceTimersByTimeAsync(ms);
const settled = (p: Promise<void> | undefined) => {
  const seen = { as: "waiting" as unknown };
  p?.then(() => { seen.as = "drawn"; }, (error: unknown) => { seen.as = error; });
  return seen;
};
const show = (state: DocumentVisibilityState) => {
  vi.spyOn(document, "visibilityState", "get").mockReturnValue(state);
  document.dispatchEvent(new Event("visibilitychange"));
};

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers();
});
afterEach(() => {
  if (whole()) comes(); // the module's listeners go with its part
  document.head.innerHTML = "";
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("the whole stylesheet", () => {
  it("is not asked for where the page links it itself", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./assets/all.css">';
    const { pageStyles, pieceStyles, wholeStyles } = await load();
    expect([wholeStyles(), pieceStyles(), pageStyles()]).toEqual([undefined, undefined, undefined]);
    expect(links()).toEqual(["./assets/all.css"]);
  });

  it("takes the place of the first screen's part, before the stylesheets added since, once it is in", async () => {
    document.head.innerHTML = `${PART}<link rel="stylesheet" href="./page.css">`;
    const { pageStyles, wholeStyles } = await load();
    const ready = wholeStyles();
    expect(wholeStyles()).toBe(ready);
    expect(links()).toEqual(["./part.css", "./all.css", "./page.css"]); // the part stays until the whole one applies
    comes();
    await ready;
    expect(links()).toEqual(["./all.css", "./page.css"]);
    expect([wholeStyles(), pageStyles()]).toEqual([undefined, undefined]);
  });

  it("goes behind what is still on its way, but not once a press asked for it", async () => {
    document.head.innerHTML = PART;
    void (await load()).wholeStyles();
    expect(whole()!.fetchPriority).toBe("low");
    comes();
    vi.resetModules();
    document.head.innerHTML = PART;
    void (await import("./first-screen-gate")).deferMainRestCatalog();
    window.dispatchEvent(new Event("pointerdown")); // a finger, too: a touch counts as an activation only when it lifts
    void (await load()).wholeStyles();
    expect(whole()!.fetchPriority).not.toBe("low");
  });
});

describe("a whole stylesheet that does not come", () => {
  it("is asked for again by itself, less and less often, and says so from the second failure on", async () => {
    document.head.innerHTML = PART;
    const { STYLES_MISSING, wholeStyles } = await load();
    const told = vi.fn();
    addEventListener(STYLES_MISSING, told);
    const ready = settled(wholeStyles());
    for (const [n, wait] of [1_000, 4_000, 15_000, 30_000, 30_000].entries()) {
      fails();
      expect(told).toHaveBeenCalledTimes(n);
      expect(links()).toEqual(["./part.css"]);
      await later(wait - 1);
      expect(whole()).toBeNull();
      await later(1);
      expect(whole()).not.toBeNull();
      expect(whole()!.fetchPriority).not.toBe("low");
    }
    expect(ready.as).toBe("waiting");
    comes();
    await later(0);
    expect(ready.as).toBe("drawn");
    expect(links()).toEqual(["./all.css"]);
    removeEventListener(STYLES_MISSING, told);
  });

  it("is given up on when nothing answers, each time later, and an answer after that changes nothing", async () => {
    document.head.innerHTML = PART;
    void (await load()).wholeStyles();
    const first = whole()!;
    await later(19_999);
    expect(whole()).toBe(first);
    await later(1);
    expect(whole()).toBeNull();
    await later(1_000);
    const second = whole()!;
    expect(second.getAttribute("href")).toBe("./all.css?1"); // the browser would join the same address to the first request
    const { onload } = first;
    first.dispatchEvent(new Event("error"));
    onload!.call(first, new Event("load")); // it came in the moment it was given up on: the part has to stay
    expect(links()).toEqual(["./part.css", "./all.css?1"]);
    expect(whole()).toBe(second);
    await later(39_999);
    expect(whole()).toBe(second);
    await later(1);
    expect(whole()).toBeNull();
  });

  it("is asked for when the network is back or the page is shown again, and not while hidden", async () => {
    document.head.innerHTML = PART;
    void (await load()).wholeStyles();
    fails();
    dispatchEvent(new Event("online"));
    expect(whole()).not.toBeNull();
    fails();
    show("hidden");
    await later(120_000);
    expect(whole()).toBeNull();
    show("visible");
    expect(whole()).not.toBeNull();
  });
});

describe("what waits for the whole stylesheet", () => {
  it("a piece of a drawn page goes on with the part after a moment", async () => {
    document.head.innerHTML = PART;
    const piece = settled((await load()).pieceStyles());
    await later(2_999);
    expect(piece.as).toBe("waiting");
    await later(1);
    expect(piece.as).toBe("drawn");
  });

  it("a page asks at once and fails when another try fails too; opened again, it tries again", async () => {
    document.head.innerHTML = PART;
    const { pageStyles, wholeStyles } = await load();
    void wholeStyles();
    for (const wait of [1_000, 4_000, 15_000]) {
      fails();
      await later(wait);
    }
    fails(); // half a minute until the next
    const page = settled(pageStyles());
    expect(whole()).not.toBeNull();
    fails();
    await later(1_000);
    expect(page.as).toBe("waiting");
    fails();
    await later(0);
    expect(String(page.as)).toBe(String(new StylesMissingError()));
    const again = settled(pageStyles());
    expect(whole()).not.toBeNull();
    comes();
    await later(0);
    expect(again.as).toBe("drawn");
  });

  it("a page fails when nothing answers", async () => {
    document.head.innerHTML = PART;
    const { pageStyles } = await load();
    const page = settled(pageStyles());
    await later(19_999);
    expect(page.as).toBe("waiting");
    await later(1);
    expect(String(page.as)).toBe(String(new StylesMissingError()));
  });
});
