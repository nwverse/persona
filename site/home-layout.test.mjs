import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";

function stylesheet(html) {
  const styles = [...html.matchAll(/<style\b[^>]*>([\s\S]*?)<\/style>/g)].map((match) => match[1]).join("\n");
  return styles.replace(/\/\*[\s\S]*?\*\//g, "");
}

function selectors(html) {
  return [...stylesheet(html).matchAll(/([^{}]+)\{/g)].flatMap((match) => match[1].split(",").map((selector) => selector.trim()));
}

for (const page of ["index.html", "en/index.html"]) {
  test(`${page}: demo message styles cannot match a platform download tile`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    assert.ok(html.includes('add(TASK, \'mine\')'), "the demo still uses the shared class name checked here");
    assert.ok(html.includes('tile.classList.add("mine")'), "the detected platform tile still uses the shared class name checked here");
    assert.ok(!selectors(html).includes(".mine"),
      "a bare .mine rule meant for the demo bubble also applies max-width and align-self to .dl-tile.mine");
  });

  test(`${page}: two buttons at the end of a getting-started card do not touch`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    const start = html.match(/<section\b[^>]*\bid="start"[\s\S]*?<\/section>/)?.[0] ?? "";
    assert.ok((start.match(/<a class="btn\b/g) ?? []).length >= 2, "the getting-started cards still end in the .btn links checked here");
    const outsideRows = start.replace(/<div class="path-actions">[\s\S]*?<\/div>/g, "");
    assert.doesNotMatch(outsideRows, /<\/a>\s*<a class="btn\b/,
      ".path is a column without a gap, so two buttons placed straight under it touch; put them in a .path-actions row");
    const row = stylesheet(html).match(/\.path-actions\{([^}]*)\}/)?.[1] ?? "";
    assert.match(row, /(?:^|;)gap:[1-9]/, "the .path-actions row keeps its buttons apart");
  });
}
