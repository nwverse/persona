// @vitest-environment jsdom
// The small call window (#20700): who, what the voice does and for how long, Mute (pressed while muted) and End.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PipCall } from "./PipCall";

const snap = vi.hoisted(() => ({ value: null as unknown }));
vi.mock("../calls", () => ({ useVoiceSnapshot: () => snap.value }));
vi.mock("./VoiceBar", () => ({ VoiceOrb: ({ phase }: { phase: string }) => <span data-testid="voice-orb" data-orb={phase} /> }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function live(muted: boolean) {
  return { phase: { kind: "live", state: "listening" }, link: "live", muted, tools: [] };
}

describe("the small call window", () => {
  it("says who, what the voice does and how long, and Mute and End act on the call", () => {
    snap.value = live(false);
    const call = { setMuted: vi.fn(), interruptSpeech: vi.fn() };
    const end = vi.fn();
    act(() => root.render(<PipCall o={{ call: call as never, label: "Persona", since: Date.now() - 65_000, end }} />));
    const box = host.querySelector('[data-testid="voice-pip"]')!;
    expect(box.textContent).toContain("Persona");
    expect(box.textContent).toMatch(/01:0\d/);
    expect(host.querySelector('[data-testid="voice-orb"]')!.getAttribute("data-orb")).toBe("listening");
    act(() => (host.querySelector('[data-testid="voice-pip-mute"]') as HTMLElement).click());
    expect(call.setMuted).toHaveBeenCalledWith(true);
    act(() => (host.querySelector('[data-testid="voice-pip-end"]') as HTMLElement).click());
    expect(end).toHaveBeenCalledTimes(1);
  });

  it("shows Mute pressed while muted", () => {
    snap.value = live(true);
    act(() => root.render(<PipCall o={{ call: { setMuted: vi.fn() } as never, label: "Persona", since: Date.now(), end: () => {} }} />));
    expect(host.querySelector('[data-testid="voice-pip-mute"]')!.getAttribute("aria-pressed")).toBe("true");
  });

  it("shows the square avatar video and unobscured controls when avatar is active, and falls back to orb before first frame", () => {
    const setAvatarSurface = vi.fn();
    const call = { setMuted: vi.fn(), interruptSpeech: vi.fn(), setAvatarSurface, refreshAvatarVisibility: vi.fn() };
    snap.value = { ...live(false), avatarNegotiated: true, avatarState: "live", avatarShowing: false, avatarEnabled: true };
    act(() => root.render(<PipCall o={{ call: call as never, label: "Persona", since: Date.now(), end: () => {} }} />));
    expect(host.querySelector('[data-testid="voice-pip"]')?.getAttribute("data-pip-avatar")).toBe("true");
    expect(host.querySelector('[data-testid="voice-pip-avatar-fallback"]')?.className).toContain("opacity-100");
    expect(host.querySelector('[data-testid="voice-pip-avatar-canvas"]')?.className).toContain("opacity-0");
    expect(setAvatarSurface).toHaveBeenLastCalledWith("pip", true, expect.any(HTMLCanvasElement), window);

    snap.value = { ...live(false), avatarNegotiated: true, avatarState: "live", avatarShowing: true, avatarEnabled: true };
    act(() => root.render(<PipCall o={{ call: call as never, label: "Persona", since: Date.now(), end: () => {} }} />));
    expect(host.querySelector('[data-testid="voice-pip-avatar-canvas"]')?.className).toContain("opacity-100");
    expect(host.querySelector('[data-testid="voice-pip-avatar-fallback"]')?.className).toContain("opacity-0");
    expect(host.querySelector('[data-testid="voice-pip-mute"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="voice-pip-end"]')).not.toBeNull();
  });
});
