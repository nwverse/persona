// A voice call asked for from outside its page (#20818's web side): taken once, by its conversation only, and not after
// it waited too long; a newer request replaces an older one, and listeners hear each.
import { afterEach, describe, expect, it, vi } from "vitest";
import { onVoiceRequest, requestVoiceCall, takeVoiceCall } from "./voice-request";

afterEach(() => vi.useRealTimers());

describe("a voice call requested from outside its page", () => {
  it("is taken once, by its own conversation", () => {
    requestVoiceCall("server", "conv_1");
    expect(takeVoiceCall("server", "conv_2")).toBe(false);
    expect(takeVoiceCall("server", "conv_1")).toBe(true);
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
  });

  it("is not taken after it waited too long, and a newer one replaces it", () => {
    vi.useFakeTimers();
    requestVoiceCall("server", "conv_1");
    vi.advanceTimersByTime(21_000);
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
    requestVoiceCall("server", "conv_1");
    requestVoiceCall("server", "conv_2");
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
    expect(takeVoiceCall("server", "conv_2")).toBe(true);
  });

  it("tells its listeners", () => {
    const heard = vi.fn();
    const off = onVoiceRequest(heard);
    requestVoiceCall("server", "conv_1");
    off();
    requestVoiceCall("server", "conv_1");
    expect(heard).toHaveBeenCalledTimes(1);
    takeVoiceCall("server", "conv_1");
  });
});
