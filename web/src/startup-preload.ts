// The inline <head> script vite.config.ts's startup-preload plugin writes into index.html, the brotli copies it
// writes of the files that script and the page load, and its checks of the startup namespaces and the first screen's
// size. The config can load it without pulling in the client runtime. A test checks it against src/i18n/index.ts:
// the languages it has catalogs for (LANGS) and how it
// picks one (preferredLanguage) must stay the same as the client's.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { readFile, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import ts from "typescript";
import { brotliCompress, constants, gzip as gzipCompress } from "node:zlib";
import { startupMatcher } from "./i18n/startup-keys";
import { MODULE_SWITCH_KEY } from "./core/module-switch";
import { MODULE_HUB_KEY_PREFIX } from "./core/module-hub-storage";
import { CLIENT_FEATURES, CLIENT_HEADER, CLIENT_PLATFORM, CLIENT_PROTOCOL, CLIENT_PROTOCOL_HEADER, CLIENT_VERSION, DEV_MODE_KEY, MANAGER_CHOICE_KEY, MANAGER_HEADER, MIN_HUB_PROTOCOL, MIN_HUB_PROTOCOL_HEADER, READ_TIMEOUT_MS } from "./lib/early-contract";

/** The languages under `dir` (src/i18n/locales): code → the language subtags its _meta.json matches. Build time only. */
export function localeDirs(dir: string): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const d of readdirSync(dir, { withFileTypes: true })) {
    if (!d.isDirectory()) continue;
    try {
      out[d.name] = (JSON.parse(readFileSync(join(dir, d.name, "_meta.json"), "utf8")) as { matches: string[] }).matches;
    } catch {
      // not a language directory
    }
  }
  return out;
}

export interface PreloadFiles {
  /** Fetch the React shell before other work on a connection with few available streams. */
  entry?: string[];
  shared: string[];
  app: string[];
  /** The modules' pages of their own (core/module-host.ts `standalonePages`), by their address' first segment: the
   *  module (left out while this browser switched it off, core/module-switch.ts) and its standalone.tsx's files. */
  standalone: Record<string, { module: string; files: string[] }>;
  catalogs: Record<string, string>;
  /** language subtag → language code (each _meta.json's matches) */
  matches: Record<string, string>;
  /** The page's stylesheet, and the first screen's part of it (src/first-screen-css.ts), which only the main conversation's
   *  address links first (stylesheetScript). */
  sheet?: { part: string; whole: string };
}

/** The modules' pages of their own (core/module-host.ts `standalonePages`), read from each src/modules/<id>/module.ts as
 *  eslint.modules.config.mjs reads `needs`: each address segment with its module, whose code is its standalone.tsx. */
export function standalonePages(dir = fileURLToPath(new URL("./modules/", import.meta.url))): { base: string; module: string }[] {
  return readdirSync(dir, { withFileTypes: true })
    .filter((e) => e.isDirectory() && existsSync(join(dir, e.name, "module.ts")))
    .flatMap((e) => {
      const list = /\bstandalonePages:\s*\[([^\]]*)\]/.exec(readFileSync(join(dir, e.name, "module.ts"), "utf8"))?.[1];
      if (list === undefined) return [];
      if (!existsSync(join(dir, e.name, "standalone.tsx"))) throw new Error(`startup-preload: module "${e.name}" names standalonePages but has no standalone.tsx`);
      return [...list.matchAll(/["']([a-z][a-z0-9-]*)["']/g)].map((m) => ({ base: m[1]!, module: e.name }));
    });
}

/** Lazy entries mounted or imported automatically on `/` startup (sidebar, main conversation, post-render hook) so a
 *  kept shell opens `/` offline or with static assets unreachable (#48635). Paths are relative to `web/src/`. */
export const STARTUP_AFTER_PAINT: readonly string[] = [
  "app-after-render.ts",
  "lib/feed-cache-idb.ts",
  "ui/toast-lift.tsx",
  "views/SidebarSpaces.tsx",
  "views/SidebarTagGroups.tsx",
  "views/UsageBars.tsx",
  "views/agents/AgentIntroducedUnreadControl.tsx",
  "views/agents/ClearSeenButton.tsx",
  "views/agents/HerdrNotices.tsx",
  "views/agents/PinnedQuickChip.tsx",
  "views/agents/bot-parts.ts",
  "views/assistant/AssistantLoadFailed.tsx",
  "views/assistant/MainChatAgentNotice.tsx",
  "views/assistant/MainRuntimeBadge.tsx",
  "views/assistant/urgent-calls.ts",
  "views/chat/ChatEmptyState.tsx",
  "views/chat/ChatNavRail.tsx",
  "views/chat/CommentMarks.tsx",
  "views/chat/ConversationTopicsBar.tsx",
  "views/shell/navigation/PhoneTabBar.tsx",
];

/** Feature modules (src/modules/<id>/module.ts) that declare `chatSlots`, loaded when a chat page mounts. */
export function chatSlotModules(dir = fileURLToPath(new URL("./modules/", import.meta.url))): string[] {
  return readdirSync(dir, { withFileTypes: true })
    .filter((e) => e.isDirectory() && existsSync(join(dir, e.name, "module.ts")))
    .filter((e) => {
      const list = /\bchatSlots:\s*\[([^\]]*)\]/.exec(readFileSync(join(dir, e.name, "module.ts"), "utf8"))?.[1];
      return Boolean(list && /["'][^"']+["']/.test(list));
    })
    .map((e) => e.name)
    .sort();
}

export interface BundleChunk {
  readonly fileName: string;
  readonly facadeModuleId?: string | null;
  readonly moduleIds: readonly string[];
  readonly imports: readonly string[];
  readonly viteMetadata?: { readonly importedCss: ReadonlySet<string> };
}

/** The /assets/ files kept with the shell beyond its boot files (src/lib/sw-routes.ts afterPaintTag): each root
 *  module's facade and body chunks plus their transitive static JS/CSS dependencies, skipping files already in
 *  `loaded`. Capturing facade chunks explicitly matters when a lazy entry coalesces into a shared bucket such as
 *  `chat-early`, because `import()` fetches the small re-export facade first. */
export function afterPaintFiles(
  roots: Iterable<string>,
  chunks: readonly BundleChunk[],
  loaded: ReadonlySet<string>,
): string[] {
  const byName = new Map(chunks.map((c) => [c.fileName, c]));
  const seen = new Set(loaded);
  const files: string[] = [];
  const visit = (chunk: BundleChunk) => {
    if (seen.has(chunk.fileName)) return;
    seen.add(chunk.fileName);
    files.push(chunk.fileName);
    for (const css of chunk.viteMetadata?.importedCss ?? []) {
      if (!seen.has(css)) {
        seen.add(css);
        files.push(css);
      }
    }
    for (const name of chunk.imports) {
      const dep = byName.get(name);
      if (dep) visit(dep);
    }
  };
  for (const root of roots) {
    const matched = chunks.filter(
      (c) => (c.facadeModuleId != null && (c.facadeModuleId === root || c.facadeModuleId.endsWith(root)))
        || c.moduleIds.some((id) => id === root || id.endsWith(root)),
    );
    if (!matched.length) throw new Error(`startup-preload: no chunk holds after-paint root ${root}`);
    for (const chunk of matched) visit(chunk);
  }
  return files;
}

/** The files main.tsx loads before it draws that no tag or preload list names, for the service worker to keep with the
 *  shell (src/lib/sw-routes.ts bootTag): its lazy imports that bring nothing beyond the files already started (Rolldown's
 *  small chunks that only re-export a startup chunk: react, the client, the PWA helper, App…), and the early part of each
 *  language's catalog, which the main conversation waits for (src/i18n/index.ts loadEarly). */
export function bootFiles(
  main: { dynamicImports: readonly string[] },
  chunks: readonly { fileName: string; imports: readonly string[] }[],
  started: ReadonlySet<string>,
  earlyCatalogs: readonly string[],
): string[] {
  const lazy = main.dynamicImports.flatMap((file) => chunks.find((c) => c.fileName === file) ?? []);
  const reexports = lazy.filter((c) => !started.has(c.fileName) && c.imports.every((name) => started.has(name)));
  return [...new Set([...reexports.map((c) => c.fileName), ...earlyCatalogs])];
}

/** Keep the hub's <base> verbatim and run the classic script before any stylesheet can block it. */
export function preloadAfterBase(html: string, script: string): string {
  const base = /<base(?=[\s/>])(?:[^"'<>]|"[^"]*"|'[^']*')*>/i.exec(html);
  if (!base) throw new Error("startup-preload: index.html is missing a <base> tag");
  const marker = "<!-- boot-guard-ready -->";
  const guard = html.indexOf(marker, base.index);
  const end = guard < 0 ? base.index + base[0].length : guard + marker.length;
  return `${html.slice(0, end)}\n    <script>${script}</script>${html.slice(end)}`;
}

/** Start the main conversation's read while the document is still being parsed. The module checks the inputs again. */
export function earlyAssistantScript(): string {
  const client = JSON.stringify(CLIENT_PLATFORM + "/" + CLIENT_VERSION);
  const clients = JSON.stringify(CLIENT_HEADER) + ": " + client;
  return `(function () {
    if (own) return;
    var apiBase = base.replace(/\\/+$/, "");
    var pathname = location.pathname;
    if (apiBase && (pathname === apiBase || pathname.indexOf(apiBase + "/") === 0)) {
      pathname = pathname.slice(apiBase.length) || "/";
    }
    if (apiBase.indexOf("//") === 0 || !/^\\/(?:persona\\/?)?$/.test(pathname) ||
        /^#\\/?authorize-browser(?:\\?|$)/.test(location.hash) ||
        new URLSearchParams(location.search).has("token") ||
        new URLSearchParams(location.hash.slice(1)).has("token")) return;
    try {
      var token = localStorage.getItem("persona.token");
      if (!token || localStorage.getItem(${JSON.stringify(DEV_MODE_KEY)}) !== null) return;
      var manager = localStorage.getItem(${JSON.stringify(MANAGER_CHOICE_KEY)} + (apiBase ? ":" + apiBase : "")) || "";
      var instance = crypto.randomUUID?.() ?? Math.random().toString(36).slice(2);
      var headers = {
        "Authorization": "Bearer " + token,
        "Accept-Language": lang,
        ${clients},
        ${JSON.stringify(CLIENT_HEADER + "-Instance")}: instance,
        ${JSON.stringify(CLIENT_PROTOCOL_HEADER)}: ${JSON.stringify(String(CLIENT_PROTOCOL))},
        ${JSON.stringify(MIN_HUB_PROTOCOL_HEADER)}: ${JSON.stringify(String(MIN_HUB_PROTOCOL))},
        "X-Persona-Features": ${JSON.stringify(CLIENT_FEATURES.join(","))}
      };
      if (manager) headers[${JSON.stringify(MANAGER_HEADER)}] = manager;
      var url = apiBase + "/api/v1/assistant?startup=1&view=main-route";
      var controller = new AbortController();
      var abort = function () { controller.abort(); };
      var at = Date.now();
      var timer = setTimeout(abort, ${READ_TIMEOUT_MS});
      var answer = (async function () {
        try {
          var res = await fetch(url, { headers: headers, redirect: "manual", cache: "no-store", signal: controller.signal });
          var text = await res.text();
          return {
            status: res.status, type: res.type, redirected: res.redirected,
            contentType: res.headers.get("Content-Type") || "", etag: res.headers.get("ETag"), text: text
          };
        } catch (e) {
          return null;
        } finally {
          clearTimeout(timer);
        }
      })();
      window.__personaEarlyReads = {
        v: 1, instance: instance, token: token, lang: lang, manager: manager, base: apiBase,
        assistant: { url: url, at: at, answer: answer, abort: abort }
      };
    } catch (e) {}
  })();`;
}

/** Writes the stylesheet's link where index.html had it, so the order of the page's styles stays as it was. On the main
 *  conversation's address (preloadScript says so) it is the first screen's part, which names the whole one for
 *  src/lib/rest-styles.ts; on any other address the page needs more than the part at once, so it is the whole one. Both
 *  links stand here in full: the offline shell (assetsIn) and the new-version check (shellFingerprint) read the page's
 *  files from its HTML. */
export function stylesheetScript({ part, whole }: { part: string; whole: string }): string {
  const link = (file: string, more = "") => JSON.stringify(`<link rel="stylesheet" crossorigin href="./${file}"${more}>`).replace(/\\"/g, "\"").replace(/^"|"$/g, "'");
  return `if (!window.__personaRecovery) document.write(window.__personaFirstPart ? ${link(part, ` data-whole-href="./${whole}"`)} : ${link(whole)});`;
}

/** Add a modulepreload (or style preload) link for the preferred language's catalog and the page's files. */
export function preloadScript(files: PreloadFiles, { earlyAssistant = false } = {}): string {
  return `(function () {
  if (window.__personaRecovery) return;
  var files = ${JSON.stringify(files)};
  function add(href) {
    var l = document.createElement("link");
    if (/\\.css$/.test(href)) {
      l.rel = "preload";
      l.as = "style";
    } else l.rel = "modulepreload";
    l.crossOrigin = "";
    l.href = "./" + href;
    document.head.appendChild(l);
  }
  var lang = null;
  try { lang = localStorage.getItem("persona.language"); } catch (e) {}
  if (!Object.prototype.hasOwnProperty.call(files.catalogs, lang)) {
    var tag = (navigator.languages && navigator.languages[0]) || navigator.language || "";
    var primary = tag.trim().replace(/_/g, "-").split("-")[0].toLowerCase();
    lang = Object.prototype.hasOwnProperty.call(files.matches, primary) ? files.matches[primary] : "en";
  }
  var base = new URL(document.baseURI).pathname;
  var path = location.pathname.indexOf(base) === 0 ? location.pathname.slice(base.length - 1) : location.pathname;
  var seg = /^\\/([^/]+)\\/[^/]/.exec(path);
  var own = seg && Object.prototype.hasOwnProperty.call(files.standalone, seg[1]) ? files.standalone[seg[1]] : null;
  if (own) {
    try {
      var off = JSON.parse(localStorage.getItem(${JSON.stringify(MODULE_SWITCH_KEY)}) || "[]");
      if (Array.isArray(off) && off.indexOf(own.module) >= 0) own = null;
    } catch (e) {}
  }
  if (own) {
    try {
      var kept = JSON.parse(localStorage.getItem(${JSON.stringify(MODULE_HUB_KEY_PREFIX)} + location.origin + base.replace(/\\/+$/, "")) || "null");
      var valid = Array.isArray(kept) && kept.every(function (x) { return typeof x === "string" && x.indexOf("module.") === 0; });
      if (valid && kept.indexOf("module." + own.module) < 0) own = null;
    } catch (e) {}
  }
  if (files.sheet) {
    // lib/first-screen-gate.ts isMainConversationAddress
    window.__personaFirstPart = /^\\/(?:persona\\/?)?$/.test(path) && !/^#\\/?authorize-browser(?:\\?|$)/.test(location.hash);
    add(window.__personaFirstPart ? files.sheet.part : files.sheet.whole);
  }
  ${earlyAssistant ? earlyAssistantScript() : ""}
  (files.entry || []).concat(files.catalogs[lang], files.shared, own ? own.files : files.app).forEach(add);
})();`;
}

/** Font registration, the Hub read, and optional post-paint idle chunk prefetch are deferred until after the app
 *  commits and the browser has painted it. */
export function fontStartupScript(module: string, prefetch: readonly string[] = []): string {
  const warmSet = prefetch.length ? `\n  window.__personaWarm = ${JSON.stringify(prefetch)};` : "";
  return `(function () {
  if (window.__personaRecovery) return;
  if (/^screen\\/[^/]/.test(location.pathname.slice(new URL(document.baseURI).pathname.length))) return;${warmSet}
  function start() {
    requestAnimationFrame(function () {
      requestAnimationFrame(function () {
        import(new URL(${JSON.stringify(`./${module}`)}, document.baseURI).href).then(function () { dispatchEvent(new Event("persona-font-startup")); }).catch(function () {});
      });
    });
  }
  if (window.__personaAppMounted) start();
  else window.addEventListener("persona-app-commit", start, { once: true });
})();`;
}

/** The smallest file worth a brotli copy: server/internal/webasset MinSize, below which the hub compresses nothing. */
export const BROTLI_MIN_SIZE = 1024;

const brotliCompressAsync = promisify(brotliCompress);
// Quality 11 with the input's size as hint, so the same bytes always give the same copy.
const brotli = (data: Buffer) =>
  brotliCompressAsync(data, { params: { [constants.BROTLI_PARAM_QUALITY]: 11, [constants.BROTLI_PARAM_SIZE_HINT]: data.length } });

/**
 * Writes name.br beside each of `files` (paths below `dir`) of BROTLI_MIN_SIZE bytes or more, when brotli makes it
 * smaller: quality 11 with the input's size as hint, so the same file always gives the same bytes. The hub sends
 * these as stored to a browser that takes br (server/internal/hub/web.go serveBrotli); Go has no brotli encoder, so
 * the build makes them. Returns the files it wrote and their bytes before and after. Build time only.
 */
export async function brotliCopies(dir: string, files: string[]): Promise<{ files: number; before: number; after: number }> {
  const out = { files: 0, before: 0, after: 0 };
  await Promise.all(files.map(async (file) => {
    const data = await readFile(join(dir, file));
    if (data.length < BROTLI_MIN_SIZE) return;
    const br = await brotli(data);
    if (br.length >= data.length) return;
    await writeFile(join(dir, `${file}.br`), br);
    out.files++;
    out.before += data.length;
    out.after += br.length;
  }));
  return out;
}

// The largest early catalog is about 12.8 KB br. 14.7 KB leaves about 15% room for first-screen copy and
// translation growth while keeping most of the catalog off the main conversation's critical path.
export const EARLY_CATALOG_BUDGET = 14_700;

/** The actual transfer size of each early catalog, using the Brotli copy when the build wrote one. */
export function earlyCatalogBytes(dir: string, catalogs: [string, string][]): Promise<[string, number][]> {
  return Promise.all(catalogs.map(async ([lang, file]) => {
    const path = join(dir, file);
    const compressed = `${path}.br`;
    return [lang, (await stat(existsSync(compressed) ? compressed : path)).size];
  }));
}

/**
 * firstScreenBytes counts the page, shared and App files and one startup catalog per language.
 * It normalizes hashes and, in JS, import aliases, export lists and local names so lazy chunks
 * and minifier renames do not skew the result (#5164, #5331, #5760). It counts normalized
 * bytes below the cutoff and the smaller of plain and Brotli sizes otherwise.
 * Tailwind reads backdrop-filter in this note about desktop glass (#17322) as a utility.
 * Compare the generated shared and first-screen CSS in both production builds.
 *
 * Each language must fit in production. Less than 3,000 B left triggers a warning. Changes
 * share that room (#5488, #5879). Reclaim bytes first (#7418, #18108). Raise the limit
 * only in the change that needs it. After merging the latest main, keep its note and compare
 * clean production builds of that main and the merged branch in the same environment.
 * Append the base, both sets of language counts, the old and new limits and the reason here.
 * Repeat after each merge. Caches and runner differences matter (#38784).
 * See docs/web/web.md, "Running it", and docs/lessons/web.md for measurement guidance.
 *
 * Credential-owner startup received 64 B (#4518, #4597). The two recovery notes below
 * describe interim builds. Between them, 4c1f53d5 added 129 B per language for the reload
 * reason history and the readiness gate's failure path, moving the limit to 488,917 B.
 * On main, #45542 raised it from 488,583 to 488,938 B in one merge. The timers needed
 * during a switch stayed on the first screen to avoid a late import.
 *
 * Earlier entries through the 493,350 B limit on 2026-12-27 are preserved here.
 * https://github.com/nwverse/persona/blob/0f4773d734934cc7dc9567a4c3b954944ec7d6d5/web/src/startup-preload.ts#L265-L862
 * With that full revision available locally, run this at the repository root.
 * git --no-lazy-fetch show 0f4773d734934cc7dc9567a4c3b954944ec7d6d5:web/src/startup-preload.ts | sed -n '265,862p'
 */
// #34740 / #43886: move non-first-screen UI off app-first and drop their 11
// now-surplus startup i18n entries (chat-actionrow, chat-subagentcard.*,
// lib-workflows.collapse_run/expand_run): ActionRow, WorkflowCallCard and
// TaskCardGroup behind WorkGroup's collapsed summary (preloaded on header intent),
// CardReplyNote switching PathText to PathTextOnDemand (keeping PathLinks off the
// first screen), AssistantSwitcher lazy-loading DisconnectHost on Disconnect click,
// TodosSplitGate delegating to lazy TodosSplitGateBody, and pure-marking
// workspace-tabs-placements fallbacks so WorktreeActionsHost drops them.
// Paired clean Linux Node v24.18.0 production builds at main 8158341dbe5 measure:
//   - main:   en 491,339 B, ja 493,171 B, zh-Hans 491,936 B
//   - branch: en 483,912 B, ja 485,710 B, zh-Hans 484,517 B (-7,461 B ja)
// Restore FIRST_SCREEN_BUDGET to 488,583 B (493,350 -> 488,583, -4,767 B),
// leaving 2,873 B of headroom.
// 2026-12-28 hub-restart list recovery (#45541): the merged main base measures
// ja 488,448 B with only 135 B room. The first-screen snapshot flag, gap
// classification and the calm recheck add en 486,964 / ja 488,778 / zh-Hans
// 487,580 B (+330 B ja); timers, probes and i18n stay in lazy/prefetched
// modules. Move the ceiling to measured ja + the standard 10 B room:
// 488,583 -> 488,788 (+205). Accounting only; the counting rule is unchanged.
// 2026-12-29 readiness probe convergence (live test showed the bare limit=1
// probes answering 200 before the federated session query and assistant tasks):
// the probe module grows slightly and hash/alias normalization shifts the
// first screen +21 B (en 487,114 / ja 488,928 / zh-Hans 487,730). Ceiling moves
// to measured ja + 10 B room: 488,917 -> 488,938 (+21).
// 2026-12-29 in-app Back / Forward navigation (bounded NavStack in lib/nav-stack.ts, the sidebar and macOS bay
// arrows with their history menu, platform history shortcuts and mouse side buttons, and their trilingual copy;
// wide-screen sidebars keep a two-row head so the assistant name and status never truncate):
// clean Linux Node v22.16.0 build measures en 488,880 B, ja 490,621 B, zh-Hans 489,509 B. Move the ceiling to
// measured ja plus the standard 10 B room: 488,938 -> 490,631 (+1,693). Accounting only; the counting rule is
// unchanged.
export const FIRST_SCREEN_BUDGET = 490_631;
// The hash in a built file's name: the 8 characters of Rollup's [hash] (url-safe base64) between "-" and the
// extension, as vite.config.ts names every chunk and asset ("assets/[name]-[hash].js", "[name]-[hash][extname]").
const NAME_HASH = /-([A-Za-z0-9_-]{8})\.[^./]+$/;
// Where a file's code names another built file ("./api-<hash>.js", "assets/App-<hash>.css"); counted only when the
// hash is one of the build's, so other code that happens to look like one is left alone.
const NAMED_HASH = /-([A-Za-z0-9_-]{8})(?=\.)/g;
/** What firstScreenBytes counts in place of each hash: as long as one, the same for every file. */
export const HASH_PLACEHOLDER = "00000000";

/** `code` with the hash of each of the build's files it names (`hashes`, nameHashes) replaced by HASH_PLACEHOLDER. */
export function placeholderHashes(code: string, hashes: ReadonlySet<string>): string {
  return code.replace(NAMED_HASH, (m, hash: string) => (hashes.has(hash) ? `-${HASH_PLACEHOLDER}` : m));
}

// A file's import of names from another file, as Rollup writes it (`import{eu as a,j}from"./App-<hash>.js"`, no spaces
// once minified), and an export list (`export{Yme as eu,…}`, or one that re-exports `from` another file).
const IMPORT_CLAUSE = /\bimport\s*\{([^{}]*)\}\s*from\s*(["'])([^"']+)\2/g;
const EXPORT_CLAUSE = /\bexport\s*\{([^{}]*)\}/g;
// One name in either list: the name, then ` as ` and another name or nothing.
const SPECIFIER = /^(\s*)([\w$]+)(?:(\s+as\s+)([\w$]+))?(\s*)$/;
/** What firstScreenBytes counts in place of each name a file imports from another of the build's files. */
export const EXPORT_NAME_PLACEHOLDER = "_";

/**
 * `code` with the names it imports from the build's other files (`hashes`, nameHashes) counted as
 * EXPORT_NAME_PLACEHOLDER, keeping the local names its code uses (`import{eu as a,j}` → `import{_ as a,_ as j}`), and
 * each of its export lists counted as an empty one (`export{Yme as eu,…}` → `export{}`). Rollup names a chunk's
 * exports by their place in it, a minified alias each (a, b, …, eu, ev, …), and sorts the list by alias: a lazy chunk
 * that imports one more name from a first-screen chunk moves every later alias, reorders that list and renames the
 * imports of every first-screen file reading from it, with the code the same length within a few bytes (#5331). A
 * list whose entries are not plain names, or an import from a file the build did not write, stays as it is.
 */
export function placeholderExportNames(code: string, hashes: ReadonlySet<string>): string {
  const entries = (list: string) => {
    const out = list.split(",").map((s) => SPECIFIER.exec(s));
    return out.every((m) => m !== null) ? (out as RegExpExecArray[]) : null;
  };
  return code
    .replace(IMPORT_CLAUSE, (clause, list: string, _quote: string, from: string) => {
      const hash = NAME_HASH.exec(from)?.[1];
      const names = hash && hashes.has(hash) ? entries(list) : null;
      if (!names) return clause;
      const counted = names.map(([, lead, name, as, local, trail]) => `${lead}${EXPORT_NAME_PLACEHOLDER}${as ?? " as "}${local ?? name}${trail}`);
      const open = clause.indexOf("{") + 1; // the list's own brace: nothing before it can hold one
      return clause.slice(0, open) + counted.join(",") + clause.slice(open + list.length);
    })
    .replace(EXPORT_CLAUSE, (clause, list: string) => (entries(list) ? "export{}" : clause));
}

// Common globals are not local names: replacing them would only make a chunk's count less meaningful. Property
// names, method names and labels are not local bindings either and are left alone by the AST walk below.
const GLOBAL_IDENTIFIERS = new Set([
  "arguments", "globalThis", "undefined", "NaN", "Infinity", "console", "window", "document", "navigator", "location", "history",
  "localStorage", "sessionStorage", "performance", "fetch", "Request", "Response", "Headers", "AbortController", "FormData", "Blob", "File",
  "FileReader", "URL", "URLSearchParams", "URLPattern", "TextEncoder", "TextDecoder", "DOMParser", "MutationObserver", "ResizeObserver",
  "IntersectionObserver", "Image", "Event", "CustomEvent", "Node", "Element", "HTMLElement", "EventTarget", "structuredClone", "crypto",
  "setTimeout", "clearTimeout", "setInterval", "clearInterval", "queueMicrotask", "requestAnimationFrame", "cancelAnimationFrame",
  "Object", "Array", "String", "Number", "Boolean", "BigInt", "Symbol", "Math", "JSON", "Date", "RegExp", "Error", "TypeError", "RangeError",
  "Map", "Set", "WeakMap", "WeakSet", "Promise", "Intl", "Reflect", "Proxy", "ArrayBuffer", "DataView", "Uint8Array", "Uint16Array",
  "Uint32Array", "Int8Array", "Int16Array", "Int32Array", "Float32Array", "Float64Array", "BigInt64Array", "BigUint64Array",
  "require", "module", "exports", "process", "Buffer", "__dirname", "__filename",
]);

/** What firstScreenBytes counts in place of a local binding: one character, so the minifier's choice of names cannot move it. */
export const LOCAL_NAME_PLACEHOLDER = "_";

/**
 * `code` with its local bindings counted as LOCAL_NAME_PLACEHOLDER, using TypeScript's parser rather than a regex:
 * strings, comments, property names, method names, labels and the globals above stay as they are; local declarations
 * and every reference to them become the same one-character name. Rollup gives locals short names by how often and
 * where they are used, so adding code anywhere in a chunk can otherwise rename thousands of unrelated locals and move
 * the compressed size without any first-screen change (#5760). This is for measurement only, never emitted.
 */
const JS_CODE_HINT = /\b(?:const|let|var|function|class|import|export|return|if|for|while|switch|try|new|async|await)\b/;

export function placeholderLocalNames(code: string): string {
  // firstScreenBytes also reads catalogs, styles and placeholders that are not JavaScript. A file with no code
  // structure is measured as it is, not treated as one long identifier to replace.
  if (!JS_CODE_HINT.test(code)) return code;
  const source = ts.createSourceFile("chunk.js", code, ts.ScriptTarget.ES2022, true, ts.ScriptKind.JS);
  const replacements: { start: number; end: number }[] = [];
  const propertyName = (parent: ts.Node, name: ts.Node): boolean =>
    (ts.isPropertyAssignment(parent) || ts.isPropertyDeclaration(parent) || ts.isPropertySignature(parent) ||
      ts.isMethodDeclaration(parent) || ts.isMethodSignature(parent) || ts.isGetAccessorDeclaration(parent) ||
      ts.isSetAccessorDeclaration(parent) || ts.isEnumMember(parent)) && (parent as { name?: ts.Node }).name === name;
  const visit = (node: ts.Node) => {
    if (ts.isIdentifier(node)) {
      const parent = node.parent;
      const propertyAccess = ts.isPropertyAccessExpression(parent) && parent.name === node;
      const label = (ts.isLabeledStatement(parent) || ts.isBreakOrContinueStatement(parent));
      if (!propertyAccess && !label && !propertyName(parent, node) && !GLOBAL_IDENTIFIERS.has(node.text) && node.text !== LOCAL_NAME_PLACEHOLDER) {
        replacements.push({ start: node.getStart(source), end: node.end });
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  // One forward pass (the visit finds them in source order): splicing the whole file once per name took minutes on
  // one large chunk (#24981).
  const parts: string[] = [];
  let at = 0;
  for (const r of replacements) {
    parts.push(code.slice(at, r.start), LOCAL_NAME_PLACEHOLDER);
    at = r.end;
  }
  parts.push(code.slice(at));
  return parts.join("");
}

/** The hashes in the build's file names (`names`); a name without one (sw.js, index.html) has none. */
export function nameHashes(names: Iterable<string>): Set<string> {
  const out = new Set<string>();
  for (const name of names) {
    const hash = NAME_HASH.exec(name)?.[1];
    if (hash) out.add(hash);
  }
  return out;
}

/**
 * What FIRST_SCREEN_BUDGET holds each language's first screen to (`screens`: language → its files, paths below `dir`):
 * what the built-in hub sends for them to a browser that takes br (each one's brotli copy as brotliCopies makes it, or
 * the file itself under BROTLI_MIN_SIZE or when brotli does not make it smaller), with every hash of the build's files
 * (`names`, paths below `dir`) in their code counted as HASH_PLACEHOLDER, and the names they import from each other and
 * their export lists as placeholderExportNames counts them, and their local bindings as placeholderLocalNames counts them. A first-screen file names the files it imports and
 * preloads by their hashes, which change with any change to those files and are close to incompressible: counted as
 * sent, a change only to a lazy chunk or to strings off the first screen moves the total by tens of bytes either way
 * (#5164). A lazy chunk that imports one more name from a first-screen chunk renames that chunk's minified exports
 * and every import of them, which moved the total by hundreds (#5331). Counted this way neither moves it; any other
 * change to the first screen's code counts as it is sent. Build time only.
 */
export async function firstScreenBytes(dir: string, screens: [string, string[]][], names: Iterable<string>): Promise<[string, number][]> {
  const hashes = nameHashes(names);
  const sizes = new Map<string, Promise<number>>(); // each file once: the languages share all but their catalog
  const size = async (file: string) => {
    // latin1 keeps every byte as it is; the names, hashes and placeholders are ASCII. The export names before the
    // hashes: an import is recognized by the hash of the file it names.
    const code = (await readFile(join(dir, file))).toString("latin1");
    const normalized = file.endsWith(".js") ? placeholderLocalNames(placeholderHashes(placeholderExportNames(code, hashes), hashes)) : placeholderHashes(code, hashes);
    const data = Buffer.from(normalized, "latin1");
    if (data.length < BROTLI_MIN_SIZE) return data.length;
    return Math.min((await brotli(data)).length, data.length);
  };
  const sized = (file: string) => sizes.get(file) ?? sizes.set(file, size(file)).get(file)!;
  return Promise.all(screens.map(async ([lang, files]): Promise<[string, number]> => [lang, (await Promise.all(files.map(sized))).reduce((sum, n) => sum + n, 0)]));
}

/** Room under FIRST_SCREEN_BUDGET below which the build prints an early, non-blocking warning (firstScreenRoom). */
export const FIRST_SCREEN_LOW_ROOM = 3_000;

/**
 * The line the build prints under the budget: each language's first screen (firstScreenBytes) and the room left in
 * the fullest one, `low` when that is under FIRST_SCREEN_LOW_ROOM. The room is what the next first-screen change may
 * add; a change that needs more takes bytes off the first screen first (docs/web/web.md, "Running it").
 */
export function firstScreenRoom(bytes: [string, number][], budget = FIRST_SCREEN_BUDGET): { line: string; low: boolean } {
  const [fullest, most] = bytes.reduce((a, b) => (b[1] > a[1] ? b : a));
  const room = budget - most;
  const n = (v: number) => v.toLocaleString("en-US");
  const all = bytes.map(([lang, v]) => `${lang} ${n(v)} B`).join(", ");
  const low = room < FIRST_SCREEN_LOW_ROOM;
  return { line: `startup-preload: first screen ${all}; ${n(room)} B left under FIRST_SCREEN_BUDGET (${fullest})${low ? `, under FIRST_SCREEN_LOW_ROOM (${n(FIRST_SCREEN_LOW_ROOM)} B): take bytes off the first screen before adding to it` : ""}`, low };
}

/** The build's error when any language's first screen (firstScreenBytes) is over `budget`, else undefined. */
export function firstScreenOverBudget(bytes: [string, number][], budget = FIRST_SCREEN_BUDGET): string | undefined {
  const over = bytes.filter(([, n]) => n > budget);
  if (!over.length) return undefined;
  const all = bytes.map(([lang, n]) => `${lang} ${n} B`).join(", ");
  return `startup-preload: the ${over.map(([lang]) => lang).join(", ")} first screen is over its budget of ${budget} B (${all}; src/startup-preload.ts FIRST_SCREEN_BUDGET, counted by firstScreenBytes)`;
}

/**
 * The most the idle tier may send (src/lib/lazy-page.ts: the chunks of each `lazyPage(…, { idle: true })` and what they
 * import beyond the first screen), in bytes as gzipBytes counts them (vite.config.ts startupPreload fails the build past
 * it): 29,143 B at #2798 plus 3% (28,085 B at #2880; #2798 moved ModelIdField, which the model popover now shares with
 * the idle ModelPicker, out of the first screen into a chunk of its own), and 64 B for managing launchers from the
 * pickers (#4389's controls took the idle tier 8 B over; take it back if those controls get lighter), and 13,113 B for
 * the extension view renderer (#3614: it left the first screen for the idle tier, which went from 18,615 B to 31,728 B;
 * 31,802 B after merging main). And 535 B for the composer's + / @ panel (#5324, 2026-11-12: ComposerPanel, which
 * took the @ menu's rows off the first screen, beside #5325's / palette and #5327's queue panel, which together left
 * less room than it needs: 43,729 B merged with main at f18875688; 43,809 B with the review's fixes merged with main at
 * 0fef425ef, and 31 B over that so the next main does not tip it). It stays idle: a typed @ opens it at once.
 * And 183 B for the single-category stacked bar's share predicate and horizontal segmented renderer (#5386,
 * 2026-11-12: 43,782 B measured on main before the change, 43,965 B after; the chart chunk is idle by contract —
 * code-views-lazy.test enforces `idle: true` — so the renderer has no intent tier to move into).
 * And 35 B of minifier drift (2026-11-13): #5534 left no room, and by bdbfabd69 the idle tier sent 43,969 B with none
 * of its pages (ComposerPanel, QueuePanel, SlashPalette, ImageEditor, ViewBody, ExtensionChart, Palette) changed since,
 * only the code they share with other chunks (#5760); 31 B of room so the next main does not tip it.
 * And 475 B for finding a Persona chat by what was said in it in ⌘K (#6283, 2026-11-13: 43,846 B on main at 39b5b57403,
 * 44,444 B after, +598 B, of which 154 B fit the room main had: the merge of the manager's results into the palette's
 * rows and the matched sentence as a row's second line; the search itself, lib/assistant-search.ts, loads on the first
 * query typed, off the idle tier; 31 B of room so the next main does not tip it). And 108 B for the same main
 * with the lead row-title restoration (#6400: 44,583 B after merging it, +108 B, of which 0 B fit the old room).
 * The foldable sidebar Recent (#6228) adds nothing to this tier: the fold stays on the first screen. Later mains then
 * drifted past 44,583 through shared-chunk minifier growth alone (#6512/#6521/#6528 changed no idle page's own source):
 * on main at d65cad3b4 the idle pages send 44,718 B, 135 B over this ceiling with only the queue panel still idle.
 * And moving the queue panel off the idle tier (#6571, 2026-11-13): QueueStrip renders QueuePanel only while a message
 * is queued (ChatView hasQueue), so preloading it at idle on every cold start never served a first open; it now loads
 * on intent like the other lazy pages. That takes the tier to 40,467 B measured on this machine, 4,116 B under the
 * ceiling, so the budget is held here at 44,583 B — not raised to cover the drift, which the move removes instead.
 * #6542's model-pill re-read adds ~4 B to this tier, still far under the cap after the queue-panel reduction.
 * Every other lazy page loads on intent, not at idle; raise it on purpose, in the change that needs it.
 * And 432 B for the image editor's fit geometry (#8746, 2026-11-16): the chat's image viewer left the first screen for
 * a chunk loaded on its first open (views/chat/LazyImageViewer.tsx), which took en 476,644 B to 474,342 B, ja 479,772 B
 * to 477,462 B and zh-Hans 477,452 B to 475,146 B against main at 3765c39bcb. The idle editor's fitIn / fitRect had
 * come with the viewer on the first screen; they now come at idle in lib/image-fit.ts (44,543 B to 44,975 B), so the
 * bytes a cold start fetches before idle still go down by about 1.9 KB. Main's 47 B of room is kept on top.
 * And 34 B of minifier drift (#8778, 2026-11-16): main at 168f8311e sent 45,025 B at idle, 3 B over, with no idle page's
 * own source changed; #8778's provider metadata adds nothing of its own there (its code is in the Settings chunk: 45,023 B
 * with it). 31 B of room so the next main does not tip it.
 * And 31 B of minifier drift (#9069, 2026-11-16): hiding the built-in assistant from the switcher adds nothing at idle
 * (its code is in the Settings chunk and the locale catalogs). A CI build of the PR merged with main measured 45,500 B,
 * 8 B over; a local build of the same tree measured 45,476 B against main's 45,478 B, each of the 11 idle files within
 * 5 B of main's either way (the chunk names they import). 31 B of room on top of the CI figure.
 */
// Preserve the 7 B feature allowance while retaining main's queue-panel idle reduction.
// Conversation-deletion guards, file retirement and open-search invalidation (#6172):
// main 86a706664 measures 44,981 B with identical Node/dependencies; integrated tree measured 45,492 B.
// The 511 B increment consumes 75 B of existing room, adding exactly 436 B. Intent-loading and check logic stay intact.
// And 291 B for UI version 8 (#9158): main b802a4d51c sends 45,484 B at idle, the same tree with #9158 45,775 B, in one
// environment. The idle renderer (ViewBody.tsx) gains a section's rows side by side in Run, the head hook and the
// lazy registration of ViewBody8.tsx; the columns grid and the section heads themselves (1.2 KB) load on intent with
// the first view that has them. Main's 47 B of room is kept on top.
// And 241 B for UI version 9 (#9337): main 2491fb513 sends 45,762 B at idle, the same tree with #9337 46,003 B, in one
// environment. The idle renderer (ViewBody6.tsx's TileView) gains a gauge tile's label and meter role, the ring's
// space while it loads and the lazy registration of ViewBody9.tsx; the ring itself (about 1 KB) loads on intent with
// the first tile that has a gauge. Main's 60 B of room is kept on top.
// UI version 10 (#9727) takes 166 B of idle room: main b90d75a42 sends 44,626 B at idle, the same tree with #9727
// 44,792 B, in one environment. The idle renderer (ViewBody.tsx) gains the graph's case with its Suspense fallback of
// the kept height and the lazy registration of ViewBody10.tsx (whose chunk name it embeds), and the launcher sections
// (ExtensionView.tsx's chunk) gain the owner's context provider; the canvas itself (about 8 KB) loads on intent with
// the first view that has a graph. Main had 1,437 B of room; the budget stays.
// And 12 B for the Agents list's Filter switch (#13727): the idle Palette's "Filter Agents list" row (palette/
// SavedSearchesDialog.tsx) draws only while Settings > Agents has the list's Filter on (useShowFilter), which is the
// tier's whole growth: this tree merged with main measured 46,065 B against the 46,063 B budget, 2 B over. 10 B of room on top.
// And 26 B for the stalled-background hint (#13744): the idle sidebar rows (SidebarRows.tsx) draw "Background commands
// quiet for N h" under a Working row whose background work has stalled (ui/BackgroundStallHint.tsx). Main 7b023aa70 with
// #13842 sends 46,091 B at idle, 16 B over; 10 B of room on top.
// And 33 B for Dashboards phase 2 watch rendering (#13020): the idle renderer (ViewBody.tsx) wraps a lone metric's
// label and detail instead of truncating and caps a row's value at max-w-[45%]. Core-only build on main 9760656350
// with #13020 sends 46,124 B at idle (23 B over); 10 B of room on top.
// And 37 B of chunk-hash gzip drift (#18345): no idle-tier source or raw byte size changed (Todos stays intent-loaded;
// updating lazy locale catalogs changes the modules-standalone chunk hash imported by the 13 idle chunks, measuring
// 46,135–46,140 B at idle vs 46,134 B). 31 B of room on top of the measured 46,140 B so the next main does not tip it.
// And +4 B of chunk-hash gzip drift (#18455): adding the connector `starting` state (lazy settings views and locale
// catalogs only, zero idle-tier source changes) shifted shared chunk hashes to 46,175 B at idle vs 46,171 B; 31 B of
// room on top of the measured 46,175 B.
// And +124 B in the core-only build (#18508): zero idle-tier source changes (normal build sends 46,186 B <= 46,206 B),
// while PERSONA_WEB_MODULES=none splits modules-standalone's shared imports across idle chunks, measuring 46,330 B;
// 31 B of room on top of the measured 46,330 B.
// And +54 B normal / +204 B core-only chunk-hash gzip drift (#20483): zero idle-tier source changes (overlap UI and
// copy live strictly in intent-loaded AssistantPlanCard/PlanEdit and lazy assistant-tasks locales), while lazy chunk
// updates shifted shared chunk hashes imported by idle chunks, measuring 46,415 B (normal) and 46,565 B (core-only);
// 31 B of room on top of the measured 46,565 B.
// And +426 B (#24868), then +43 B (#25001), for what looked like Windows-only gzip drift: the windows-latest desktop
// release runs measured 46,991 B and 47,034 B where Linux measured about 46,500 B, so the budget went to the Windows
// figure plus 31 B, 47,022 and then 47,065. It was not drift: vite.config.ts `src()` named the chunk plan's roots with
// backslashes on Windows, which module ids never match, so manualChunks did not form modules-standalone there (#25293,
// fixed by #25311). No platform-aware budget is needed.
// And +155 B (163 B of idle growth) for extension side panel pages (#29519): the idle Palette's Go to lists each `side_panel` page as "<title>
// in side panel" and opens it beside the current page (panel kind `extension`, lib/panel.ts). Main 8a96db733 sends
// 47,026 B at idle and the same tree with #29519 47,189 B, in one Linux environment. 31 B of room on top: 47,189 + 31 = 47,220.
// Then -69 B once a Windows build confirmed #25311 (#25313): main cfde5bee48 sends 47,120 B at idle on Windows 11 and
// on Linux, both with Node v24.11.1, first screen identical too (main c5fb8c922f: 47,099 B on both, core-only 47,032 /
// 47,042 B). Since #25311 the windows-desktop-release and Linux release runs on the same commit differ by at most 15 B
// either way. 31 B of room on top: 47,120 + 31 = 47,151.
export const IDLE_TIER_BUDGET = 47_151;

const gzip = promisify(gzipCompress);

/** What the built-in hub sends for `files` (paths below `dir`, none with a brotli copy) once the release precompressed
 *  them (server/internal/webasset): each one gzipped at the best level, or the file itself under BROTLI_MIN_SIZE. Build
 *  time only. */
export async function gzipBytes(dir: string, files: string[]): Promise<number> {
  const sizes = await Promise.all(files.map(async (file) => {
    const data = await readFile(join(dir, file));
    return data.length < BROTLI_MIN_SIZE ? data.length : (await gzip(data, { level: 9 })).length;
  }));
  return sizes.reduce((sum, n) => sum + n, 0);
}

// The arguments of the call whose "(" ends just before `from` in `code`, as written and split at its top-level commas;
// null when it never closes (not a call).
function callArgs(code: string, from: number): string[] | null {
  const args: string[] = [];
  let depth = 0;
  let start = from;
  for (let i = from; i < code.length; i++) {
    const c = code[i];
    if (c === '"' || c === "'" || c === "`") {
      for (i++; i < code.length && code[i] !== c; i++) if (code[i] === "\\") i++;
    } else if ("([{".includes(c)) depth++;
    else if (")]}".includes(c) && depth-- === 0) return [...args, code.slice(start, i)].filter((a) => a.trim());
    else if (c === "," && !depth) {
      args.push(code.slice(start, i));
      start = i + 1;
    }
  }
  return null;
}

/**
 * The modules a source file (`code`) loads at idle: the "x" of each `lazyPage(() => import("x")…, { idle: true })`, as
 * written, wherever `idle` stands among its options. Throws on a lazyPage marked idle whose loader is written another
 * way, and on one whose options are not an object literal: either would load at idle without counting against
 * IDLE_TIER_BUDGET. Build time only.
 */
export function idleImports(code: string): string[] {
  const specs: string[] = [];
  for (const m of code.matchAll(/(?<!function\s*)\blazyPage\(/g)) { // each call, not lazyPage's own definition
    const [load, opts] = callArgs(code, m.index + m[0].length) ?? [];
    if (opts === undefined) continue;
    const call = `lazyPage(${load.trim().slice(0, 60)}…)`;
    if (!opts.trim().startsWith("{")) throw new Error(`${call}: write its options as an object literal, so the idle tier's budget sees whether it is idle`);
    if (!/\bidle\b(?!\s*:\s*false\b)/.test(opts)) continue;
    const spec = /^\(\s*\)\s*=>\s*import\(\s*(["'])([^"'`]+)\1\s*\)/.exec(load.trim())?.[2];
    if (!spec) throw new Error(`${call} is idle, but its loader is not \`() => import("…")\`, so the idle tier's budget cannot count it`);
    specs.push(spec);
  }
  return specs;
}

/**
 * What the first screen's chunks (`code`) read of the client catalog (`keys`, each `namespace.name`) that `startup`
 * (src/i18n/startup-namespaces.json, src/i18n/startup-keys.ts) leaves to the rest, as the entries to add, sorted. A
 * key literal ("ns.name", 'ns.name' or `ns.name…) may be completed by a template or a wrapper's suffix, so it reads
 * every key that begins with it: it asks for `ns.name` when any of those is left out, and for the whole namespace
 * when it holds no name ("ns." + x). Those keys could be read before the rest of the catalog is in
 * (src/i18n/index.ts startI18n), so the build fails on any. Build time only.
 */
export function startupGaps(code: string[], keys: Iterable<string>, startup: readonly string[]): string[] {
  const inStartup = startupMatcher(startup);
  const byNamespace = new Map<string, string[]>();
  for (const key of keys) {
    const ns = key.slice(0, key.indexOf("."));
    const list = byNamespace.get(ns);
    if (list) list.push(key);
    else byNamespace.set(ns, [key]);
  }
  const gaps = new Set<string>();
  for (const c of code) {
    for (const [, ns, name] of c.matchAll(/["'`]([a-z0-9][a-z0-9-]*)\.(\w*)/g)) {
      const start = `${ns}.${name}`;
      if (byNamespace.get(ns)?.some((key) => key.startsWith(start) && !inStartup(key))) gaps.add(name ? start : ns);
    }
  }
  // An entry another one already takes ("ns" over "ns.a", "ns.a" over "ns.ab") is left out.
  const covers = (wider: string, entry: string) => wider !== entry && (wider.includes(".") ? entry.startsWith(wider) : entry.startsWith(`${wider}.`));
  return [...gaps].filter((entry) => ![...gaps].some((wider) => covers(wider, entry))).sort();
}

/**
 * The mirror of startupGaps (#23435): the entries of the startup list that hold no key the first screen's chunks
 * (`code`) could read, by the same rule (a key literal reads every key that begins with it), so that the first screen
 * carries their words for nothing: the code that reads them runs only after the rest of the catalog is in. A bare
 * namespace literal ("ns") counts as reading the whole namespace, since code could put a name after it at run time
 * (client keys begin with a literal namespace, src/i18n/key-literals.test.ts, so nothing else can). An entry whose
 * namespace has no key among `keys` (a module's, which loads with its code) is not judged. Build time only.
 */
export function startupSurplus(code: string[], keys: Iterable<string>, startup: readonly string[]): string[] {
  const byNamespace = new Map<string, string[]>();
  for (const key of keys) {
    const ns = key.slice(0, key.indexOf("."));
    const list = byNamespace.get(ns);
    if (list) list.push(key);
    else byNamespace.set(ns, [key]);
  }
  const read = new Set<string>();
  const whole = new Set<string>();
  for (const c of code) {
    for (const [, ns, name] of c.matchAll(/["'`]([a-z0-9][a-z0-9-]*)\.(\w*)/g)) {
      for (const key of byNamespace.get(ns) ?? []) if (key.startsWith(`${ns}.${name}`)) read.add(key);
    }
    for (const [, ns] of c.matchAll(/["'`]([a-z0-9][a-z0-9-]*)["'`]/g)) if (byNamespace.has(ns)) whole.add(ns);
  }
  return startup.filter((entry) => {
    const ns = entry.includes(".") ? entry.slice(0, entry.indexOf(".")) : entry;
    const own = byNamespace.get(ns);
    if (!own || whole.has(ns)) return false;
    const holds = startupMatcher([entry]);
    return !own.some((key) => holds(key) && read.has(key));
  });
}
