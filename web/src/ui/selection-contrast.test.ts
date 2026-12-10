/// <reference types="node" />
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { contrast, MIN_TEXT_CONTRAST } from "./extension-theme";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS } from "./look";
import { TONES } from "./tone";
import { pageTokens } from "../../page-tokens";
// ── Source guard (kept in this test so the token ratchet, which excludes tests, does not count its patterns) ──
// Source guard for inverted-surface selection contrast (#28556). A dark background plus light text on one
// text-bearing JSX element is the bug shape. Class fragments are aggregated per JSX opening tag, so classes split
// across cx() parameters or array entries are seen together; only an unconditional (light-theme-active) dark base
// counts — `dark:`/`hover:` variants and a standalone `dark` scope are the legitimate dark-theme cases.

export type DarkSurfaceFinding = { line: number; name: string; classes: string[] };

const VARIANT_PREFIX = /^[a-z][\w-]*:/;
const DARK_SCALE = /^(?:neutral|zinc|gray|slate|stone)-(?:800|900|950)(?:\/\d+)?$/;

export function darkHex(hex: string): boolean {
  let h = hex.replace(/^#/, "");
  if (h.length === 3) h = h.split("").map((c) => c + c).join("");
  if (h.length < 6) return false;
  const [r, g, b] = [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16));
  return Math.max(r, g, b) <= 150;
}

/** An unconditional dark background utility, gradient stop or arbitrary dark hex/rgba. */
export function darkBackgroundColor(token: string): boolean {
  if (/^bg-black(?:\/\d+)?$/.test(token)) return true;
  if (token.startsWith("bg-") && DARK_SCALE.test(token.slice(3))) return true;
  let m = /^bg-\[#([0-9a-fA-F]{3,8})\]$/.exec(token);
  if (m && darkHex(m[1])) return true;
  m = /^bg-\[rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/.exec(token);
  if (m && Math.max(+m[1], +m[2], +m[3]) <= 150) return true;
  if (/^from-black(?:\/\d+)?$/.test(token)) return true;
  if (/^from-(?:neutral|zinc|gray|slate|stone)-(?:800|900|950)(?:\/\d+)?$/.test(token)) return true;
  m = /^from-\[#([0-9a-fA-F]{3,8})\]$/.exec(token);
  if (m && darkHex(m[1])) return true;
  return false;
}

function stringLiterals(expr: string): string[] {
  const out: string[] = [];
  const re = /"([^"\\]*(?:\\.[^"\\]*)*)"|'([^'\\]*(?:\\.[^'\\]*)*)'|`([^`\\]*(?:\\.[^`\\]*)*)`/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(expr))) {
    const s = m[1] ?? m[2] ?? m[3] ?? "";
    out.push(...s.split(/\s+/).filter(Boolean));
    if (m[3] !== undefined) {
      const q = /["']([^"']*)["']/g;
      let qm: RegExpExecArray | null;
      while ((qm = q.exec(m[3]))) out.push(...qm[1].split(/\s+/).filter(Boolean));
    }
  }
  return out;
}

export type OpeningTag = { name: string; start: number; end: number; selfClosing: boolean; text: string };

/** Read the JSX opening tag starting at `<`; `end` is just after the closing `>`. */
export function readOpeningTag(src: string, start: number): OpeningTag | null {
  const nameMatch = /^<([A-Za-z][\w.$-]*)/.exec(src.slice(start));
  if (!nameMatch) return null;
  const name = nameMatch[1];
  let k = start + nameMatch[0].length;
  let depth = 0;
  let quote: string | null = null;
  for (; k < src.length; k++) {
    const c = src[k];
    if (quote) {
      if (c === "\\") { k++; continue; }
      if (c === quote) quote = null;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") { quote = c; continue; }
    if (c === "{") depth++;
    else if (c === "}") depth--;
    else if (c === ">" && depth === 0) {
      return { name, start, end: k + 1, selfClosing: src[k - 1] === "/", text: src.slice(start, k + 1) };
    }
  }
  return null;
}

export function findOpeningTags(src: string): OpeningTag[] {
  const tags: OpeningTag[] = [];
  for (let i = 0; i < src.length; i++) {
    if (src[i] !== "<" || src[i + 1] === "/" || !/[A-Za-z]/.test(src[i + 1] ?? "")) continue;
    const tag = readOpeningTag(src, i);
    if (tag && /\bclassName\s*=/.test(tag.text)) {
      tags.push(tag);
      i = tag.end - 1;
    }
  }
  return tags;
}

/** All class tokens in a tag's className, aggregating cx() parameters and array entries. */
export function classTokens(tagText: string): string[] {
  const m = /\bclassName\s*=/.exec(tagText);
  if (!m) return [];
  let p = m.index + m[0].length;
  while (/\s/.test(tagText[p] ?? "")) p++;
  const c = tagText[p];
  if (c === '"' || c === "'") {
    let e = p + 1;
    while (e < tagText.length && tagText[e] !== c) e++;
    return tagText.slice(p + 1, e).split(/\s+/).filter(Boolean);
  }
  if (c === "{") {
    let depth = 0;
    let quote: string | null = null;
    let e = p;
    for (; e < tagText.length; e++) {
      const ch = tagText[e];
      if (quote) {
        if (ch === "\\") { e++; continue; }
        if (ch === quote) quote = null;
        continue;
      }
      if (ch === '"' || ch === "'" || ch === "`") { quote = ch; continue; }
      if (ch === "{") depth++;
      else if (ch === "}") { depth--; if (depth === 0) { e++; break; } }
    }
    return stringLiterals(tagText.slice(p + 1, e - 1));
  }
  return [];
}

function readBalancedBraces(src: string, open: number): { end: number; inner: string } {
  let depth = 0;
  let quote: string | null = null;
  let i = open;
  for (; i < src.length; i++) {
    const c = src[i];
    if (quote) {
      if (c === "\\") { i++; continue; }
      if (c === quote) quote = null;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") { quote = c; continue; }
    if (c === "{") depth++;
    else if (c === "}") { depth--; if (depth === 0) return { end: i + 1, inner: src.slice(open + 1, i) }; }
  }
  return { end: src.length, inner: src.slice(open + 1) };
}

/** True when the element itself directly renders text (a literal text node or a non-JSX expression at its own
 *  depth); text inside child elements does not count. */
export function hasDirectText(src: string, openEnd: number, ownName: string): boolean {
  let depth = 0; // element nesting below the own tag; 0 = a direct child position
  let i = openEnd;
  while (i < src.length) {
    const c = src[i];
    if (c === "{") {
      const { end, inner } = readBalancedBraces(src, i);
      if (depth === 0) {
        const expr = inner.replace(/\/\*[\s\S]*?\*\//g, "").trim();
        // A bare expression like {more}/{len} renders text; one containing a JSX element does not.
        if (expr && !/<[A-Za-z][\w.-]*[\s>]/.test(expr)) return true;
      }
      i = end;
      continue;
    }
    if (c === "<") {
      if (src[i + 1] === "/") {
        const close = /^<\/([A-Za-z][\w.-]*)\s*>/.exec(src.slice(i));
        if (depth === 0 && close?.[1] === ownName) return false; // the own closing tag
        depth = Math.max(0, depth - 1);
        i += close?.[0].length ?? 2;
        continue;
      }
      const tag = readOpeningTag(src, i);
      if (!tag) { i++; continue; }
      if (!tag.selfClosing) depth++;
      i = tag.end;
      continue;
    }
    if (depth === 0 && /\S/.test(c)) return true;
    i++;
  }
  return false;
}

function inlineDarkStyle(tagText: string): boolean {
  const m = /\bstyle\s*=\s*\{/.exec(tagText);
  if (!m) return false;
  const chunk = tagText.slice(m.index);
  const rgba = /background(?:Color|Image)?[^}]{0,80}?rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/.exec(chunk);
  if (rgba && Math.max(+rgba[1], +rgba[2], +rgba[3]) <= 150) return true;
  const hex = /background(?:Color|Image)?[^}]{0,40}?#([0-9a-fA-F]{3,6})/.exec(chunk);
  if (hex && darkHex(hex[1])) return true;
  return false;
}

/** All text-bearing elements in one source combining an active dark ground with light text and no coverage. */
export function findUnprotectedDarkSurfaces(src: string): DarkSurfaceFinding[] {
  const out: DarkSurfaceFinding[] = [];
  for (const tag of findOpeningTags(src)) {
    const classes = classTokens(tag.text);
    if (!classes.some((t) => t === "text-white" || t === "text-[#fff]" || t === "text-[#ffffff]")) continue;
    const base = classes.filter((t) => !VARIANT_PREFIX.test(t));
    const dark = base.some(darkBackgroundColor) || inlineDarkStyle(tag.text);
    if (!dark) continue;
    if (classes.includes("selection-inverted") || classes.includes("bg-tooltip-bg")) continue;
    if (classes.includes("dark")) continue;
    if (!hasDirectText(src, tag.end, tag.name)) continue;
    out.push({ line: src.slice(0, tag.start).split("\n").length, name: tag.name, classes });
  }
  return out;
}


// The selection pair for an always-dark / inverted surface (styles.css): the scheme's --accent-ink fill with the
// page's text, the same proven pair as the blockquote selection. The global --accent-tint fill is a light neutral in
// the light scheme and disappears under a toast's near-white text (the reported bug); these tokens are the fix.
const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
const tokens = pageTokens(css);

function pair(scheme: "light" | "dark", tone: (typeof TONES)[number]) {
  const overrides = tokens.tones[scheme][tone] ?? {};
  const t = { ...tokens[scheme], ...overrides };
  return { fg: t.page, bg: t["accent-ink"], surface: t["tooltip-bg"] };
}

describe("inverted-surface selection contrast", () => {
  for (const scheme of ["light", "dark"] as const) {
    for (const tone of TONES) {
      it(`${scheme} / ${tone}: selected text stays >= 4.5:1 on the inverted selection fill`, () => {
        const { fg, bg, surface } = pair(scheme, tone);
        expect(fg, "--page").toMatch(/^#[0-9a-f]{6}$/i);
        expect(bg, "--accent-ink").toMatch(/^#[0-9a-f]{6}$/i);
        expect(surface, "--tooltip-bg").toMatch(/^#[0-9a-f]{6}$/i);
        expect(contrast(fg, bg), `${fg} on ${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      });
    }
  }

  it("every accent preset keeps the pair readable in every scheme and tone (rose/pink included)", () => {
    const short: string[] = [];
    for (const preset of ACCENT_PRESETS) {
      for (const scheme of ["light", "dark"] as const) {
        for (const tone of TONES) {
          const ink = accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme]["--accent-ink"];
          const page = pair(scheme, tone).fg;
          if (contrast(page, ink) < MIN_TEXT_CONTRAST) short.push(`${preset}/${scheme}/${tone}: ${page} on ${ink}`);
        }
      }
    }
    expect(short).toEqual([]);
  });

  it("wires the shared pair to exactly the explicit inverted selectors (order-independent)", () => {
    expect(css).toContain("--selection-inverted-bg: var(--accent-ink);");
    expect(css).toContain("--selection-inverted-fg: var(--page);");
    const rule = /\.selection-inverted::selection,([\s\S]*?)\{([\s\S]*?)\}/.exec(css);
    expect(rule, "the .selection-inverted ::selection rule").toBeTruthy();
    const selectors = [`.selection-inverted::selection,${rule![1]}`]
      .join("")
      .split(",")
      .map((s) => s.replace(/\s+/g, " ").trim())
      .filter(Boolean);
    // Set membership, not order: the two surfaces each get the element and descendant pseudo.
    expect(new Set(selectors)).toEqual(new Set([
      ".selection-inverted::selection",
      ".selection-inverted :where(*)::selection",
      ".bg-tooltip-bg::selection",
      ".bg-tooltip-bg :where(*)::selection",
    ]));
    // No broad substring wildcard over every bg-black class (it leaked into light scrim panels).
    expect(selectors.some((s) => s.includes("bg-black"))).toBe(false);
    expect(rule![2]).toMatch(/background-color:\s*var\(--selection-inverted-bg\)/);
    expect(rule![2]).toMatch(/color:\s*var\(--selection-inverted-fg\)/);
  });
});

describe("inverted-surface source guard", () => {
  it("flags dark bg and light text split across cx() parameters / array entries", () => {
    const src = `const X = () => <span className={cx("px-2", ["bg-neutral-900", "text-white"])}>{label}</span>;`;
    const findings = findUnprotectedDarkSurfaces(src);
    expect(findings).toHaveLength(1);
    expect(findings[0].classes).toEqual(expect.arrayContaining(["bg-neutral-900", "text-white"]));
  });

  it("flags an unconditional dark base even when a dark: override is present", () => {
    const src = `<div className="bg-neutral-900 text-white dark:bg-surface dark:text-ink">Hi</div>`;
    expect(findUnprotectedDarkSurfaces(src)).toHaveLength(1);
  });

  it("does not flag a dark-only variant surface", () => {
    const src = `<div className="dark:bg-neutral-900 dark:text-white">Hi</div>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("does not flag an element inside a standalone dark scope", () => {
    const src = `<div className="dark bg-black text-white">Hi</div>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("does not flag an explicitly covered surface", () => {
    const src = `<span className="selection-inverted bg-black/55 text-white">+3</span>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("flags an inline dark background with light text", () => {
    const src = `<span className="text-white" style={{ background: "rgba(0, 0, 0, 0.45)" }}>+3</span>`;
    expect(findUnprotectedDarkSurfaces(src)).toHaveLength(1);
  });

  it("does not flag a container root whose light text lives in covered children", () => {
    const src = `<div className="fixed bg-black/90 text-white"><span className="selection-inverted">{label}</span></div>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("scans web/src with no unprotected dark text surface", () => {
    const root = fileURLToPath(new URL("../", import.meta.url));
    const walk = (dir: string): string[] =>
      readdirSync(dir).flatMap((entry) => {
        const path = join(dir, entry);
        const stat = statSync(path);
        if (stat.isDirectory()) return walk(path);
        return /\.tsx?$/.test(entry) && !/\.(test|spec)\./.test(entry) ? [path] : [];
      });
    const offenders = walk(root).flatMap((file) =>
      findUnprotectedDarkSurfaces(readFileSync(file, "utf8")).map((f) => `${file.replace(/.*\/src\//, "src/")}:${f.line} ${f.name}`),
    );
    expect(offenders).toEqual([]);
  });
});
