// Which files a lazy import's preload list names (docs/web/web.md "Vite 8 and its chunks"). Beside each lazy import Vite
// writes the files the page needs, so that they load at once instead of one after the other. A chunk's own static
// imports are loaded before its code runs, so its lists need not name them again: the browser fetches nothing for them,
// and App's chunk, on the first screen, holds nearly four hundred lists, most of which named three to six such files.
// Build time only.
import type { Plugin } from "vite";

/** The bundle as its output holds it: the chunks with the files they import statically, and the other files. */
export type BundleFiles = Readonly<Record<string, { readonly type: string; readonly imports?: readonly string[] }>>;

/** The files that are loaded once `host`'s code runs: itself, its static imports and theirs. */
export function loadedWith(files: BundleFiles, host: string): Set<string> {
  const seen = new Set<string>();
  const stack = [host];
  while (stack.length) {
    const file = stack.pop()!;
    if (seen.has(file)) continue;
    seen.add(file);
    stack.push(...(files[file]?.imports ?? []));
  }
  return seen;
}

/** The plugin that reads the bundle, and Vite's build.modulePreload for it. `page`, the file the import asks for, always
 *  stays in its list: the import itself can wait for the strings (hold-lazy-imports.ts) while the list loads the page.
 *  index.html's own tags are left as they are. */
export function preloadLists() {
  let files: BundleFiles = {};
  const loaded = new Map<string, Set<string>>();
  return {
    plugin: {
      name: "preload-lists",
      apply: "build",
      generateBundle: {
        order: "pre",
        handler(_options, bundle) {
          files = bundle;
          loaded.clear();
        },
      },
    } satisfies Plugin,
    modulePreload: {
      resolveDependencies(page: string, deps: string[], { hostId, hostType }: { hostId: string; hostType: "html" | "js" }): string[] {
        if (hostType !== "js") return deps;
        let have = loaded.get(hostId);
        if (!have) loaded.set(hostId, (have = loadedWith(files, hostId)));
        return deps.filter((dep) => dep === page || !have.has(dep));
      },
    },
  };
}
