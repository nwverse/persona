// @vitest-environment jsdom
// UI tests for the collapsible square avatar stage above the chat transcript and the persisted Show avatar toggle.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatStageContext } from "../../../core/ChatSlots";
import enVoice from "../../../i18n/locales/en/voice.json";
import jaVoice from "../../../i18n/locales/ja/voice.json";
import zhVoice from "../../../i18n/locales/zh-Hans/voice.json";
import { AVATAR_ENABLED_KEY, readAvatarEnabled, writeAvatarEnabled } from "../avatar";
import { VoiceAvatarStage } from "./VoiceAvatarStage";

const snap = vi.hoisted(() => ({ value: null as Record<string, unknown> | null }));
vi.mock("../calls", () => ({ useVoiceSnapshot: () => snap.value }));
vi.mock("./VoiceBar", () => ({
  VoiceOrb: ({ phase }: { phase: string }) => <span data-testid="voice-orb" data-orb={phase} />,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let stageHost: HTMLDivElement;
let root: Root;
let reducedMotion = false;

beforeEach(() => {
  reducedMotion = false;
  host = document.createElement("div");
  stageHost = document.createElement("div");
  document.body.append(stageHost, host);
  root = createRoot(host);
  Object.defineProperty(window, "matchMedia", {
    writable: true,
    configurable: true,
    value: (query: string) => ({
      matches: query.includes("prefers-reduced-motion") ? reducedMotion : false,
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }),
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  stageHost.remove();
});

function makeCall() {
  return {
    setAvatarSurface: vi.fn(),
    refreshAvatarVisibility: vi.fn(),
    setAvatarEnabled: vi.fn(),
    interruptSpeech: vi.fn(),
  };
}

describe("VoiceAvatarStage", () => {
  it("renders nothing on older hubs or when avatar is not negotiated", () => {
    snap.value = { avatarNegotiated: false, avatarState: "off", avatarShowing: false, avatarEnabled: true };
    const call = makeCall();
    act(() => {
      root.render(
        <ChatStageContext.Provider value={{ host: stageHost, visible: true }}>
          <VoiceAvatarStage call={call as never} phase="listening" statusText="Listening" onInterrupt={() => {}} />
        </ChatStageContext.Provider>,
      );
    });
    expect(stageHost.querySelector('[data-testid="voice-avatar-stage"]')).toBeNull();
    expect(call.setAvatarSurface).toHaveBeenLastCalledWith("main", false, null, null);
  });

  it("renders a collapsible square stage into the chat stage portal and cross-fades orb <-> video in place", () => {
    snap.value = { avatarNegotiated: true, avatarState: "live", avatarShowing: false, avatarEnabled: true };
    const call = makeCall();
    const render = () =>
      root.render(
        <ChatStageContext.Provider value={{ host: stageHost, visible: true }}>
          <VoiceAvatarStage call={call as never} phase="listening" statusText="Listening" onInterrupt={() => {}} />
        </ChatStageContext.Provider>,
      );
    act(render);

    const stage = stageHost.querySelector('[data-testid="voice-avatar-stage"]')!;
    expect(stage).not.toBeNull();
    expect(stage.getAttribute("data-avatar-showing")).toBe("false");
    expect(stageHost.querySelector('[data-testid="voice-avatar-fallback"]')?.className).toContain("opacity-100");
    expect(stageHost.querySelector('[data-testid="voice-avatar-canvas"]')?.className).toContain("opacity-0");
    expect(call.setAvatarSurface).toHaveBeenLastCalledWith("main", true, expect.any(HTMLCanvasElement), window);

    // Once frames show, the canvas fades to opacity-100 and the orb fades to opacity-0 inside the same square frame.
    snap.value = { avatarNegotiated: true, avatarState: "live", avatarShowing: true, avatarEnabled: true };
    act(render);
    expect(stageHost.querySelector('[data-testid="voice-avatar-stage"]')?.getAttribute("data-avatar-showing")).toBe("true");
    expect(stageHost.querySelector('[data-testid="voice-avatar-canvas"]')?.className).toContain("opacity-100");
    expect(stageHost.querySelector('[data-testid="voice-avatar-fallback"]')?.className).toContain("opacity-0");

    // Collapsing hides the video stage and marks the surface invisible so `/avatar/ws` closes.
    act(() => (stageHost.querySelector('[data-testid="voice-avatar-collapse"]') as HTMLElement).click());
    expect(stageHost.querySelector('[data-testid="voice-avatar-stage"]')).toBeNull();
    expect(stageHost.querySelector('[data-testid="voice-avatar-collapsed"]')).not.toBeNull();
    expect(call.setAvatarSurface).toHaveBeenLastCalledWith("main", false, null, null);

    // Expanding restores the stage and surface visibility.
    act(() => (stageHost.querySelector('[data-testid="voice-avatar-expand"]') as HTMLElement).click());
    expect(stageHost.querySelector('[data-testid="voice-avatar-stage"]')).not.toBeNull();
    expect(call.setAvatarSurface).toHaveBeenLastCalledWith("main", true, expect.any(HTMLCanvasElement), window);
  });

  it("falls back cleanly with prefers-reduced-motion, toggle off, or avatar off", () => {
    const call = makeCall();
    reducedMotion = true;
    snap.value = { avatarNegotiated: true, avatarState: "live", avatarShowing: true, avatarEnabled: true };
    act(() => {
      root.render(
        <ChatStageContext.Provider value={{ host: stageHost, visible: true }}>
          <VoiceAvatarStage call={call as never} phase="speaking" statusText="Speaking" onInterrupt={() => {}} />
        </ChatStageContext.Provider>,
      );
    });
    expect(stageHost.querySelector('[data-testid="voice-avatar-stage"]')).toBeNull();
    expect(call.setAvatarSurface).toHaveBeenLastCalledWith("main", false, null, null);

    reducedMotion = false;
    snap.value = { avatarNegotiated: true, avatarState: "live", avatarShowing: false, avatarEnabled: false };
    act(() => {
      root.render(
        <ChatStageContext.Provider value={{ host: stageHost, visible: true }}>
          <VoiceAvatarStage call={call as never} phase="listening" statusText="Listening" onInterrupt={() => {}} />
        </ChatStageContext.Provider>,
      );
    });
    expect(stageHost.querySelector('[data-testid="voice-avatar-stage"]')).toBeNull();
  });

  it("persists the Show avatar choice in localStorage and ships en/zh-Hans/ja copy", () => {
    localStorage.removeItem(AVATAR_ENABLED_KEY);
    expect(readAvatarEnabled()).toBe(true);
    writeAvatarEnabled(false);
    expect(readAvatarEnabled()).toBe(false);
    writeAvatarEnabled(true);
    expect(readAvatarEnabled()).toBe(true);
    localStorage.removeItem(AVATAR_ENABLED_KEY);

    for (const key of ["avatar_toggle", "avatar_label", "avatar_collapse", "avatar_expand"] as const) {
      expect(enVoice[key]).toBeTruthy();
      expect(zhVoice[key]).toBeTruthy();
      expect(jaVoice[key]).toBeTruthy();
    }
    expect(zhVoice.avatar_toggle).toBe("显示数字人");
  });
});
