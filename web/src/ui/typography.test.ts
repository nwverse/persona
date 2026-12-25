// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { parse } from "postcss";
import { expect, it } from "vitest";

const css = parse(readFileSync("src/styles.css", "utf8"));
const mono = [".font-mono", "code", "pre", "kbd", "samp", ".state-tally > span"];

function properties(selector: string) {
  const values: Record<string, string> = {};
  css.walkRules(rule => {
    if (rule.selectors.includes(selector)) rule.walkDecls(decl => { values[decl.prop] = decl.value; });
  });
  return values;
}

it("keeps Inter variants out of code and preserves tabular digits", () => {
  expect(properties("body")).toMatchObject({
    "font-optical-sizing": "auto",
    "font-kerning": "normal",
    "font-feature-settings": '"cv02", "cv03", "cv04", "cv05", "cv11"',
  });
  expect(properties("body")["text-rendering"]).toBeUndefined();
  for (const selector of mono) {
    expect(properties(selector)["font-feature-settings"]).toBe('"liga" 0, "calt" 0');
  }
  expect(properties(".state-tally > span")["font-variant-numeric"]).toBe("tabular-nums");
});

it("lets tracking utilities override the default monospace spacing", () => {
  for (const selector of mono) {
    expect(properties(selector)["letter-spacing"]).toBe("normal");
    css.walkRules(rule => {
      if (!rule.selectors.includes(selector)) return;
      rule.walkDecls("letter-spacing", () => {
        expect(rule.parent).toMatchObject({ type: "atrule", name: "layer", params: "components" });
      });
    });
  }
});

it("relaxes tracking and leading from the largest prose heading to body copy", () => {
  const steps = [" h1", " h2", " h3", " h4", ""].map(suffix => {
    const rule = properties(".prose-j" + suffix);
    return [rule["letter-spacing"], rule["line-height"]];
  });
  expect(steps).toEqual([["-.025em", "1.2"], ["-.02em", "1.25"], ["-.015em", "1.3"], ["-.01em", "1.35"], ["-.01em", "1.7"]]);
});

it("measures prose without constraining the ancestors of wide blocks", () => {
  const host = document.createElement("div");
  const blocks = [
    '<div class="code-block"></div>', "<pre></pre>", '<div class="md-table"></div>', '<div class="md-table-wrap"></div>',
    "<table></table>", '<div class="katex-display"></div>', "<img>", '<div class="card-ui"></div>',
  ];
  host.innerHTML = `<div class="prose-j"><h1></h1><blockquote><p></p></blockquote><ul><li></li>
    ${blocks.map(block => `<li><ol><li><blockquote>${block}</blockquote></li></ol></li>`).join("")}
    </ul><div class="card-ui"><p></p></div></div>
    <div class="prose-j prose-compact"><p></p></div>
    <div data-export-sheet><div class="prose-j"><p></p></div></div>
    <div data-work-detail><div class="prose-j"><p></p></div></div>`;
  const measured: string[] = [];
  css.walkDecls("max-width", decl => {
    const rule = decl.parent;
    if (decl.value !== "65ch" || rule?.type !== "rule" || rule.parent?.type !== "rule") return;
    const selector = rule.selector.replace("&", rule.parent.selector);
    measured.push(...Array.from(host.querySelectorAll(selector), el => el.tagName));
  });
  expect(measured).toEqual(["H1", "BLOCKQUOTE", "P", "LI"]);
  expect(properties("&:is(h1, h2, h3, h4)")["text-wrap"]).toBe("balance");
  expect(properties("&:is(p, li, blockquote)")["text-wrap"]).toBe("pretty");
  expect(properties(".prose-j")["max-width"]).toBe("100%");
  expect(properties(".prose-j table")["overflow-x"]).toBe("auto");
});

it("keeps the more specific first-child reset and later compact overrides", () => {
  const margins = ["1.5em 0 .45em", "1.4em 0 .4em", "1.2em 0 .35em", "1.15em 0 .25em"];
  const compact = ".prose-compact :is(p, ul, ol, blockquote, pre, table, h1, h2, h3, h4, h5, h6)";
  const order: string[] = [];
  css.walkRules(rule => { order.push(rule.selector); });
  margins.forEach((margin, i) => {
    const heading = `.prose-j h${i + 1}`;
    expect(properties(heading).margin).toBe(margin);
    expect(order.indexOf(heading)).toBeLessThan(order.indexOf(compact));
  });
  expect(properties(".prose-j > :first-child")["margin-top"]).toBe("0");
  expect(properties(compact).margin).toBe(".2em 0");
  expect(properties(".prose-compact :is(h1, h2, h3, h4, h5, h6)")["line-height"]).toBe("inherit");
});

it("sizes only inline code optically", () => {
  expect(properties(".prose-j code")["font-size"]).toBe(".88em");
  expect(properties(".prose-j pre code")["font-size"]).toBe("inherit");
});
