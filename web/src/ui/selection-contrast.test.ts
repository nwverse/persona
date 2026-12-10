/// <reference types="node" />
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { contrast, MIN_TEXT_CONTRAST } from "./extension-theme";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS } from "./look";
import { TONES } from "./tone";
import { pageTokens } from "../../page-tokens";

// The selection pair for an always-dark / inverted surface (styles.css): the scheme's --accent-ink fill with the
// page's text, the same proven pair as the blockquote selection. The global --accent-tint fill is a light neutral in
// the light scheme and disappears under a toast's near-white text (#<issue>); these tokens are the fix.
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

  it("wires the shared selection pair to the canonical inverted surfaces", () => {
    expect(css).toContain("--selection-inverted-bg: var(--accent-ink);");
    expect(css).toContain("--selection-inverted-fg: var(--page);");
    // One rule covers the opt-in class, the tooltip token family (toasts/tips/dark menus) and the black media family.
    const block = /:is\(\.selection-inverted,\s*\.bg-tooltip-bg,\s*\[class\*="bg-black"\]\)::selection,[\s\S]*?\{([^}]+)\}/.exec(css);
    expect(block, "the grouped inverted-surface ::selection rule").toBeTruthy();
    expect(block![1]).toMatch(/background-color:\s*var\(--selection-inverted-bg\)/);
    expect(block![1]).toMatch(/color:\s*var\(--selection-inverted-fg\)/);
    // Descendant text is covered too, not only the surface element's own text.
    expect(css).toContain(":is(.selection-inverted, .bg-tooltip-bg, [class*=\"bg-black\"]) :where(*)::selection");
  });
});

// A new bespoke dark surface must not silently bring back the bug. The canonical families are covered by the CSS rule
// above (bg-tooltip-bg and bg-black); a hand-written dark utility/arbitrary hex with light text has to opt in with
// `.selection-inverted`, force its own scheme with `.dark`, or use one of the covered families.
describe("inverted-surface source guard", () => {
  // A hex fill whose first channel starts with 0-3 is dark (e.g. #1f2937, #25272b); covers 3/6/8-digit forms.
  const BESPOKE_DARK = /bg-(?:neutral|zinc|gray|slate|stone)-(?:800|900|950)(?:\/\d+)?|bg-\[#[0-3][0-9a-f]{2,7}\]/i;
  const LIGHT_TEXT = /text-(?:white|tooltip-fg)\b/;
  const COVERED = /selection-inverted|\bdark\b|bg-tooltip-bg|bg-black/;

  function walk(dir: string): string[] {
    const out: string[] = [];
    for (const entry of readdirSync(dir)) {
      const path = join(dir, entry);
      const stat = statSync(path);
      if (stat.isDirectory()) out.push(...walk(path));
      else if (/\.tsx?$/.test(entry) && !/\.(test|spec)\./.test(entry)) out.push(path);
    }
    return out;
  }

  it("no hand-written dark surface pairs light text without the inverted-selection treatment", () => {
    const offenders: string[] = [];
    const srcRoot = fileURLToPath(new URL("../", import.meta.url));
    for (const file of walk(srcRoot)) {
      const src = readFileSync(file, "utf8");
      // Every quoted class list / template literal in the file; a co-located dark fill and light text is the bug shape.
      for (const literal of src.matchAll(/["'`]([^"'`\n]{0,400}bg-[^"'`\n]{0,400})["'`]/g)) {
        const classes = literal[1];
        if (BESPOKE_DARK.test(classes) && LIGHT_TEXT.test(classes) && !COVERED.test(classes)) {
          offenders.push(`${file.replace(/.*\/src\//, "src/")}: ${classes.trim().slice(0, 120)}`);
        }
      }
    }
    expect(offenders).toEqual([]);
  });
});
