// @vitest-environment jsdom
// A translucent black scrim wraps a light bg-surface dialog. The removed [class*="bg-black"] wildcard used to
// invert selection inside that panel; this pins the ancestor scope so the panel keeps the global selection pair.
import { describe, expect, it } from "vitest";

const INVERTED_ANCESTOR = ".selection-inverted, .bg-tooltip-bg";

describe("scrim panels keep normal selection scope", () => {
  it("a bg-surface panel inside a bg-black/20 scrim has no inverted ancestor", () => {
    document.body.innerHTML = `
      <div class="fixed inset-0 bg-black/20 backdrop-blur-[2px]">
        <div role="dialog" class="bg-surface rounded-card">Selected words</div>
      </div>`;
    const panel = document.querySelector('[role="dialog"]');
    expect(panel?.closest(INVERTED_ANCESTOR)).toBeNull();
  });

  it("the Dialog's bg-black/25 scrim and bg-surface panel are not inverted", () => {
    document.body.innerHTML = `
      <div class="bg-black/25 dark:bg-black/45">
        <div class="bg-surface shadow-overlay">Dialog text</div>
      </div>`;
    expect(document.querySelector(".bg-surface")?.closest(INVERTED_ANCESTOR)).toBeNull();
  });

  it("a bg-black/55 viewer scrim around a bg-surface card is not inverted", () => {
    document.body.innerHTML = `
      <div class="bg-black/55">
        <div class="border-line bg-surface">Mermaid</div>
      </div>`;
    expect(document.querySelector(".bg-surface")?.closest(INVERTED_ANCESTOR)).toBeNull();
  });

  it("the explicit inverted surfaces still match the scope", () => {
    document.body.innerHTML = `
      <div class="bg-tooltip-bg"><span>tip</span></div>
      <span class="selection-inverted bg-black/55 text-white">+3</span>`;
    expect(document.querySelector(".bg-tooltip-bg span")?.closest(".bg-tooltip-bg")).not.toBeNull();
    expect(document.querySelector(".selection-inverted")?.closest(".selection-inverted")).not.toBeNull();
  });
});
