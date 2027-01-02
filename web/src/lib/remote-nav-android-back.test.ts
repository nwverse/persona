// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { openOverlay, overlayDepth } from "./back-close";
import { backEntries, onAndroid } from "./remote-nav-android-back";

const settled = () => new Promise((done) => setTimeout(done, 40));
const goBack = async () => {
  history.back();
  await settled();
};

let clean: (() => void)[] = [];
beforeEach(() => history.replaceState(null, "", "/page"));
afterEach(async () => {
  clean.forEach((f) => f());
  clean = [];
  await settled();
  expect(overlayDepth()).toBe(0);
});

it("is for Android browsers only", () => {
  expect(onAndroid({ userAgent: "Mozilla/5.0 (Linux; Android 15; Pixel 9) Chrome/143.0 Mobile Safari/537.36" })).toBe(true);
  for (const userAgent of ["Mozilla/5.0 (X11; Linux x86_64) Chrome/143.0", "Mozilla/5.0 (iPhone; CPU iPhone OS 19_0 like Mac OS X)", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"]) expect(onAndroid({ userAgent })).toBe(false);
});

it("holds one entry for each thing to undo, and a Back undoes one", async () => {
  const back = vi.fn();
  const entries = backEntries(back);
  clean.push(() => entries.sync([]));
  entries.sync([0]);
  expect(overlayDepth()).toBe(0);
  entries.sync([3]);
  expect(overlayDepth()).toBe(3);
  await goBack();
  expect(back).toHaveBeenCalledTimes(1);
  entries.sync([2]); // what is left: nothing is added after a Back
  expect(overlayDepth()).toBe(2);
  entries.sync([1]);
  await settled();
  expect(overlayDepth()).toBe(1);
  expect(back).toHaveBeenCalledTimes(1); // taking an entry away is not a Back
});

it("gives a layer one entry, unless the layer has its own", async () => {
  const back = vi.fn();
  const entries = backEntries(back);
  clean.push(() => entries.sync([]));
  entries.sync([1]);
  entries.sync([0, 0]);
  expect(overlayDepth()).toBe(2);
  entries.sync([1]);
  await settled();
  expect(overlayDepth()).toBe(1);

  const closed = vi.fn();
  entries.sync([1]);
  clean.push(openOverlay(closed));
  entries.sync([0, 0]);
  expect(overlayDepth()).toBe(2); // the page's one and the overlay's own
  entries.sync([0, 1]); // typing in it
  expect(overlayDepth()).toBe(3);
  await goBack();
  expect([back.mock.calls.length, closed.mock.calls.length]).toEqual([1, 0]);
  await goBack();
  expect([back.mock.calls.length, closed.mock.calls.length]).toEqual([1, 1]);
});

it("one jump over several entries undoes one thing", async () => {
  const back = vi.fn();
  const entries = backEntries(back);
  clean.push(() => entries.sync([]));
  entries.sync([3]);
  history.go(-3);
  await settled();
  expect(back).toHaveBeenCalledTimes(1);
});
