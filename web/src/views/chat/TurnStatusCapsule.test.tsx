// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { beforeEach, describe, expect, it } from "vitest";
import { setTurnLoadingIcon, setTurnLoadingSurface } from "../../lib/turn-loading-style";
import { TurnStatusCapsule, turnCapsule } from "./TurnStatusCapsule";

describe("TurnStatusCapsule lazy split & rendering", () => {
  beforeEach(() => {
    localStorage.clear();
    setTurnLoadingIcon("auto");
    setTurnLoadingSurface("plain");
  });

  it("renders synchronous frame-1 fallback immediately before lazy chunk resolves", () => {
    const statusHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="processing"
        label="Processing..."
        meta={<span>12s</span>}
        metaDivider
        metaOpen={false}
        disclosure={<svg data-chev="1" />}
        opens={false}
      />,
    );
    expect(statusHtml).toMatch(/^<div role="status"/);
    expect(statusHtml).not.toContain("<button");
    expect(statusHtml).toContain("Processing...");
    expect(statusHtml).toContain("chat-shimmer");
    expect(statusHtml).not.toContain("12s");
    expect(statusHtml).not.toContain("data-chev");

    const interactiveHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="working"
        label="Running git status"
        meta={<span>12s</span>}
        metaDivider
        metaOpen
        disclosure={<svg data-chev="1" />}
        opens
        open={false}
        onClick={() => {}}
      />,
    );
    expect(interactiveHtml).toMatch(/^<button type="button"/);
    expect(interactiveHtml).toContain('aria-expanded="false"');
    expect(interactiveHtml).toContain("Running git status");
    expect(interactiveHtml).toContain(">·</span><span>12s</span>");
    expect(interactiveHtml).toContain("data-chev");
  });

  it("renders full TurnStatusCapsuleBody styles, dividers, and surface attributes once loaded", async () => {
    const { TurnStatusLeading } = await turnCapsule.load();

    const plainHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="assistant"
        phase="working"
        label="Coordinating Agent"
        meta={<span>18s</span>}
        metaDivider
        metaOpen
        disclosure={<svg data-chev="1" />}
        opens
      />,
    );
    expect(plainHtml).toMatch(/^<div role="status"/);
    expect(plainHtml).toContain("turn-capsule");
    expect(plainHtml).toContain('data-surface="plain"');
    expect(plainHtml).toContain('data-expandable="false"');
    expect(plainHtml).toContain('data-lead="avatar"');
    expect(plainHtml).toContain(">·</span><span>18s</span>");

    setTurnLoadingSurface("capsule");
    const capsuleHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="working"
        tone="warm"
        label="Editing WorkGroup.tsx"
        meta={<span>18s</span>}
        metaDivider
        metaOpen
        disclosure={<svg data-chev="1" />}
        opens
        open
        onClick={() => {}}
      />,
    );
    expect(capsuleHtml).toMatch(/^<button type="button"/);
    expect(capsuleHtml).toContain('data-surface="capsule"');
    expect(capsuleHtml).toContain('data-expandable="true"');
    expect(capsuleHtml).toContain('data-tone="neutral"');
    expect(capsuleHtml).toContain('data-lead="mark"');
    expect(capsuleHtml).toContain('aria-expanded="true"');
    expect(capsuleHtml).toContain("bg-line");

    const glowHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="assistant"
        phase="working"
        tone="warm"
        surfaceOverride="glow"
        iconOverride="grid"
        label="Reading PRINCIPLES.md"
      />,
    );
    expect(glowHtml).toContain('data-surface="glow"');
    expect(glowHtml).toContain('data-tone="warm"');
    expect(glowHtml).toContain('data-lead="mark"');

    const pulseHtml = renderToStaticMarkup(<TurnStatusLeading mode="agents" phase="working" icon="pulse" />);
    expect(pulseHtml).toContain("turn-pulse-orb");
    expect(renderToStaticMarkup(<TurnStatusLeading mode="agents" phase="processing" icon="ring" />)).toContain("animation:spin");
    expect(renderToStaticMarkup(<TurnStatusLeading mode="assistant" phase="working" icon="persona" />)).toContain("turn-mochi-halo");
  });
});
