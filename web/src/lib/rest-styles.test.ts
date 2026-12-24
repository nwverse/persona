// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { StylesMissingError } from "./chunk-recovery";
import { PART, stylesServer } from "./rest-styles.test-fixture";

let server: ReturnType<typeof stylesServer>;
const links = () => [...document.head.querySelectorAll("link")].map((l) => l.getAttribute("href"));
const load = () => import("./rest-styles");
const later = (ms: number) => vi.advanceTimersByTimeAsync(ms);
const comes = async () => {
  server.out()!.answers().end();
  await later(0);
  server.applies();
  await later(0);
};
const fails = async () => {
  server.out()!.fails();
  await later(0);
};
const settled = (p: Promise<void> | undefined) => {
  const seen = { as: "waiting" as unknown };
  p?.then(() => { seen.as = "drawn"; }, (error: unknown) => { seen.as = String(error); });
  return seen;
};
const show = (state: DocumentVisibilityState) => {
  vi.spyOn(document, "visibilityState", "get").mockReturnValue(state);
  document.dispatchEvent(new Event("visibilitychange"));
};

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers();
  server = stylesServer();
  document.head.innerHTML = PART;
});
afterEach(async () => {
  vi.restoreAllMocks();
  // the module's listeners go with its part
  for (let n = 0; document.querySelector("[data-whole-href]") && n < 5; n++) await (server.out() ? comes() : later(30_000));
  expect(document.querySelector("[data-whole-href]")).toBeNull();
  document.head.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("the whole stylesheet", () => {
  it("is not asked for where the page links it itself", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./assets/all.css">';
    const { pageStyles, pieceStyles, wholeStyles } = await load();
    expect([wholeStyles(), pieceStyles(), pageStyles()]).toEqual([undefined, undefined, undefined]);
    expect(server.asked).toEqual([]);
  });

  it("takes the place of the first screen's part, before the stylesheets added since, once it is in", async () => {
    document.head.innerHTML = `${PART}<link rel="stylesheet" href="./page.css">`;
    const { pageStyles, wholeStyles } = await load();
    const ready = wholeStyles();
    expect(wholeStyles()).toBe(ready);
    expect(server.asked.map((r) => r.url)).toEqual(["./all.css"]);
    server.out()!.answers().end();
    await later(0);
    expect(links()).toEqual(["./part.css", "./all.css", "./page.css"]); // the part stays until the whole one applies
    server.applies();
    await ready;
    expect(links()).toEqual(["./all.css", "./page.css"]);
    expect([wholeStyles(), pageStyles()]).toEqual([undefined, undefined]);
    await later(600_000);
    expect(links()).toEqual(["./all.css", "./page.css"]);
    expect(server.asked).toHaveLength(1);
  });

  it("comes from the service worker's cache when it is there, without a download", async () => {
    const match = vi.fn(async () => new Response("a{}"));
    vi.stubGlobal("caches", { match });
    vi.stubGlobal("navigator", { serviceWorker: { controller: {} } });
    const ready = settled((await load()).wholeStyles());
    await later(0);
    expect(match).toHaveBeenCalledWith("./all.css", { ignoreVary: true });
    server.applies();
    await later(0);
    expect(ready.as).toBe("drawn");
    expect(server.asked).toEqual([]);
  });

  it("goes behind what is still on its way, but not once a press asked for it", async () => {
    void (await load()).wholeStyles();
    expect(server.out()!.priority).toBe("low");
    await comes();
    vi.resetModules();
    document.head.innerHTML = PART;
    void (await import("./first-screen-gate")).deferMainRestCatalog();
    window.dispatchEvent(new Event("pointerdown")); // a finger, too: a touch counts as an activation only when it lifts
    void (await load()).wholeStyles();
    expect(server.out()!.priority).toBe("auto");
  });
});

describe("a whole stylesheet that does not come", () => {
  it("is asked for again by itself, less and less often, and says so from the second failure on", async () => {
    const { STYLES_MISSING, wholeStyles } = await load();
    const told = vi.fn();
    addEventListener(STYLES_MISSING, told);
    const ready = settled(wholeStyles());
    for (const [n, wait] of [1_000, 4_000, 15_000, 30_000, 30_000].entries()) {
      if (n % 2) server.out()!.answers(404); // a deploy took it away
      else server.out()!.fails();
      await later(0);
      expect(told).toHaveBeenCalledTimes(n);
      expect(links()).toEqual(["./part.css"]);
      await later(wait - 1);
      expect(server.asked).toHaveLength(n + 1);
      await later(1);
      expect(server.asked).toHaveLength(n + 2);
      expect(server.out()!.priority).toBe("auto");
    }
    expect(ready.as).toBe("waiting");
    await comes();
    expect(ready.as).toBe("drawn");
    expect(links()).toEqual(["./all.css"]);
    removeEventListener(STYLES_MISSING, told);
  });

  it("ends a request that brought nothing for a while before it asks again", async () => {
    void (await load()).wholeStyles();
    const [first] = server.asked;
    await later(19_999);
    expect(first.dropped()).toBe(false);
    await later(1);
    expect(first.dropped()).toBe(true); // open ones would add up, and hold the connections the chat needs
    await later(1_000);
    expect(server.asked.map((r) => r.url)).toEqual(["./all.css", "./all.css"]);
  });

  it("goes on with a download that is only slow", async () => {
    const ready = settled((await load()).wholeStyles());
    const body = server.out()!.answers();
    for (let s = 0; s < 90; s += 15) {
      await later(15_000);
      body.more();
    }
    expect(server.asked).toHaveLength(1);
    body.end();
    await later(0);
    server.applies();
    await later(0);
    expect(ready.as).toBe("drawn");
  });

  it("leaves the part alone when it applies the moment it is given up on", async () => {
    void (await load()).wholeStyles();
    server.out()!.answers().end();
    await later(0);
    const { onload } = server.link()!;
    await later(20_000);
    expect(links()).toEqual(["./part.css"]);
    onload!.call(document.createElement("link"), new Event("load"));
    expect(links()).toEqual(["./part.css"]);
    await later(1_000);
    expect(server.asked).toHaveLength(2);
  });

  it("is downloaded when the service worker's cache does not have it, cannot be read or never answers", async () => {
    const match = vi.fn<() => Promise<undefined>>().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("no storage")).mockReturnValueOnce(new Promise(() => {}));
    vi.stubGlobal("caches", { match });
    vi.stubGlobal("navigator", { serviceWorker: { controller: {} } });
    void (await load()).wholeStyles();
    await later(0);
    await fails();
    await later(1_000);
    await fails();
    expect(server.asked).toHaveLength(2);
    await later(4_000);
    expect(match).toHaveBeenCalledTimes(3);
    await later(20_000);
    vi.stubGlobal("navigator", {});
    await later(15_000);
    expect(server.asked).toHaveLength(3);
  });

  it("keeps the part and asks again when the download is in but the link fails", async () => {
    void (await load()).wholeStyles();
    server.out()!.answers().end();
    await later(0);
    server.link()!.dispatchEvent(new Event("error"));
    await later(0);
    expect(links()).toEqual(["./part.css"]);
    await later(1_000);
    expect(server.asked).toHaveLength(2);
  });

  it("gives the link as long as the download took: some browsers keep no files, and get it again", async () => {
    void (await load()).wholeStyles();
    const body = server.out()!.answers();
    await later(15_000);
    body.more();
    await later(15_000);
    body.end();
    await later(49_999);
    expect(links()).toEqual(["./part.css", "./all.css"]);
    await later(1);
    expect(links()).toEqual(["./part.css"]);
  });

  it("is asked for when the network is back or the page is shown again, and not while hidden", async () => {
    void (await load()).wholeStyles();
    await fails();
    dispatchEvent(new Event("online"));
    expect(server.asked).toHaveLength(2);
    await fails();
    show("hidden");
    await later(120_000);
    expect(server.asked).toHaveLength(2);
    show("visible");
    expect(server.asked).toHaveLength(3);
  });
});

describe("what waits for the whole stylesheet", () => {
  it("a piece of a drawn page goes on with the part after a moment", async () => {
    const piece = settled((await load()).pieceStyles());
    await later(2_999);
    expect(piece.as).toBe("waiting");
    await later(1);
    expect(piece.as).toBe("drawn");
  });

  it("a page asks at once and fails when another try fails too; opened again, it tries again", async () => {
    const { pageStyles, wholeStyles } = await load();
    void wholeStyles();
    for (const wait of [1_000, 4_000, 15_000]) {
      await fails();
      await later(wait);
    }
    await fails(); // half a minute until the next
    const page = settled(pageStyles());
    expect(server.asked).toHaveLength(5);
    await fails();
    await later(1_000);
    expect(page.as).toBe("waiting");
    await fails();
    expect(page.as).toBe(String(new StylesMissingError()));
    const again = settled(pageStyles());
    expect(server.asked).toHaveLength(7);
    await comes();
    expect(again.as).toBe("drawn");
  });

  it("a page fails when nothing answers", async () => {
    const page = settled((await load()).pageStyles());
    await later(19_999);
    expect(page.as).toBe("waiting");
    await later(1);
    expect(page.as).toBe(String(new StylesMissingError()));
  });
});
