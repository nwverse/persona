// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import {
  canAutoCollapseComposer,
  probeComposerDomGuard,
  shouldDefaultCollapseComposer,
} from "./composer-collapse";

describe("composer-collapse guards", () => {
  it("defaults to collapsed on narrow screens, split panes, and side panels when empty", () => {
    expect(
      shouldDefaultCollapseComposer({
        surfaceMode: "split",
        isNarrowViewport: false,
        isEmptyWelcome: false,
        hasDraftContent: false,
        needsImmediateInput: false,
      }),
    ).toBe(true);

    expect(
      shouldDefaultCollapseComposer({
        surfaceMode: "normal",
        isNarrowViewport: true,
        isEmptyWelcome: false,
        hasDraftContent: false,
        needsImmediateInput: false,
      }),
    ).toBe(true);

    expect(
      shouldDefaultCollapseComposer({
        surfaceMode: "side-panel",
        isNarrowViewport: false,
        isEmptyWelcome: false,
        hasDraftContent: false,
        needsImmediateInput: false,
      }),
    ).toBe(true);

    expect(
      shouldDefaultCollapseComposer({
        surfaceMode: "normal",
        isNarrowViewport: false,
        isEmptyWelcome: false,
        hasDraftContent: false,
        needsImmediateInput: false,
      }),
    ).toBe(false);
  });

  it("never defaults to collapsed when draft content or welcome screen requires input", () => {
    expect(
      shouldDefaultCollapseComposer({
        surfaceMode: "split",
        isNarrowViewport: true,
        isEmptyWelcome: false,
        hasDraftContent: true,
        needsImmediateInput: false,
      }),
    ).toBe(false);

    expect(
      shouldDefaultCollapseComposer({
        surfaceMode: "normal",
        isNarrowViewport: true,
        isEmptyWelcome: true,
        hasDraftContent: false,
        needsImmediateInput: false,
      }),
    ).toBe(false);
  });

  it("blocks idle auto-collapse whenever text, attachments, IME, dictation, or popovers are active", () => {
    const clean = {
      hasDraftText: false,
      hasAttachmentsOrQuotes: false,
      isSubmittingOrLoading: false,
      isComposing: false,
      isDictating: false,
      hasOpenPopover: false,
      hasUnsyncedNativeValue: false,
      isDomFocused: true,
      allowIdleEmptyFocus: true,
    };
    expect(canAutoCollapseComposer(clean)).toBe(true);
    expect(canAutoCollapseComposer({ ...clean, allowIdleEmptyFocus: false })).toBe(false);
    expect(canAutoCollapseComposer({ ...clean, hasDraftText: true })).toBe(false);
    expect(canAutoCollapseComposer({ ...clean, hasAttachmentsOrQuotes: true })).toBe(false);
    expect(canAutoCollapseComposer({ ...clean, isComposing: true })).toBe(false);
    expect(canAutoCollapseComposer({ ...clean, isDictating: true })).toBe(false);
    expect(canAutoCollapseComposer({ ...clean, hasOpenPopover: true })).toBe(false);
    expect(canAutoCollapseComposer({ ...clean, hasUnsyncedNativeValue: true })).toBe(false);
  });

  it("probes live DOM textarea content accurately", () => {
    const wrap = document.createElement("div");
    const ta = document.createElement("textarea");
    wrap.append(ta);
    document.body.append(wrap);
    expect(probeComposerDomGuard(wrap).hasUnsyncedNativeValue).toBe(false);
    ta.value = "unsynced draft";
    expect(probeComposerDomGuard(wrap).hasUnsyncedNativeValue).toBe(true);
    wrap.remove();
  });

  it("ignores the hosting narrow panel dialog when probing open popovers, but notices a dialog above it", () => {
    document.body.innerHTML = '<aside data-side-panel role="dialog" aria-modal="true" aria-label="Agent"><div id="wrap"><textarea></textarea></div></aside>';
    const wrap = document.getElementById("wrap")!;
    const rect = vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ width: 100, height: 100 } as DOMRect);
    try {
      expect(probeComposerDomGuard(wrap).hasOpenPopover).toBe(false);
      const above = document.createElement("div");
      above.setAttribute("role", "dialog");
      above.setAttribute("aria-modal", "true");
      document.body.append(above);
      expect(probeComposerDomGuard(wrap).hasOpenPopover).toBe(true);
      above.remove();
      document.body.innerHTML = "";
    } finally {
      rect.mockRestore();
      document.body.innerHTML = "";
    }
  });
});
