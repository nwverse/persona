// Cross-source dedupe for a mid-turn interjection: the transcript bubble that shows
// "Delivered, waiting for this step" and the same message's row in Session.queued are two
// deliveries of one input while the runtime's queue projection lags the transcript. The queue
// claims rows FIFO one-for-one so repeated identical sends never hide a still-waiting copy.
import { describe, expect, it } from "vitest";
import type { UserMessage } from "../../lib/turns";
import { claimDeliveredQueueRows } from "./queue-dedupe";

const msg = (text: string, extra: Partial<UserMessage> = {}): UserMessage => ({
  id: `u-${text}`,
  text,
  images: [],
  queued: true,
  contexts: [],
  ...extra,
});

const row = (text: string) => text;

describe("claimDeliveredQueueRows", () => {
  it("claims the one queue row matching a delivered transcript bubble", () => {
    const claimed = claimDeliveredQueueRows([msg("插话：结束时回复 done2")], [row("插话：结束时回复 done2")]);
    expect([...claimed]).toEqual([0]);
  });

  it("claims only one of two identical queued rows when only one bubble arrived", () => {
    // Two identical sends are still in the queue; the runtime has taken only the oldest one, so
    // its transcript bubble exists while the newer row must stay visible.
    const claimed = claimDeliveredQueueRows(
      [msg("再来一次")],
      [row("再来一次"), row("再来一次")],
    );
    expect([...claimed]).toEqual([0]);
  });

  it("claims both rows when both identical sends have transcript bubbles", () => {
    const claimed = claimDeliveredQueueRows(
      [msg("再来一次"), msg("再来一次")],
      [row("再来一次"), row("再来一次")],
    );
    expect([...claimed]).toEqual([0, 1]);
  });

  it("keeps a different queued row visible and claims by content, not position", () => {
    const claimed = claimDeliveredQueueRows(
      [msg("第二条")],
      [row("第一条"), row("第二条")],
    );
    expect([...claimed]).toEqual([1]);
  });

  it("does not claim rows when the texts differ", () => {
    const claimed = claimDeliveredQueueRows([msg("完全不同的内容")], [row("队列里的另一条")]);
    expect(claimed.size).toBe(0);
  });

  it("matches when the transcript text was clipped with the hub cut note", () => {
    const long = "x".repeat(200);
    const clipped = `${long.slice(0, 120)}\n…（已截断，共 200 字节）`;
    const claimed = claimDeliveredQueueRows([msg(clipped)], [row(long)]);
    expect([...claimed]).toEqual([0]);
  });

  it("matches when the queue preview itself is clipped with an ellipsis", () => {
    const long = "y".repeat(200);
    const preview = `${long.slice(0, 120)}…`;
    const claimed = claimDeliveredQueueRows([msg(long)], [row(preview)]);
    expect([...claimed]).toEqual([0]);
  });

  it("matches an image sent with the message when the counts agree", () => {
    const claimed = claimDeliveredQueueRows(
      [msg("请看图片", { images: [{ id: "img#0", seq: 1, role: "user", kind: "image" }] as UserMessage["images"] })],
      [row("请看图片\n<attached_images>\n/path/to/a.png\n</attached_images>")],
    );
    expect([...claimed]).toEqual([0]);
  });

  it("does not claim a row whose attachment count differs", () => {
    const claimed = claimDeliveredQueueRows(
      [msg("请看图片", { images: [{ id: "img#0", seq: 1, role: "user", kind: "image" }] as UserMessage["images"] })],
      [row("请看图片")],
    );
    expect(claimed.size).toBe(0);
  });

  it("matches file attachments by kind and path regardless of order", () => {
    const files = [
      { kind: "file", path: "/tmp/a.pdf", name: "a.pdf" },
      { kind: "video", path: "/tmp/b.mov", name: "b.mov" },
    ];
    const claimed = claimDeliveredQueueRows(
      [msg("处理附件", { files })],
      [row("处理附件 <persona-file kind=\"video\" path=\"/tmp/b.mov\"/> <persona-file kind=\"file\" path=\"/tmp/a.pdf\"/>")],
    );
    expect([...claimed]).toEqual([0]);
  });

  it("does not claim a row carrying a different file", () => {
    const claimed = claimDeliveredQueueRows(
      [msg("处理附件", { files: [{ kind: "file", path: "/tmp/a.pdf", name: "a.pdf" }] })],
      [row("处理附件 <persona-file kind=\"file\" path=\"/tmp/other.pdf\"/>")],
    );
    expect(claimed.size).toBe(0);
  });

  it("never claims beyond the own queue slice passed by the caller", () => {
    // The caller slices off relayed rows; this guards the index contract.
    const claimed = claimDeliveredQueueRows([msg("来自其他对话")], [row("来自其他对话")]);
    expect([...claimed]).toEqual([0]);
  });

  it("does not match a short message by substring of a longer unrelated row", () => {
    const claimed = claimDeliveredQueueRows([msg("好")], [row("好的，继续执行")]);
    expect(claimed.size).toBe(0);
  });
});
