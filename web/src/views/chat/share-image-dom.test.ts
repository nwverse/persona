// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { buildSharePlainText, extractCleanRangeText, extractMaskOnceFragments, processShareCardDom } from "./share-image-dom";

const BASE_OPTS = {
  mode: "off" as const,
  categories: { secrets: true, pii: true, networkPaths: true },
  customTerms: [],
  manualTerms: [],
  exemptIds: new Set<string>(),
  tooltips: { exempt: "", redact: "", solid: "", mosaic: "", highlight: "" },
  highlights: [],
};

describe("share-image-dom dedupeSvgIds", () => {
  it("renames root SVG IDs, quoted url() refs, aria IDREFs, and embedded <style> selectors without touching hex colors", () => {
    const root = document.createElement("div");
    root.innerHTML = `
      <div data-export-block>
        <svg id="mermaid-1" aria-labelledby="title-1 desc-1" aria-describedby="desc-1 external-id">
          <title id="title-1">Flow</title>
          <desc id="desc-1">Diagram</desc>
          <style>
            /* keep #mermaid-1 comment intact */
            #mermaid-1 .node rect { fill: #abc; stroke: url("#grad-1"); content: "#mermaid-1"; }
            #abc { fill: #abc; filter: url( '#flt-1' ); }
            @media (prefers-color-scheme: dark) {
              #mermaid-1 .edge { marker-end: url('#arrow-1'); }
            }
          </style>
          <defs>
            <linearGradient id="grad-1"></linearGradient>
            <filter id="flt-1"></filter>
            <marker id="arrow-1"></marker>
            <clipPath id="clip-1"></clipPath>
            <linearGradient id="abc"></linearGradient>
          </defs>
          <g id="node-1"></g>
          <rect id="box" style="fill: url('#grad-1')" clip-path='url("#clip-1")' />
          <use id="u1" href="#node-1" />
          <use id="u2" xlink:href="#node-1" />
        </svg>
      </div>
    `;

    processShareCardDom(root, BASE_OPTS);

    const svg = root.querySelector("svg")!;
    expect(svg.getAttribute("id")).toBe("mermaid-1-pv0");
    expect(svg.getAttribute("aria-labelledby")).toBe("title-1-pv0 desc-1-pv0");
    expect(svg.getAttribute("aria-describedby")).toBe("desc-1-pv0 external-id");
    expect(svg.querySelector("title")!.getAttribute("id")).toBe("title-1-pv0");
    expect(svg.querySelector("desc")!.getAttribute("id")).toBe("desc-1-pv0");

    const rect = svg.querySelector("rect")!;
    expect(rect.getAttribute("style")).toBe("fill: url('#grad-1-pv0')");
    expect(rect.getAttribute("clip-path")).toBe('url("#clip-1-pv0")');

    const uses = svg.querySelectorAll("use");
    expect(uses[0]!.getAttribute("href")).toBe("#node-1-pv0");
    expect(uses[1]!.getAttribute("xlink:href")).toBe("#node-1-pv0");

    const css = svg.querySelector("style")!.textContent ?? "";
    expect(css).toContain("/* keep #mermaid-1 comment intact */");
    expect(css).toContain("#mermaid-1-pv0 .node rect");
    expect(css).toContain('stroke: url("#grad-1-pv0")');
    expect(css).toContain('content: "#mermaid-1"');
    expect(css).toContain("#abc-pv0 { fill: #abc; filter: url('#flt-1-pv0'); }");
    expect(css).toContain("#mermaid-1-pv0 .edge { marker-end: url('#arrow-1-pv0'); }");
  });

  it("deduplicates nested <svg> subtrees exactly once so outer references stay intact", () => {
    const root = document.createElement("div");
    root.innerHTML = `
      <div data-export-block>
        <svg id="outer">
          <use href="#inner-shape" />
          <svg id="inner">
            <defs><clipPath id="inner-clip"></clipPath></defs>
            <path id="inner-shape" clip-path="url(#inner-clip)" />
          </svg>
        </svg>
        <svg id="second">
          <g id="g1"></g>
        </svg>
      </div>
    `;

    processShareCardDom(root, BASE_OPTS);

    const svgs = root.querySelectorAll("svg");
    expect(svgs[0]!.getAttribute("id")).toBe("outer-pv0");
    expect(svgs[1]!.getAttribute("id")).toBe("inner-pv0");
    expect(svgs[2]!.getAttribute("id")).toBe("second-pv1");

    const innerShape = svgs[1]!.querySelector("path")!;
    expect(innerShape.getAttribute("id")).toBe("inner-shape-pv0");
    expect(innerShape.getAttribute("clip-path")).toBe("url(#inner-clip-pv0)");
    expect(svgs[0]!.querySelector("use")!.getAttribute("href")).toBe("#inner-shape-pv0");
    expect(svgs[2]!.querySelector("g")!.getAttribute("id")).toBe("g1-pv1");
  });
});

describe("share-image-dom person pills", () => {
  it("neutralizes <button data-person-pill> to static <span>, does not annotate pill avatar <img> as a removable block, and supports redaction and highlighting without touching monogram decor", () => {
    const root = document.createElement("div");
    root.innerHTML = `
      <div data-export-block data-export-block-key="msg:1" data-export-block-role="assistant" data-export-block-author="Persona">
        <div data-share-body-root="">
          <div class="prose-j">
            <p>
              Approved (
              <button type="button" data-person-pill="" aria-haspopup="dialog" aria-expanded="false" class="person-pill">
                <img src="/api/v1/avatars/larkx/YWxpY2U?size=32&amp;sig=tok" alt="" width="16" height="16" class="person-pill-avatar">
                <span class="person-pill-name">Alice Chen</span>
              </button>,
              <button type="button" data-person-pill="" aria-haspopup="dialog" aria-expanded="false" class="person-pill">
                <span aria-hidden="true" data-person-mono="green" class="person-pill-avatar person-pill-mono">B</span>
                <span class="person-pill-name">Bob Lin</span>
              </button>
              )
            </p>
            <img src="/api/v1/files/chart.png" alt="Chart">
          </div>
        </div>
      </div>
    `;

    const stats = processShareCardDom(root, {
      ...BASE_OPTS,
      mode: "redact",
      customTerms: ["Bob Lin"],
      highlights: [{ text: "Alice Chen", color: "amber", style: "fill" }],
    });

    // Interactive buttons are converted to non-interactive <span> pills.
    expect(root.querySelector("button[data-person-pill]")).toBeNull();
    const pills = root.querySelectorAll<HTMLElement>("span[data-person-pill]");
    expect(pills).toHaveLength(2);
    expect(pills[0]!.hasAttribute("aria-haspopup")).toBe(false);

    // Avatar <img> inside a pill is NOT marked as an independent removable block; standalone content <img> still is.
    const pillImg = pills[0]!.querySelector<HTMLImageElement>("img")!;
    expect(pillImg.dataset.shareBlockId).toBeUndefined();
    expect(pillImg.getAttribute("src")).toContain("/api/v1/avatars/larkx/YWxpY2U");
    const standaloneImg = root.querySelector<HTMLImageElement>('img[alt="Chart"]')!;
    expect(standaloneImg.dataset.shareBlockId).toBeTruthy();

    // Custom redaction redacts Bob Lin's display name without corrupting the aria-hidden monogram initial.
    expect(stats.counts.custom).toBe(1);
    expect(pills[1]!.querySelector(".person-pill-mono")?.textContent).toBe("B");
    expect(pills[1]!.querySelector("[data-redact-id]")?.textContent).toBe("[redacted]");

    // Highlight wraps Alice Chen inside the pill cleanly.
    expect(pills[0]!.querySelector(".quote-hl")?.textContent).toBe("Alice Chen");

    // Plain text assembly skips decorative monogram initials while keeping display names and applying redaction.
    const plain = buildSharePlainText({
      heading: false,
      messages: [],
      anonSender: false,
      speakerLabels: { user: "User", assistant: "Persona" },
      redactOptions: {
        mode: "redact",
        categories: { secrets: true, pii: true, networkPaths: true, custom: true },
        customTerms: ["Bob Lin"],
      },
      deletedRoot: (() => {
        const clean = document.createElement("div");
        clean.innerHTML = `
          <div data-export-block data-export-block-key="msg:1" data-export-block-role="assistant" data-export-block-author="Persona">
            <div data-share-body-root="">
              <div class="prose-j">
                <p>Approved (<span data-person-pill="" class="person-pill"><img src="/api/v1/avatars/larkx/a"><span class="person-pill-name">Alice Chen</span></span>, <span data-person-pill="" class="person-pill"><span aria-hidden="true" class="person-pill-mono">B</span><span class="person-pill-name">Bob Lin</span></span>)</p>
              </div>
            </div>
          </div>
        `;
        return clean;
      })(),
    });
    expect(plain).toBe("Persona:\nApproved (Alice Chen, [redacted])");
    expect(plain).not.toContain("BBob");
  });

  it("extractMaskOnceFragments and extractCleanRangeText ignore decorative aria-hidden monogram badges inside person pills", () => {
    const p = document.createElement("p");
    p.innerHTML =
      'Reviewer <span data-person-pill="" class="person-pill">' +
      '<span aria-hidden="true" class="person-pill-mono">B</span>' +
      '<span class="person-pill-name">Bob Lin</span></span>';
    const range = document.createRange();
    range.selectNodeContents(p.querySelector("[data-person-pill]")!);
    expect(extractMaskOnceFragments(range, "BBob Lin")).toEqual(["Bob Lin"]);
    expect(extractCleanRangeText(range)).toBe("Bob Lin");
  });

  it("extractMaskOnceFragments and extractCleanRangeText preserve visible .katex-html formula text when dragging across KaTeX and adjacent prose", () => {
    const p = document.createElement("p");
    p.innerHTML =
      'Rate <span class="katex">' +
      '<span class="katex-mathml"><math><semantics><mrow><mi>x</mi><mo>+</mo><mn>1</mn></mrow><annotation encoding="application/x-tex">x+1</annotation></semantics></math></span>' +
      '<span class="katex-html" aria-hidden="true"><span class="base"><span class="mord">x+1</span></span></span>' +
      "</span> exceeds threshold";
    const katexText = p.querySelector(".katex-html .mord")!.firstChild as Text;
    const proseText = p.lastChild as Text;
    const range = document.createRange();
    range.setStart(katexText, 0);
    range.setEnd(proseText, " exceeds".length);

    expect(extractMaskOnceFragments(range, "x+1 exceeds")).toEqual(["x+1", "exceeds"]);
    expect(extractCleanRangeText(range)).toBe("x+1 exceeds");
  });

  it("buildSharePlainText extracts a single formula representation for KaTeX + PersonPill content and keeps pill-free messages on their raw text", () => {
    const resolvedRoot = document.createElement("div");
    resolvedRoot.innerHTML = `
      <div data-export-block data-export-block-key="msg:m1" data-export-block-role="assistant" data-export-block-author="Persona">
        <div data-share-body-root="">
          <div class="prose-j">
            <p>
              Owner <span data-person-pill="" class="person-pill"><span aria-hidden="true" class="person-pill-mono">A</span><span class="person-pill-name">Alice Chen</span></span>
              verified
              <span class="katex">
                <span class="katex-mathml"><math><semantics><mrow><mi>E</mi><mo>=</mo><mi>m</mi><msup><mi>c</mi><mn>2</mn></msup></mrow><annotation encoding="application/x-tex">E=mc^2</annotation></semantics></math></span>
                <span class="katex-html" aria-hidden="true"><span class="base">E=mc2</span></span>
              </span>.
            </p>
          </div>
        </div>
      </div>
      <div data-export-block data-export-block-key="msg:m2" data-export-block-role="assistant" data-export-block-author="Persona">
        <div data-share-body-root="">
          <div class="prose-j">
            <p>
              Formula only
              <span class="katex">
                <span class="katex-mathml"><math><semantics><mrow><mi>a</mi><mo>+</mo><mi>b</mi></mrow><annotation encoding="application/x-tex">a+b</annotation></semantics></math></span>
                <span class="katex-html" aria-hidden="true"><span class="base">a+b</span></span>
              </span>
            </p>
          </div>
        </div>
      </div>
    `;

    const plain = buildSharePlainText({
      heading: false,
      messages: [
        { id: "m1", role: "persona", author: "Persona", text: "Owner `alice_chen` verified $E=mc^2$.", time: "", images: [] },
        { id: "m2", role: "persona", author: "Persona", text: "Formula only $a+b$", time: "", images: [] },
      ],
      anonSender: false,
      speakerLabels: { user: "User", assistant: "Persona" },
      redactOptions: { mode: "off", categories: { secrets: true, pii: true, networkPaths: true, custom: true }, customTerms: [] },
      resolvedRoot,
    });

    expect(plain).toContain("Owner Alice Chen");
    expect(plain).not.toContain("AAlice Chen");
    expect(plain).toContain("E=mc^2");
    expect(plain).not.toContain("E=mc2");
    expect(plain.match(/E=mc/g)).toHaveLength(1);
    // Pill-free message keeps original m.text path intact.
    expect(plain).toContain("Formula only $a+b$");
    expect(plain.match(/a\+b/g)).toHaveLength(1);
  });
});
