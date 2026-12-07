// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { applyContentTheme, validThemeTokens } from "./extension-content-theme";
import type { ThemeTokens } from "../lib/extension-wire";

const colors = {
  light: {
    content: { surface: "#FFF0E0", text: "#231D19", muted_text: "#604838" },
    bubble: { surface: "#F5DFC1", text: "#211D19", muted_text: "#5D4332" },
  },
  dark: {
    content: { surface: "#242426", text: "#F9ECDB", muted_text: "#C2B7AA" },
    bubble: { surface: "#303033", text: "#F6EBDF", muted_text: "#BFB6AB" },
  },
} satisfies NonNullable<ThemeTokens["colors"]>;

const tokens: ThemeTokens = {
  colors, radii: { panel: 6, bubble: 8 }, density: "comfortable", typography: "sans",
  shadow: "none", border_strength: "subtle", bubble_style: "outlined",
};

describe("declarative theme validation", () => {
  it("allows complete tokens, optional pairs and exact integer radius boundaries", () => {
    expect(validThemeTokens(tokens)).toBe(true);
    expect(validThemeTokens({ radii: { panel: 0, bubble: 24 } })).toBe(true);
    expect(validThemeTokens({ colors: {
      light: { content: { surface: "#000000", text: "#FFFFFF" } },
      dark: { content: colors.dark.content, bubble: colors.dark.bubble },
    } })).toBe(true);
  });

  it.each([
    null, [], {}, { position: "fixed" }, { colors: null },
    { colors: { light: colors.light } },
    { colors: { ...colors, light: { content: { surface: "#FFFFFF" } } } },
    { colors: { ...colors, light: { ...colors.light, bubble: null } } },
    { colors: { ...colors, light: { ...colors.light, controls: colors.light.content } } },
    { colors: { ...colors, light: { content: { ...colors.light.content, opacity: 1 } } } },
    { colors: { ...colors, light: { content: { ...colors.light.content, text: "#111" } } } },
    { colors: { ...colors, dark: { content: { ...colors.dark.content, surface: "#00000000" } } } },
    { colors: { ...colors, dark: { content: { ...colors.dark.content, text: "#FFFFFF\n" } } } },
    { radii: { panel: 2 } }, { radii: { panel: 0, bubble: 0, card: 2 } },
    { radii: { panel: -1, bubble: 3 } }, { radii: { panel: 1, bubble: 25 } },
    { radii: { panel: 1.5, bubble: 8 } }, { radii: { panel: 1, bubble: "8" } },
    { shadow: "glow" }, { border_strength: 2 }, { density: "" },
    { typography: "url(custom.woff2)" }, { bubble_style: "transparent" },
  ])("rejects malformed tokens %j as a whole", (value) => {
    expect(validThemeTokens(value)).toBe(false);
  });

  it.each(["light", "dark"] as const)("requires AA for every supplied %s text role", (scheme) => {
    for (const region of ["content", "bubble"] as const) {
      for (const role of ["text", "muted_text"] as const) {
        const pair = colors[scheme][region];
        expect(validThemeTokens({ colors: {
          ...colors,
          [scheme]: { ...colors[scheme], [region]: { ...pair, [role]: pair.surface } },
        } })).toBe(false);
      }
    }
    expect(validThemeTokens({ ...tokens, colors: {
      ...colors, [scheme]: { content: { surface: "#FFFFFF", text: "#777777" } },
    } })).toBe(false);
  });
});

afterEach(() => {
  document.querySelector("style[data-extension-theme-tokens]")?.remove();
  document.documentElement.classList.remove("dark");
  document.body.replaceChildren();
});

function cssFor(el: Element, style: HTMLStyleElement) {
  return [...style.sheet!.cssRules].filter((rule): rule is CSSStyleRule =>
    rule instanceof CSSStyleRule && el.matches(rule.selectorText)).map((rule) => rule.style.cssText).join(" ");
}

function rgb(hex: string) {
  const sample = document.createElement("span");
  sample.style.color = hex;
  return sample.style.color;
}

it("paints the paired surfaces and typography only in ordinary content in both schemes", () => {
  document.body.innerHTML = `<header id="identity">Persona</header>
    <div data-answer><div class="prose-j" id="content"><h4 id="muted">Notes</h4><p>Ordinary text</p></div></div>
    <div data-user-bubble><div data-hit-target id="bubble"><div data-bubble-text>Hello</div></div></div>
    <div data-answer><div class="prose-j" id="mixed"><p id="paragraph">Ordinary text beside the card</p>
      <div data-pending-card><p id="approval-context">Approval</p><button id="allow">Allow</button></div>
    </div></div>
    <div data-user-bubble><div data-hit-target id="mixed-bubble"><div id="quote"><button>Open quote</button></div><div data-bubble-text id="mixed-words">Reply</div></div></div>
    <button id="recovery">Enter Safe UI</button>`;

  const cleanup = applyContentTheme(tokens);
  const style = document.querySelector<HTMLStyleElement>("style[data-extension-theme-tokens]")!;
  const css = (id: string) => cssFor(document.getElementById(id)!, style).toLowerCase();
  for (const scheme of ["light", "dark"] as const) {
    document.documentElement.classList.toggle("dark", scheme === "dark");
    expect(css("content")).toContain(rgb(colors[scheme].content.surface));
    expect(css("content")).toContain(rgb(colors[scheme].content.text));
    expect(css("content")).toContain("border-radius: 6px");
    expect(css("content")).toContain("font-family: var(--font-sans)");
    expect(css("content")).toContain("padding:");
    expect(css("muted")).toContain(rgb(colors[scheme].content.muted_text));
    for (const id of ["bubble", "mixed-words"]) {
      expect(css(id)).toContain(rgb(colors[scheme].bubble.surface));
      expect(css(id)).toContain(rgb(colors[scheme].bubble.text));
      expect(css(id)).toContain("border-radius: 8px");
      expect(css(id)).toContain("inset ");
    }
    for (const id of ["identity", "allow", "approval-context", "mixed", "paragraph", "mixed-bubble", "quote", "recovery"]) {
      expect(css(id), id).toBe("");
    }
  }

  cleanup?.();
  expect(document.querySelector("style[data-extension-theme-tokens]")).toBeNull();
  expect(document.documentElement.getAttribute("style")).toBeNull();
});

const inlineCode = '<code id="inline-code" data-copy-code role="button" tabindex="0">draft</code>';
const pathLink = '<a id="file-link" class="path-link" href="/file"><code><span class="path-link-start"><svg class="path-link-glyph" aria-hidden="true"><path/></svg>n</span>otes.md</code></a>';
const toolIcon = '<svg aria-hidden="true"><g><rect/><path/></g></svg>';
const blocks = `<blockquote id="quote-block" data-reply-quote>
    <div><p id="quote-text">Keep a copy.</p></div>
    <button type="button" data-quote-copy>${toolIcon}</button><svg class="quote-mark" aria-hidden="true"><path/></svg>
    <button type="button" data-quote-fold aria-expanded="false">${toolIcon}</button>
  </blockquote>
  <div id="fence" class="code-block" data-code-block>
    <div data-code-head><div data-code-bar><span>text</span><div>
      <button type="button" data-code-copy>${toolIcon} Copy</button><button type="button" data-code-wrap aria-pressed="false">${toolIcon} Wrap</button>
    </div></div><div data-code-notice></div></div>
    <pre id="pre"><code id="fenced-code"><span>draft</span></code></pre>
  </div>
  <div class="md-table"><table id="table"><thead><tr><th id="th">Name</th></tr></thead>
    <tbody><tr><td id="td">Draft</td></tr></tbody></table>
    <span data-table-copy id="table-copy"><button type="button">${toolIcon}</button></span>
  </div>`;

it.each([["inline code and a file link", ""], ["Markdown blocks and toolbars", blocks]])(
  "uses one content surface with %s", (_, extra) => {
    document.body.innerHTML = `<div data-answer><div class="prose-j" id="reply">
      <h2 id="heading">Print review</h2><p id="intro">Check ${inlineCode} in ${pathLink}.</p>
      <ul id="list"><li>Save the notes.</li></ul>${extra}
    </div></div>`;
    const cleanup = applyContentTheme(tokens);
    const style = document.querySelector<HTMLStyleElement>("style[data-extension-theme-tokens]")!;
    const css = (id: string) => cssFor(document.getElementById(id)!, style);
    for (const scheme of ["light", "dark"] as const) {
      document.documentElement.classList.toggle("dark", scheme === "dark");
      const pair = colors[scheme].content;
      expect(css("reply")).toContain(`background-color: ${rgb(pair.surface)}`);
      expect(css("intro")).toBe("");
      expect(css("heading")).toBe("");
      expect(css("list")).toBe("");
      expect(css("inline-code")).toContain(`color: ${rgb(pair.muted_text)}`);
      expect(css("file-link")).toContain(`color: ${rgb(pair.text)}`);
      if (extra) {
        expect(css("quote-block")).toContain(`color: ${rgb(pair.muted_text)}`);
        expect(css("quote-text")).toBe("");
        expect(css("fence")).toContain("box-shadow: none");
        expect(css("pre")).toContain("color: var(--ink)");
        expect(css("fenced-code")).toBe("");
        expect(css("table")).toContain("box-shadow: none");
        expect(css("th")).toContain(`color: ${rgb(pair.muted_text)}`);
        expect(css("table-copy")).toContain(rgb(pair.surface));
      }
    }
    cleanup?.();
  },
);

it.each([
  '<div data-pending-card><p>Approve this action?</p><button type="button">Allow</button></div>',
  '<div data-card><p>Choose how to continue</p><button type="button">Continue</button></div>',
  '<div class="card-ui" data-assistant-card><div class="prose-j"><h4>Card details</h4><p><a href="/detail">Details</a></p></div><button type="button">Open</button></div>',
  '<span role="img" aria-label="Identity">Persona</span>',
  '<blockquote data-reply-quote><div><p><button type="button">Retry</button></p></div></blockquote>',
  blocks.replace(" Wrap</button>", ' Wrap</button><button type="button" data-put-in-terminal>Put in terminal</button>'),
  '<span role="button">Custom control</span>',
  '<code role="button">Unrecognized code control</code>',
  '<span><svg aria-hidden="true"><path/></svg></span>',
  '<span contenteditable="true">Edit</span>',
])("leaves the entire mixed reply at its built-in appearance with %s", (control) => {
  document.body.innerHTML = `<div data-answer><div class="prose-j" id="reply">
    <h2>Print review</h2><p>Keep the notes with ${pathLink}.</p>${control}<p>Then continue.</p>
  </div></div>`;
  const cleanup = applyContentTheme(tokens);
  const style = document.querySelector<HTMLStyleElement>("style[data-extension-theme-tokens]")!;
  for (const el of document.querySelectorAll("#reply, #reply *")) {
    expect(cssFor(el, style), el.outerHTML).toBe("");
  }
  cleanup?.();
});

it("themes the user's bubble around inline code and a file link", () => {
  document.body.innerHTML = `<div data-user-bubble><div data-hit-target id="bubble">
    <div data-bubble-text id="words">Open ${inlineCode} in ${pathLink}.</div>
  </div></div>`;
  const cleanup = applyContentTheme(tokens);
  const style = document.querySelector<HTMLStyleElement>("style[data-extension-theme-tokens]")!;
  const css = (id: string) => cssFor(document.getElementById(id)!, style);
  for (const scheme of ["light", "dark"] as const) {
    document.documentElement.classList.toggle("dark", scheme === "dark");
    const pair = colors[scheme].bubble;
    expect(css("bubble")).toContain(`background-color: ${rgb(pair.surface)}`);
    expect(css("words")).toBe("");
    expect(css("inline-code")).toContain(`color: ${rgb(pair.muted_text)}`);
    expect(css("file-link")).toContain(`color: ${rgb(pair.text)}`);
  }
  cleanup?.();
});

it("keeps the built-in bubble colors in a scheme that only supplies content colors", () => {
  const cleanup = applyContentTheme({ colors: { ...colors, dark: { content: colors.dark.content } } });
  document.body.innerHTML = '<div data-user-bubble><div data-hit-target id="bubble"><div data-bubble-text>Message</div></div></div>';
  const style = document.querySelector<HTMLStyleElement>("style[data-extension-theme-tokens]")!;
  expect(cssFor(document.getElementById("bubble")!, style)).toContain(rgb(colors.light.bubble.surface));
  document.documentElement.classList.add("dark");
  expect(cssFor(document.getElementById("bubble")!, style)).not.toContain("background");
  cleanup?.();
});
