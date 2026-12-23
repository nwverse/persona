// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { isChunkError } from "./chunk-recovery";

const links = () => [...document.head.querySelectorAll("link")].map((l) => l.getAttribute("href"));
const load = async () => (await import("./rest-styles")).restStyles;

beforeEach(() => vi.resetModules());
afterEach(() => { document.head.innerHTML = ""; });

describe("the whole stylesheet", () => {
  it("is not asked for where the page links it itself", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./assets/all.css">';
    expect((await load())()).toBeUndefined();
  });

  it("takes the place of the first screen's part, before the stylesheets added since, once it is in", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css"><link rel="stylesheet" href="./page.css">';
    const restStyles = await load();
    const ready = restStyles();
    expect(restStyles()).toBe(ready);
    expect(links()).toEqual(["./part.css", "./all.css", "./page.css"]); // the part stays until the whole one applies
    document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.onload!(new Event("load"));
    await ready;
    expect(links()).toEqual(["./all.css", "./page.css"]);
  });

  it("keeps the first screen's part when the whole one fails, and asks again next time", async () => {
    document.head.innerHTML = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
    const restStyles = await load();
    const first = restStyles()!;
    document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.onerror!(new Event("error"));
    const failure = await first.then(() => undefined, (error: unknown) => error);
    expect(isChunkError(failure)).toBe(true); // the page reloads once by itself, as for a script that is gone
    expect(links()).toEqual(["./part.css"]);
    expect(restStyles()).not.toBe(first);
    expect(links()).toEqual(["./part.css", "./all.css"]);
  });

  it("goes behind what is still on its way, but not once a press asked for it", async () => {
    const part = '<link rel="stylesheet" href="./part.css" data-whole-href="./all.css">';
    const priority = () => document.head.querySelector<HTMLLinkElement>('link[href="./all.css"]')!.fetchPriority;
    document.head.innerHTML = part;
    (await load())();
    expect(priority()).toBe("low");
    vi.resetModules();
    document.head.innerHTML = part;
    void (await import("./first-screen-gate")).deferMainRestCatalog();
    window.dispatchEvent(new Event("pointerdown")); // a finger, too: a touch counts as an activation only when it lifts
    (await load())();
    expect(priority()).not.toBe("low");
  });
});
