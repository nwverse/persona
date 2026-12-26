import { describe, expect, it } from "vitest";
import { loadedWith, preloadLists, type BundleFiles } from "./preload-lists";

const files: BundleFiles = {
  "assets/app.js": { type: "chunk", imports: ["assets/shared.js", "assets/entry.js"] },
  "assets/shared.js": { type: "chunk", imports: ["assets/runtime.js"] },
  // The bundler can write chunks that import each other.
  "assets/runtime.js": { type: "chunk", imports: ["assets/shared.js"] },
  "assets/entry.js": { type: "chunk", imports: [] },
  "assets/page.js": { type: "chunk", imports: ["assets/shared.js", "assets/parts.js"] },
  "assets/parts.js": { type: "chunk", imports: ["assets/runtime.js"] },
  "assets/app.css": { type: "asset" },
};
const lists = () => {
  const { plugin, modulePreload } = preloadLists();
  (plugin.generateBundle.handler as (options: unknown, bundle: unknown) => void)({}, files);
  return modulePreload.resolveDependencies;
};
const pageDeps = ["assets/page.js", "assets/shared.js", "assets/runtime.js", "assets/parts.js"];

describe("preload lists", () => {
  it("take a chunk's static imports, and theirs, as loaded with it", () => {
    expect([...loadedWith(files, "assets/app.js")].sort()).toEqual(["assets/app.js", "assets/entry.js", "assets/runtime.js", "assets/shared.js"]);
  });

  it("name what a page needs beyond what the chunk that asks has loaded", () => {
    expect(lists()("assets/page.js", pageDeps, { hostId: "assets/app.js", hostType: "js" })).toEqual(["assets/page.js", "assets/parts.js"]);
  });

  it("name what another chunk has not loaded", () => {
    expect(lists()("assets/page.js", pageDeps, { hostId: "assets/entry.js", hostType: "js" })).toEqual(pageDeps);
  });

  it("keep the page itself when nothing else is left, since its import can wait while the list loads it", () => {
    expect(lists()("assets/entry.js", ["assets/entry.js", "assets/shared.js"], { hostId: "assets/app.js", hostType: "js" })).toEqual(["assets/entry.js"]);
  });

  it("leave index.html's own tags alone", () => {
    expect(lists()("assets/app.js", pageDeps, { hostId: "index.html", hostType: "html" })).toEqual(pageDeps);
  });
});
