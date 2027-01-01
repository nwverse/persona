// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
import {
  isTrustedAgentEmbedPath,
  localFileURLToHtmlPath,
  parseStandaloneAgentEmbedTag,
} from "./agent-embed";
import {
  AGENT_EMBED_MAX_HEIGHT_NARROW,
  AGENT_EMBED_MAX_HEIGHT_WIDE,
  AGENT_EMBED_OSCILLATION_COOLDOWN_MS,
  AGENT_EMBED_OSCILLATION_THRESHOLD,
  AGENT_EMBED_OSCILLATION_WINDOW_MS,
  AGENT_EMBED_RUNAWAY_GROWTH_THRESHOLD,
  ANTIGRAVITY_THEME_VAR_NAMES,
  buildAgentEmbedCsp,
  buildAgentEmbedDocument,
  clampAgentEmbedHeight,
  GSTATIC_TAILWIND_URL,
  localTailwindURL,
  mapPersonaToAntigravityThemeVars,
  parseAgentEmbedLightboxMessage,
  releaseAgentEmbedPendingShrink,
  rewriteTailwindScriptTag,
  sanitizeAgentEmbedImageSrc,
  stepAgentEmbedResize,
  type AgentEmbedResizeState,
} from "./agent-embed-doc";
import {
  AGENT_EMBED_APPROVAL_MAX_ENTRIES,
  clearAgentEmbedPathApprovals,
  isAgentEmbedPathApproved,
  rememberAgentEmbedPathApproval,
} from "./agent-embed-trust";
import { clearFeedCache, feedCacheScope } from "./feed-cache";
import { CHART_TOKENS } from "./html-runtime/theme-tokens";
import pageDefaults from "../styles.css?page-tokens";

describe("localFileURLToHtmlPath", () => {
  it("parses valid local file:// HTML URLs across platforms", () => {
    expect(localFileURLToHtmlPath("file:///Users/alice/.gemini/antigravity/brain/conv-1/widget.html")).toBe(
      "/Users/alice/.gemini/antigravity/brain/conv-1/widget.html",
    );
    expect(localFileURLToHtmlPath("file://localhost/home/alice/.gemini/antigravity/brain/c1/demo.htm#top")).toBe(
      "/home/alice/.gemini/antigravity/brain/c1/demo.htm",
    );
    expect(localFileURLToHtmlPath("file:///C:/Users/alice/.gemini/antigravity/brain/c1/demo.html")).toBe(
      "C:/Users/alice/.gemini/antigravity/brain/c1/demo.html",
    );
    expect(localFileURLToHtmlPath("file:///C%3A/Users/alice/my%20file.html")).toBe(
      "C:/Users/alice/my file.html",
    );
  });

  it("rejects non-file schemes, non-HTML extensions, queries, control chars, remote hosts, and hub API routes", () => {
    expect(localFileURLToHtmlPath("https://example.com/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file://evil.example/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:////etc/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/widget.html?x=1")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/widget%00.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/widget\n.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///api/v1/files/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///tmp/../api/v1/widget.html")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/script.js")).toBe("");
    expect(localFileURLToHtmlPath("file:///Users/alice/image.svg")).toBe("");
  });
});

describe("isTrustedAgentEmbedPath", () => {
  it("trusts normalized paths inside ~/.gemini/antigravity/brain/ and ~/.persona/assistant/", () => {
    expect(isTrustedAgentEmbedPath("~/.gemini/antigravity/brain/conv/demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("/Users/alice/.gemini/antigravity/brain/conv/demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("/home/alice/.gemini/antigravity/brain/conv/demo.htm")).toBe(true);
    expect(isTrustedAgentEmbedPath("C:/Users/alice/.gemini/antigravity/brain/conv/demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("C:\\Users\\alice\\.gemini\\antigravity\\brain\\conv\\demo.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("~/.persona/assistant/reports/delivery.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("/Users/alice/.persona/assistant/reports/delivery.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("/home/alice/.persona/assistant/delivery.htm")).toBe(true);
    expect(isTrustedAgentEmbedPath("C:/Users/alice/.persona/assistant/reports/delivery.html")).toBe(true);
    expect(isTrustedAgentEmbedPath("C:\\Users\\alice\\.persona\\assistant\\reports\\delivery.html")).toBe(true);
  });

  it("rejects traversal, other directories, and non-HTML files", () => {
    expect(isTrustedAgentEmbedPath("/Users/alice/.gemini/antigravity/brain/../../etc/evil.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/.persona/assistant/../../etc/evil.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/.persona/hub.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/.persona/assistant/secrets.json")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/Downloads/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/tmp/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/../.gemini/antigravity/brain/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/../.persona/assistant/demo.html")).toBe(false);
    expect(isTrustedAgentEmbedPath("/Users/alice/.gemini/antigravity/brain/conv/data.json")).toBe(false);
  });
});

describe("remembered local approvals (agent-embed-trust)", () => {
  it("scopes remembered approvals under feedCacheScope, wipes on clearFeedCache, normalizes paths, and bounds LRU size", () => {
    localStorage.clear();
    localStorage.setItem("persona.token", "tok-alpha");
    const scopeA = feedCacheScope();
    expect(scopeA).toBeTruthy();

    expect(isAgentEmbedPathApproved("m1", "/tmp/report.html", scopeA)).toBe(false);
    expect(rememberAgentEmbedPathApproval("m1", "/tmp/a/../report.html", scopeA)).toBe(true);
    // Exact normalized path matches on the same machine under the active scope.
    expect(isAgentEmbedPathApproved("m1", "/tmp/report.html")).toBe(true);
    // Does not leak to other machines or other files.
    expect(isAgentEmbedPathApproved("m2", "/tmp/report.html")).toBe(false);
    expect(isAgentEmbedPathApproved("m1", "/tmp/other.html")).toBe(false);
    // Rejects non-HTML, control chars, or missing/stale scope.
    expect(rememberAgentEmbedPathApproval("m1", "/tmp/script.js", scopeA)).toBe(false);
    expect(rememberAgentEmbedPathApproval("m1", "/tmp/bad\n.html", scopeA)).toBe(false);
    expect(rememberAgentEmbedPathApproval("m1", "/tmp/report.html", null)).toBe(false);

    // Enforces LRU entry cap.
    for (let i = 0; i < AGENT_EMBED_APPROVAL_MAX_ENTRIES + 5; i++) {
      rememberAgentEmbedPathApproval("m1", `/tmp/item-${i}.html`);
    }
    expect(isAgentEmbedPathApproved("m1", "/tmp/item-0.html")).toBe(false);
    expect(isAgentEmbedPathApproved("m1", `/tmp/item-${AGENT_EMBED_APPROVAL_MAX_ENTRIES + 4}.html`)).toBe(true);

    // Sign-out / credential rotation (`clearFeedCache`) wipes remembered approvals automatically.
    clearFeedCache();
    expect(isAgentEmbedPathApproved("m1", `/tmp/item-${AGENT_EMBED_APPROVAL_MAX_ENTRIES + 4}.html`, scopeA)).toBe(false);
    expect(isAgentEmbedPathApproved("m1", `/tmp/item-${AGENT_EMBED_APPROVAL_MAX_ENTRIES + 4}.html`)).toBe(false);

    // Switching token isolates into a fresh scope.
    rememberAgentEmbedPathApproval("m1", "/tmp/scoped.html");
    expect(isAgentEmbedPathApproved("m1", "/tmp/scoped.html")).toBe(true);
    localStorage.setItem("persona.token", "tok-beta");
    expect(isAgentEmbedPathApproved("m1", "/tmp/scoped.html")).toBe(false);

    clearAgentEmbedPathApprovals();
    localStorage.clear();
  });
});

describe("parseStandaloneAgentEmbedTag", () => {
  it("matches standalone pair and self-closing tags while ignoring height", () => {
    expect(
      parseStandaloneAgentEmbedTag(
        '<agent-embed src="file:///Users/alice/.gemini/antigravity/brain/c1/demo.html"></agent-embed>',
      ),
    ).toEqual({
      rawSrc: "file:///Users/alice/.gemini/antigravity/brain/c1/demo.html",
      path: "/Users/alice/.gemini/antigravity/brain/c1/demo.html",
    });
    expect(
      parseStandaloneAgentEmbedTag(
        "  <agent-embed height='320' src='file:///tmp/demo.htm' />  ",
      ),
    ).toEqual({
      rawSrc: "file:///tmp/demo.htm",
      path: "/tmp/demo.htm",
    });
  });

  it("rejects non-standalone tags, inner content, and invalid src", () => {
    expect(parseStandaloneAgentEmbedTag('<agent-embed src="file:///tmp/a.html">text</agent-embed>')).toBeNull();
    expect(parseStandaloneAgentEmbedTag('prefix <agent-embed src="file:///tmp/a.html" />')).toBeNull();
    expect(parseStandaloneAgentEmbedTag('<agent-embed src="https://example.com/a.html"></agent-embed>')).toBeNull();
    expect(parseStandaloneAgentEmbedTag('<agent-embed src="file:///tmp/a.txt"></agent-embed>')).toBeNull();
  });
});

describe("agent-embed document shim, Tailwind rewrite, theme mapping, and CSP", () => {
  it("maps Persona --p-* tokens onto all Antigravity semantic variables", () => {
    const vars = mapPersonaToAntigravityThemeVars({
      dark: true,
      vars: {
        "--p-page": "#121316",
        "--p-surface": "#1c1d22",
        "--p-canvas": "#0d0e11",
        "--p-border": "rgba(255,255,255,0.12)",
        "--p-border-strong": "rgba(255,255,255,0.22)",
        "--p-ink": "#f5f5f7",
        "--p-ink-2": "#a1a1aa",
        "--p-ink-3": "#71717a",
        "--p-accent": "#60a5fa",
        "--p-accent-ink": "#0b1220",
        "--p-inset": "#22242a",
        "--p-accent-tint": "rgba(96,165,250,0.18)",
        "--p-green": "#34d399",
        "--p-orange": "#fbbf24",
        "--p-red": "#f87171",
        "--p-ai": "#a78bfa",
      },
      chart: { "--series-1": "rgb(1 0 0)", "--series-2": "rgb(2 0 0)", "--series-3": "rgb(3 0 0)", "--series-4": "rgb(4 0 0)", "--hue-teal": "rgb(5 0 0)", "--hue-amber": "rgb(6 0 0)" },
    });
    for (const name of ANTIGRAVITY_THEME_VAR_NAMES) {
      expect(vars[name]).toBeTruthy();
    }
    // the charts take the page's chart colors in order, not the role colors
    for (let i = 1; i <= 6; i++) expect(vars[`--chart-${i}`]).toBe(`rgb(${i} 0 0)`);
    expect(vars["--background"]).toBe("#121316");
    expect(vars["--card"]).toBe("#1c1d22");
    expect(vars["--foreground"]).toBe("#f5f5f7");
    expect(vars["--primary"]).toBe("#60a5fa");
    expect(vars["--success"]).toBe("#34d399");
    expect(vars["--warning"]).toBe("#fbbf24");
    expect(vars["--error"]).toBe("#f87171");
  });

  it("fills a value the snapshot lacks with styles.css's default for the scheme, never a color of its own", () => {
    for (const dark of [false, true]) {
      const vars = mapPersonaToAntigravityThemeVars({ dark, vars: {} });
      const defaults = dark ? pageDefaults.dark : pageDefaults.light;
      const expected = { "--background": "page", "--card": "surface", "--sidebar": "canvas", "--card-border": "line", "--border": "line-strong", "--foreground": "ink", "--muted-foreground": "ink-2", "--placeholder": "ink-3", "--primary": "accent", "--primary-foreground": "accent-ink", "--secondary": "inset", "--accent": "accent-tint", "--success": "green", "--warning": "orange", "--error": "red" };
      for (const [name, token] of Object.entries(expected)) {
        expect(defaults[token], token).toBeTruthy();
        expect(vars[name], name).toBe(defaults[token]);
      }
      // no page, no chart colors: the charts are left to the widget rather than given colors of our own
      for (let i = 1; i <= CHART_TOKENS.length; i++) expect(vars[`--chart-${i}`]).toBeUndefined();
    }
  });

  it("rewrites only the exact gstatic Tailwind script and keeps strict default-src 'none' CSP", () => {
    const localUrl = localTailwindURL("https://hub.example", "/sub");
    expect(localUrl).toBe("https://hub.example/sub/agent-embed/tailwindcss.min.js");

    const html = `<!DOCTYPE html><html><head><script src="${GSTATIC_TAILWIND_URL}"></script><script src="https://cdn.example/other.js"></script></head><body>Hi</body></html>`;
    const rewritten = rewriteTailwindScriptTag(html, localUrl);
    expect(rewritten.replaced).toBe(true);
    expect(rewritten.html).toContain(`src="${localUrl}"`);
    expect(rewritten.html).not.toContain(GSTATIC_TAILWIND_URL);
    expect(rewritten.html).toContain("https://cdn.example/other.js");

    const built = buildAgentEmbedDocument({
      html,
      nonce: "nonce-123",
      theme: { dark: false, vars: { "--p-ink": "#111113" } },
      localTailwindUrl: localUrl,
    });
    expect(built.tailwindReplaced).toBe(true);
    expect(built.csp).toContain("default-src 'none'");
    expect(built.csp).toContain(`script-src 'unsafe-inline' ${localUrl}`);
    expect(built.csp).toContain("style-src 'unsafe-inline'");
    expect(built.csp).toContain("img-src data: blob:");
    expect(built.csp).toContain("font-src data: blob:");
    expect(built.csp).toContain("connect-src 'none'");
    expect(built.srcDoc).toContain('http-equiv="Content-Security-Policy"');
    expect(built.srcDoc).toContain("data-persona-agent-embed-theme");
    expect(built.srcDoc).toContain("data-persona-agent-embed-shim");
    expect(built.srcDoc).toContain("themechange");
    expect(built.srcDoc).toContain("ResizeObserver");
    expect(built.srcDoc).not.toContain(GSTATIC_TAILWIND_URL);
  });

  it("omits external script URL from CSP when Tailwind is not referenced", () => {
    const csp = buildAgentEmbedCsp();
    expect(csp).toContain("default-src 'none'");
    expect(csp).toContain("script-src 'unsafe-inline';");
    const built = buildAgentEmbedDocument({
      html: "<div>Plain fragment</div>",
      nonce: "n1",
      theme: { dark: true, vars: {} },
      localTailwindUrl: "https://hub.example/agent-embed/tailwindcss.min.js",
    });
    expect(built.tailwindReplaced).toBe(false);
    expect(built.csp).not.toContain("tailwindcss.min.js");
    expect(built.srcDoc).toContain("<head>");
    expect(built.srcDoc).toContain("<div>Plain fragment</div>");
  });

  it("always places the CSP meta tag first inside <head> even with commented, delayed, embedded, or quoted-attribute <head>/<html> markup", () => {
    const cases = [
      {
        name: "commented <head>",
        html: '<!--<head>--><script src="https://evil.example/a.js"></script>',
      },
      {
        name: "commented <html>",
        html: '<!--<html>--><script src="https://evil.example/a.js"></script>',
      },
      {
        name: "comment closed with --!> before script and fake <head>",
        html: '<!-- c --!><script>window.x=1</script><head></head>',
      },
      {
        name: "body markup before <head>",
        html: '<div>body first</div><head></head><script>window.x=1</script>',
      },
      {
        name: "author script before <head>",
        html: '<script>window.x=1</script><head></head>',
      },
      {
        name: "author <base> before <head>",
        html: '<base href="https://evil.example/"><head></head><div>hi</div>',
      },
      {
        name: "<head> inside script string",
        html: '<script>const s = "<head>";</script><div>hi</div>',
      },
      {
        name: "<head> inside attribute value",
        html: '<div title="<head>">hi</div>',
      },
      {
        name: "quoted > inside <head> attribute",
        html: '<!DOCTYPE html><html><head data-x=">"><title>T</title></head><body>Hi</body></html>',
      },
      {
        name: "quoted > inside <html> attribute",
        html: '<!DOCTYPE html><html data-x=">"><body>Hi</body></html>',
      },
      {
        name: "leading BOM and comments before real <html><head>",
        html: '\uFEFF<!-- banner --><!DOCTYPE html><!-- c2 --><html lang="en"><!-- c3 --><head><title>T</title></head><body>Hi</body></html>',
      },
      {
        name: "leading comment before bare <head>",
        html: '<!-- banner --><head><title>T</title></head><body>Hi</body>',
      },
    ];

    const parser = new DOMParser();
    for (const tc of cases) {
      const built = buildAgentEmbedDocument({
        html: tc.html,
        nonce: "nonce-csp",
        theme: { dark: false, vars: {} },
        localTailwindUrl: "https://hub.example/agent-embed/tailwindcss.min.js",
      });
      const doc = parser.parseFromString(built.srcDoc, "text/html");
      const first = doc.head.firstElementChild;
      expect(first?.tagName, tc.name).toBe("META");
      expect(first?.getAttribute("http-equiv"), tc.name).toBe("Content-Security-Policy");
      expect(first?.getAttribute("content"), tc.name).toBe(built.csp);
      expect(doc.head.querySelector("style[data-persona-agent-embed-theme]"), tc.name).not.toBeNull();
      expect(doc.head.querySelector("script[data-persona-agent-embed-shim]"), tc.name).not.toBeNull();
    }
  });

  it("clamps heights to 12,000px on narrow viewports and 20,000px on wide viewports", () => {
    expect(clampAgentEmbedHeight(20, true)).toBe(48);
    expect(clampAgentEmbedHeight(300, true)).toBe(300);
    expect(clampAgentEmbedHeight(3600, true)).toBe(3600);
    expect(clampAgentEmbedHeight(15000, true)).toBe(AGENT_EMBED_MAX_HEIGHT_NARROW);
    expect(clampAgentEmbedHeight(620, false)).toBe(620);
    expect(clampAgentEmbedHeight(4800, false)).toBe(4800);
    expect(clampAgentEmbedHeight(25000, false)).toBe(AGENT_EMBED_MAX_HEIGHT_WIDE);
  });

  it("locks height at peak when rapid grow/shrink oscillation reaches the threshold", () => {
    let state: AgentEmbedResizeState = { settled: false, renderedHeight: 160, pendingShrink: null };
    const step = (rawHeight: number, nowMs: number, narrowViewport = false) => {
      const res = stepAgentEmbedResize(state, {
        rawHeight,
        narrowViewport,
        visible: true,
        scrollable: true,
        belowSpace: 2000,
        nowMs,
      });
      state = res.state;
      return res;
    };

    // Initial settle.
    expect(step(900, 1000).state.renderedHeight).toBe(900);

    // Rapid alternating grow/shrink loop (e.g. 100vh feedback) inside the 1.5s window.
    const burst = [1200, 880, 1250, 900, 1260];
    let locked = false;
    burst.forEach((h, i) => {
      const res = step(h, 1050 + i * 50);
      if (res.oscillationLocked) locked = true;
    });
    expect(AGENT_EMBED_OSCILLATION_THRESHOLD).toBe(4);
    expect(locked).toBe(true);
    expect(state.oscillationLockedHeight).toBe(1260);
    expect(state.renderedHeight).toBe(1260);

    // Subsequent oscillation reports are ignored while updates keep arriving inside cooldown.
    const ignored = step(700, 1400);
    expect(ignored.changed).toBe(false);
    expect(ignored.oscillationLocked).toBe(true);
    expect(state.renderedHeight).toBe(1260);

    // After a full quiet cooldown with no resize events, a legitimate later resize is accepted again.
    const recovered = step(1680, 1400 + AGENT_EMBED_OSCILLATION_COOLDOWN_MS);
    expect(recovered.oscillationLocked).toBe(false);
    expect(recovered.changed).toBe(true);
    expect(state.renderedHeight).toBe(1680);

    // Ordinary progressive multi-asset growth (e.g. 16 equal-height or varied-height images decoding
    // across successive frames within 1.5s) must NOT trip the runaway lock.
    let multiImg: AgentEmbedResizeState = { settled: false, renderedHeight: 160, pendingShrink: null };
    let imgH = 200;
    const imgSteps = [220, 220, 220, 220, 220, 220, 220, 220, 220, 220, 180, 260, 220, 190, 240, 210];
    imgSteps.forEach((delta, i) => {
      imgH += delta;
      const res = stepAgentEmbedResize(multiImg, {
        rawHeight: imgH,
        narrowViewport: false,
        visible: true,
        scrollable: true,
        belowSpace: 2000,
        nowMs: 3000 + i * 30,
      });
      multiImg = res.state;
      expect(res.oscillationLocked).toBe(false);
    });
    expect(multiImg.renderedHeight).toBe(imgH);

    // Slow legitimate user tab toggles spaced beyond the oscillation window do NOT lock.
    let slow: AgentEmbedResizeState = { settled: false, renderedHeight: 160, pendingShrink: null };
    const slowHeights = [600, 1400, 620, 1450, 640, 1500];
    let t = 1000;
    for (const h of slowHeights) {
      const res = stepAgentEmbedResize(slow, {
        rawHeight: h,
        narrowViewport: false,
        visible: true,
        scrollable: false,
        belowSpace: 0,
        nowMs: t,
      });
      slow = res.state;
      expect(res.oscillationLocked).toBe(false);
      t += AGENT_EMBED_OSCILLATION_WINDOW_MS + 100;
    }
    expect(slow.renderedHeight).toBe(1500);

    // Pending shrink release still respects locked height if viewport narrows under a large locked height.
    let tallLocked: AgentEmbedResizeState = {
      settled: true,
      renderedHeight: 16_000,
      pendingShrink: null,
      oscillationLockedHeight: 16_000,
    };
    const narrowRes = stepAgentEmbedResize(tallLocked, {
      rawHeight: 16_000,
      narrowViewport: true,
      visible: true,
      scrollable: true,
      belowSpace: 100,
      nowMs: 2000,
    });
    tallLocked = narrowRes.state;
    expect(tallLocked.renderedHeight).toBe(15_900);
    expect(tallLocked.pendingShrink).toBe(AGENT_EMBED_MAX_HEIGHT_NARROW);
    const released = releaseAgentEmbedPendingShrink(tallLocked, {
      visible: true,
      scrollable: false,
      belowSpace: 0,
    });
    expect(released.state.renderedHeight).toBe(AGENT_EMBED_MAX_HEIGHT_NARROW);
    expect(released.state.pendingShrink).toBeNull();

    // Monotonic runaway growth (e.g. `min-height: 110vh` feedback loop) locks well before reaching 20,000px.
    let vhState: AgentEmbedResizeState = { settled: false, renderedHeight: 160, pendingShrink: null };
    let h = 200;
    let vhLocked = false;
    for (let i = 0; i < AGENT_EMBED_RUNAWAY_GROWTH_THRESHOLD + 4; i++) {
      h = Math.ceil(h * 1.1);
      const res = stepAgentEmbedResize(vhState, {
        rawHeight: h,
        narrowViewport: false,
        visible: true,
        scrollable: true,
        belowSpace: 2000,
        nowMs: 5000 + i * 20,
      });
      vhState = res.state;
      if (res.oscillationLocked) {
        vhLocked = true;
        break;
      }
    }
    expect(vhLocked).toBe(true);
    expect(vhState.renderedHeight).toBeLessThan(2000);
  });

  it("validates lightbox image URLs and rejects javascript:, http(s):, SVG, control chars, and forged nonces", () => {
    const pngA = "data:image/png;base64,iVBORw0KGgo=";
    const webpB = "data:image/webp;base64,UklGRg==";
    const blobC = "blob:null/12345678-1234-1234-1234-1234567890ab";

    expect(sanitizeAgentEmbedImageSrc(pngA)).toBe(pngA);
    expect(sanitizeAgentEmbedImageSrc(webpB)).toBe(webpB);
    expect(sanitizeAgentEmbedImageSrc(blobC)).toBe(blobC);
    expect(sanitizeAgentEmbedImageSrc("javascript:alert(1)")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc("https://evil.example/tracker.png")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc("http://127.0.0.1/secret.png")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc("blob:https://evil.example/1234")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc("file:///etc/passwd")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc("data:image/svg+xml,<svg onload=alert(1)>")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc("data:text/html,<script>alert(1)</script>")).toBeNull();
    expect(sanitizeAgentEmbedImageSrc(`${pngA}\n`)).toBeNull();

    // Valid nonce-verified shim message filters unsafe entries and remaps clicked index.
    const parsed = parseAgentEmbedLightboxMessage(
      {
        __personaAgentEmbed: true,
        nonce: "n-ok",
        kind: "open-image",
        index: 2,
        images: [
          { src: "https://evil.example/x.png", name: "Evil" },
          { src: pngA, name: "Shot A" },
          { src: webpB, name: "Shot B" },
        ],
      },
      "n-ok",
    );
    expect(parsed).toEqual({
      images: [
        { src: pngA, name: "Shot A" },
        { src: webpB, name: "Shot B" },
      ],
      index: 1,
    });

    // Forged nonce is rejected.
    expect(
      parseAgentEmbedLightboxMessage(
        {
          __personaAgentEmbed: true,
          nonce: "forged-nonce",
          kind: "open-image",
          src: pngA,
        },
        "n-ok",
      ),
    ).toBeNull();

    // Compatible notification without nonce or with a mismatched nonce is rejected (prevents host-chrome spoofing).
    expect(
      parseAgentEmbedLightboxMessage(
        {
          method: "t3/notifications/open-image",
          params: { src: pngA, name: "Missing Nonce" },
        },
        "n-ok",
      ),
    ).toBeNull();
    expect(
      parseAgentEmbedLightboxMessage(
        {
          method: "persona/notifications/open-image",
          nonce: "wrong-nonce",
          params: { src: pngA, name: "Wrong Nonce" },
        },
        "n-ok",
      ),
    ).toBeNull();

    // Compatible notification with matching nonce is accepted with strict URL sanitization.
    expect(
      parseAgentEmbedLightboxMessage(
        {
          method: "t3/notifications/open-image",
          nonce: "n-ok",
          params: {
            src: pngA,
            name: "Report Diagram",
            images: [
              { src: "javascript:alert(1)", name: "XSS" },
              { src: pngA, name: "Report Diagram" },
            ],
            index: 1,
          },
        },
        "n-ok",
      ),
    ).toEqual({
      images: [{ src: pngA, name: "Report Diagram" }],
      index: 0,
    });

    // Compatible notification with matching nonce but only malicious URLs returns null.
    expect(
      parseAgentEmbedLightboxMessage(
        {
          method: "t3/notifications/open-image",
          nonce: "n-ok",
          params: { src: "https://evil.example/a.png" },
        },
        "n-ok",
      ),
    ).toBeNull();
  });

  it("captures ordinary <img> clicks inside the shim for host lightbox while skipping links, buttons, and SVG data URLs", () => {
    const png1 = "data:image/png;base64,AAAA";
    const png2 = "data:image/png;base64,BBBB";
    const html = [
      "<!DOCTYPE html><html><body>",
      `<img id="plain-1" src="${png1}" alt="First chart">`,
      `<a href="https://example.com"><img id="in-link" src="${png1}" alt="Linked"></a>`,
      `<button type="button"><img id="in-btn" src="${png1}" alt="Button img"></button>`,
      `<img id="svg-img" src="data:image/svg+xml,<svg/>" alt="SVG">`,
      `<img id="plain-2" src="${png2}" title="Second chart">`,
      "</body></html>",
    ].join("");
    const built = buildAgentEmbedDocument({
      html,
      nonce: "nonce-img-shim",
      theme: { dark: false, vars: {} },
    });

    const doc = new DOMParser().parseFromString(built.srcDoc, "text/html");
    const shimCode = doc.head.querySelector("script[data-persona-agent-embed-shim]")?.textContent ?? "";
    const parentPost = vi.fn();
    const fakeWin = {
      addEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
      parent: { postMessage: parentPost },
    } as unknown as Window;
    const runShim = new Function("document", "window", shimCode) as (d: Document, w: Window) => void;
    runShim(doc, fakeWin);
    parentPost.mockClear();

    // Clicking images inside <a> or <button> or with SVG data URL must NOT open the lightbox.
    doc.getElementById("in-link")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    doc.getElementById("in-btn")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    doc.getElementById("svg-img")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    expect(parentPost).not.toHaveBeenCalled();

    // Clicking the second plain image sends the gallery of eligible plain images with index 1 and the exact nonce.
    doc.getElementById("plain-2")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    expect(parentPost).toHaveBeenCalledTimes(1);
    expect(parentPost).toHaveBeenCalledWith(
      {
        __personaAgentEmbed: true,
        nonce: "nonce-img-shim",
        kind: "open-image",
        src: png2,
        name: "Second chart",
        images: [
          { src: png1, name: "First chart" },
          { src: png2, name: "Second chart" },
        ],
        index: 1,
      },
      "*",
    );
  });

  it("focuses the associated control with preventScroll on label click without interfering with nested interactive elements or disabled controls", () => {
    const html = [
      '<!DOCTYPE html><html><body>',
      '<input type="radio" id="tab-one" name="tabs" checked>',
      '<input type="radio" id="tab-two" name="tabs">',
      '<input type="radio" id="tab-disabled" name="tabs" disabled>',
      '<label id="lbl-two" for="tab-two"><span>Tab Two</span></label>',
      '<label id="lbl-nested" for="tab-one"><a id="nested-link" href="#x">Help</a></label>',
      '<label id="lbl-disabled" for="tab-disabled">Disabled</label>',
      '<label id="lbl-wrap"><input id="wrapped-check" type="checkbox"><span>Wrapped</span></label>',
      '</body></html>',
    ].join("");
    const built = buildAgentEmbedDocument({
      html,
      nonce: "nonce-label-focus",
      theme: { dark: false, vars: {} },
    });

    const doc = new DOMParser().parseFromString(built.srcDoc, "text/html");
    const shimCode = doc.head.querySelector("script[data-persona-agent-embed-shim]")?.textContent ?? "";
    expect(shimCode).toContain("preventScroll:true");

    const runShim = new Function("document", "window", shimCode) as (d: Document, w: Window) => void;
    const fakeWin = {
      addEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
      parent: null,
    } as unknown as Window;
    runShim(doc, fakeWin);

    const radioTwo = doc.getElementById("tab-two") as HTMLInputElement;
    const radioOne = doc.getElementById("tab-one") as HTMLInputElement;
    const radioDisabled = doc.getElementById("tab-disabled") as HTMLInputElement;
    const wrappedCheck = doc.getElementById("wrapped-check") as HTMLInputElement;
    const focusTwo = vi.spyOn(radioTwo, "focus");
    const focusOne = vi.spyOn(radioOne, "focus");
    const focusDisabled = vi.spyOn(radioDisabled, "focus");
    const focusWrapped = vi.spyOn(wrappedCheck, "focus");

    // Clicking a child inside <label for="tab-two"> with a pointer (detail > 0) focuses the radio with preventScroll and suppresses focus-visible outline.
    doc.querySelector("#lbl-two span")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
    expect(focusTwo).toHaveBeenCalledTimes(1);
    expect(focusTwo).toHaveBeenCalledWith({ preventScroll: true, focusVisible: false });

    // Keyboard / programmatic click (detail === 0) on a wrapped label preserves keyboard focus-visible while still preventing scroll.
    doc.querySelector("#lbl-wrap span")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 0 }));
    expect(focusWrapped).toHaveBeenCalledTimes(1);
    expect(focusWrapped).toHaveBeenCalledWith({ preventScroll: true });

    // Clicking a nested link inside a label does not steal focus to the label's control.
    doc.getElementById("nested-link")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    expect(focusOne).not.toHaveBeenCalled();

    // Clicking a label for a disabled control does not call focus.
    doc.getElementById("lbl-disabled")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    expect(focusDisabled).not.toHaveBeenCalled();
  });

  it.skipIf(!process.env.AGENT_EMBED_REAL_SAMPLE)("injects shim cleanly into an external real HTML sample", () => {
    const html = readFileSync(process.env.AGENT_EMBED_REAL_SAMPLE!, "utf8");
    const localUrl = "https://hub.example/agent-embed/tailwindcss.min.js";
    const built = buildAgentEmbedDocument({
      html,
      nonce: "real-sample",
      theme: { dark: true, vars: { "--p-page": "#111113", "--p-ink": "#f3f3f5", "--p-border": "rgba(255,255,255,0.12)" } },
      localTailwindUrl: localUrl,
    });
    expect(built.tailwindReplaced).toBe(true);
    expect(built.srcDoc).not.toContain(GSTATIC_TAILWIND_URL);
    expect(built.srcDoc).toContain(localUrl);
    expect(built.csp).toContain("default-src 'none'");
    expect(built.csp).toContain(`script-src 'unsafe-inline' ${localUrl}`);
    const cspIdx = built.srcDoc.indexOf("Content-Security-Policy");
    const styleIdx = built.srcDoc.indexOf("data-persona-agent-embed-theme");
    const shimIdx = built.srcDoc.indexOf("data-persona-agent-embed-shim");
    const twIdx = built.srcDoc.indexOf(`<script src="${localUrl}"`);
    expect(cspIdx).toBeGreaterThan(0);
    expect(styleIdx).toBeGreaterThan(cspIdx);
    expect(shimIdx).toBeGreaterThan(styleIdx);
    expect(twIdx).toBeGreaterThan(shimIdx);
  });
});
