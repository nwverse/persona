// The page's whole stylesheet, in place of the first screen's part of it (src/first-screen-css.ts). It is asked for with
// the rest of the words (src/i18n/index.ts), which every lazily loaded page waits for, so none is drawn without its
// rules. The whole file goes right after the part it replaces: its rules keep their order among themselves and before the
// stylesheets that lazily loaded pages add.
import { restCatalogAskedByInput } from "./first-screen-gate";

let whole: Promise<void> | undefined;

/** Resolves once the whole stylesheet applies; undefined when the page has it already (the dev server, a build that
 *  links it itself). A failed load is not kept: the next lazy import asks again. */
export function restStyles(): Promise<void> | undefined {
  if (whole) return whole;
  const part = typeof document === "undefined" ? null : document.querySelector<HTMLLinkElement>("link[data-whole-href]");
  if (!part) return undefined;
  return (whole = new Promise<void>((resolve, reject) => {
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.crossOrigin = "";
    // Nothing drawn yet needs it, so what is still on its way goes first, unless a press asked for it: the page that opens
    // then waits for it.
    if (!restCatalogAskedByInput()) link.fetchPriority = "low";
    link.href = part.dataset.wholeHref!;
    link.onload = () => {
      part.remove();
      resolve();
    };
    link.onerror = () => {
      link.remove();
      whole = undefined;
      // Named as a file of the build that did not load, so the page recovers from it as from a script that is gone:
      // one reload by itself, then the error with Reload (lib/chunk-recovery.ts isChunkError).
      reject(Object.assign(new Error("the page's stylesheet did not load"), { name: "ChunkLoadError" }));
    };
    part.after(link);
  }));
}
