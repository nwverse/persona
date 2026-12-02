// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const request = vi.hoisted(() => vi.fn());
vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: request }));

import { setToken } from "./api";
import { initI18n } from "../i18n";
import { requestTranslation, resetTranslateForTests, translateMail, translateReply, translationOf } from "./translate";

let owner = 0;
beforeEach(async () => {
  await initI18n("en");
  resetTranslateForTests();
  setToken(`test-reply-translation-${++owner}`);
  request.mockReset();
  request.mockResolvedValue({ text: "A translated reply" });
});
afterEach(() => {
  vi.useRealTimers();
});

describe("reply translation cache", () => {
  it("shares both pending and completed requests without another model call", async () => {
    let resolve!: (value: { text: string }) => void;
    request.mockReturnValue(new Promise((done) => { resolve = done; }));
    const first = translateReply("Original **reply**", "zh-Hans", "assistant");
    expect(translateReply("Original **reply**", "zh-Hans", "assistant")).toBe(first);
    expect(request).toHaveBeenCalledExactlyOnceWith("/translate/message", {
      method: "POST", json: { text: "Original **reply**", target: "zh-Hans" },
      headers: { "X-Persona-Manager": "assistant" },
    });
    resolve({ text: "A translated reply" });
    await expect(first).resolves.toBe("A translated reply");
    await translateReply("Original **reply**", "zh-Hans", "assistant");
    expect(request).toHaveBeenCalledTimes(1);
  });

  it("partitions source edits, target languages, managers and signed-in owners", async () => {
    await translateReply("Original", "en", "assistant");
    await translateReply("Edited", "en", "assistant");
    await translateReply("Original", "ja", "assistant");
    await translateReply("Original", "en", "other-assistant");
    setToken("test-another-owner");
    await translateReply("Original", "en", "assistant");
    expect(request).toHaveBeenCalledTimes(5);
  });

  it("does not cache failures or empty translations, so an explicit retry can succeed", async () => {
    request.mockRejectedValueOnce(new Error("Offline")).mockResolvedValueOnce({ text: " " });
    await expect(translateReply("Original", "en", "assistant")).rejects.toThrow("Offline");
    await expect(translateReply("Original", "en", "assistant")).rejects.toThrow("Translation failed");
    await expect(translateReply("Original", "en", "assistant")).resolves.toBe("A translated reply");
    expect(request).toHaveBeenCalledTimes(3);
  });
});

describe("mail and chat translation credential isolation", () => {
  it("does not serve a previous credential's cached mail translation after switching accounts", async () => {
    request
      .mockResolvedValueOnce({ subject: "Subject A", text: "Body A" })
      .mockResolvedValueOnce({ subject: "Subject B", text: "Body B" });

    expect(await translateMail("acc1", 504, "INBOX", "zh-Hans")).toEqual({ subject: "Subject A", text: "Body A" });
    setToken("test-mail-other-owner");
    expect(await translateMail("acc1", 504, "INBOX", "zh-Hans")).toEqual({ subject: "Subject B", text: "Body B" });
    expect(request).toHaveBeenCalledTimes(2);
  });

  it("clears chat translations on credential change and ignores stale in-flight batches without wedging the new flush", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let resolveA!: (value: { texts: string[] }) => void;
    request
      .mockReturnValueOnce(new Promise<{ texts: string[] }>((done) => { resolveA = done; }))
      .mockResolvedValueOnce({ texts: ["译B"] });

    requestTranslation("Hello from A", "zh-Hans");
    await vi.advanceTimersByTimeAsync(350);
    expect(request).toHaveBeenCalledTimes(1);

    // Switch credentials while user A's batch is still in flight, then queue a message for user B.
    setToken("test-chat-other-owner");
    requestTranslation("Hello from B", "zh-Hans");

    // Stale response for user A must not populate user B's cache or cancel user B's flush timer.
    resolveA({ texts: ["译A"] });
    await Promise.resolve();
    await Promise.resolve();
    expect(translationOf("Hello from A", "zh-Hans")).toBeUndefined();

    await vi.advanceTimersByTimeAsync(350);
    expect(request).toHaveBeenCalledTimes(2);
    expect(translationOf("Hello from B", "zh-Hans")).toBe("译B");

    // Subsequent sign-out clears cached chat translations immediately.
    setToken("");
    expect(translationOf("Hello from B", "zh-Hans")).toBeUndefined();
  });
});
