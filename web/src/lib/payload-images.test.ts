// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearPayloadImages,
  deletePayloadImageNamespace,
  flushPayloadImages,
  payloadImageWriteFailureCount,
  readPayloadImages,
  resetPayloadImagesForTests,
  savePayloadImages,
} from "./payload-images";

const images = [{ mime: "image/png", data: "QUJD" }];

beforeEach(async () => {
  vi.restoreAllMocks();
  await resetPayloadImagesForTests();
  await clearPayloadImages();
});

afterEach(async () => {
  await resetPayloadImagesForTests();
});

describe("durable payload image writes", () => {
  it("reports a failed commit and clears the failure only after a successful retry", async () => {
    const put = vi.spyOn(IDBObjectStore.prototype, "put").mockImplementationOnce(() => {
      throw new DOMException("synthetic quota failure", "QuotaExceededError");
    });
    await savePayloadImages("outbox", "failed-record", images);
    expect(await flushPayloadImages()).toBe(false);
    expect(payloadImageWriteFailureCount()).toBe(1);

    put.mockRestore();
    await savePayloadImages("outbox", "failed-record", images);
    expect(await flushPayloadImages()).toBe(true);
    expect(payloadImageWriteFailureCount()).toBe(0);
    await expect(readPayloadImages("outbox", "failed-record")).resolves.toEqual(images);
  });

  it("deletes only the exact quote namespace, not a sibling conversation sharing a prefix", async () => {
    await savePayloadImages("quote:synthetic/session", "quote-a", images);
    await savePayloadImages("quote:synthetic/session-two", "quote-b", images);
    await deletePayloadImageNamespace("quote:synthetic/session");

    await expect(readPayloadImages("quote:synthetic/session", "quote-a")).resolves.toBeUndefined();
    await expect(readPayloadImages("quote:synthetic/session-two", "quote-b")).resolves.toEqual(images);
  });
});
