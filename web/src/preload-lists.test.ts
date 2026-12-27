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
const lists = (build = preloadLists(), bundle = files) => {
  (build.plugin.generateBundle.handler as (options: unknown, bundle: unknown) => void)({}, bundle);
  return build.modulePreload.resolveDependencies;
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

  it("go by the chunk that asks, for each list of one build", () => {
    const list = lists();
    expect(list("assets/page.js", pageDeps, { hostId: "assets/app.js", hostType: "js" })).toEqual(["assets/page.js", "assets/parts.js"]);
    expect(list("assets/page.js", pageDeps, { hostId: "assets/entry.js", hostType: "js" })).toEqual(pageDeps);
  });

  it("go by the newest bundle when a build runs again", () => {
    const build = preloadLists();
    const asked = { hostId: "assets/app.js", hostType: "js" } as const;
    expect(lists(build)("assets/page.js", pageDeps, asked)).toEqual(["assets/page.js", "assets/parts.js"]);
    expect(lists(build, { ...files, "assets/app.js": { type: "chunk", imports: [] } })("assets/page.js", pageDeps, asked)).toEqual(pageDeps);
  });

  it("read the bundle before Vite writes the lists", () => {
    expect(preloadLists().plugin.generateBundle.order).toBe("pre");
  });

  it("leave index.html's own tags alone", () => {
    const page = { ...files, "index.html": { type: "chunk", imports: ["assets/shared.js"] } };
    expect(lists(preloadLists(), page)("assets/app.js", pageDeps, { hostId: "index.html", hostType: "html" })).toEqual(pageDeps);
  });
});
