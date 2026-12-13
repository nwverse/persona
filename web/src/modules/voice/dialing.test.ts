// A call pressed where there is no conversation yet (docs/assistant/voice.md 6.14): the press's audio waits for the
// conversation the page opens, however long that takes, and the conversation's page then has DIALING_TAKE_MS to start
// the call with it. Cancel, a refused start or the time running out close that audio and leave nothing to start.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { takeVoiceCall } from "../../lib/voice-request";
import type { VoiceContexts } from "./audio-contexts";
import { dial, DIALING_TAKE_MS, hangUp, takeDialing } from "./dialing";

const contexts = () => {
  const ctx = () => ({ close: vi.fn(async () => {}), resume: vi.fn(async () => {}) });
  return { capture: ctx(), player: ctx() } as unknown as VoiceContexts & { capture: { close: ReturnType<typeof vi.fn> } };
};

/** An `open` the test settles: what the page's start would answer, after as long as the test says. */
function opening() {
  let settle!: (c: { machine_id: string; session_id: string } | null) => void;
  let wanted!: () => boolean;
  const open = vi.fn((w: () => boolean) => {
    wanted = w;
    return new Promise<{ machine_id: string; session_id: string } | null>((r) => (settle = r));
  });
  return { open, settle: (c: { machine_id: string; session_id: string } | null) => settle(c), wanted: () => wanted() };
}

const flush = () => vi.advanceTimersByTimeAsync(0);

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  hangUp();
  vi.useRealTimers();
});

describe("a call pressed before its conversation exists", () => {
  it("keeps the press's audio while the conversation takes longer than a hand-off's 20 s to open, then hands it over", async () => {
    const audio = contexts();
    const o = opening();
    dial("Persona", o.open, () => audio);
    expect(o.open).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(45_000); // a cold start of the conversation's computer
    expect(o.wanted()).toBe(true);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    // the request counts from now: the page still has its full time
    await vi.advanceTimersByTimeAsync(DIALING_TAKE_MS - 1_000);
    expect(takeVoiceCall("server", "c1")).toBe(true);
    expect(takeDialing("server", "c1")).toBe(audio);
    expect(audio.capture.close).not.toHaveBeenCalled(); // the call owns it now
    expect(takeDialing("server", "c1")).toBeUndefined();
  });

  it("hands the audio only to the conversation it opened", async () => {
    const o = opening();
    const audio = contexts();
    dial("Persona", o.open, () => audio);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    expect(takeDialing("server", "other")).toBeUndefined();
    expect(takeVoiceCall("server", "c1")).toBe(true); // as its page does, before it takes the audio
    expect(takeDialing("server", "c1")).toBe(audio);
  });

  it("is no longer wanted once cancelled while the conversation opens, and closes its audio", async () => {
    const o = opening();
    const audio = contexts();
    const d = dial("Persona", o.open, () => audio);
    hangUp(d);
    expect(o.wanted()).toBe(false);
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    expect(takeVoiceCall("server", "c1")).toBe(false);
    expect(takeDialing("server", "c1")).toBeUndefined();
  });

  it("takes its request back when cancelled on the conversation's page, so that page does not start it later", async () => {
    const o = opening();
    const d = dial("Persona", o.open, contexts);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    hangUp({ ...d, mid: "server", sid: "c1" }); // a stale copy ends nothing
    expect(takeDialing("server", "c1")).toBeDefined();
    const again = opening();
    const audio = contexts();
    const next = dial("Persona", again.open, () => audio);
    again.settle({ machine_id: "server", session_id: "c2" });
    await flush();
    hangUp();
    expect(takeVoiceCall("server", "c2")).toBe(false);
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(next.label).toBe("Persona");
  });

  it("ends when the start is refused or fails", async () => {
    const refused = opening();
    const audio = contexts();
    dial("Persona", refused.open, () => audio);
    refused.settle(null);
    await flush();
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(refused.wanted()).toBe(false);
    const failed = contexts();
    dial("Persona", () => Promise.reject(new Error("offline")), () => failed);
    await flush();
    expect(failed.capture.close).toHaveBeenCalledTimes(1);
  });

  it("ends when the conversation's page never takes it", async () => {
    const o = opening();
    const audio = contexts();
    dial("Persona", o.open, () => audio);
    o.settle({ machine_id: "server", session_id: "c3" });
    await flush();
    await vi.advanceTimersByTimeAsync(DIALING_TAKE_MS + 1);
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(takeDialing("server", "c3")).toBeUndefined();
    expect(takeVoiceCall("server", "c3")).toBe(false);
  });

  it("ends the call on its way when another is pressed", () => {
    const first = contexts();
    dial("Persona", opening().open, () => first);
    dial("Persona", opening().open, contexts);
    expect(first.capture.close).toHaveBeenCalledTimes(1);
  });
});
