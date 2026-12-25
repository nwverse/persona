import { describe, expect, it } from "vitest";
import type { UserMessage } from "../../lib/turns";
import { queuedRowMatchesMessage, sameWords } from "./queue-dedupe";

const msg = (text: string, extra: Partial<UserMessage> = {}): UserMessage => ({
  id: `u-${text}`,
  text,
  images: [],
  queued: true,
  contexts: [],
  ...extra,
});

describe("sameWords prefix rule", () => {
  it("requires exact equality without a truncation marker", () => {
    expect(sameWords("帮我看看这个日志有没有报错", "帮我看看这个日志有没有报错，有的话修掉")).toBe(false);
  });

  it("accepts exact equality", () => {
    expect(sameWords("插话：结束时回复 done2", "插话：结束时回复 done2")).toBe(true);
  });

  it("accepts a prefix when the transcript side carries the hub cut note", () => {
    const long = "x".repeat(200);
    const clipped = `${long.slice(0, 120)}\n…（已截断，共 200 字节）`;
    expect(sameWords(clipped, long)).toBe(true);
  });

  it("accepts a prefix when the queue preview ends in an ellipsis", () => {
    const long = "y".repeat(200);
    const preview = `${long.slice(0, 120)}…`;
    expect(sameWords(preview, long)).toBe(true);
  });

  it("does not accept a short prefix below the minimum length even with an ellipsis", () => {
    expect(sameWords("好的…", "好的，继续")).toBe(false);
  });

  it("does not treat a normal sentence ending with … as a preview unless it is a prefix", () => {
    expect(sameWords("这是一个正常的句子结尾带省略号……", "这是另一条完全不同的内容")).toBe(false);
  });

  it("rejects a plain prefix when only the longer side is clipped", () => {
    expect(sameWords("abcdefgh", "abcdefgh more…")).toBe(false);
  });
});

describe("queuedRowMatchesMessage", () => {
  it("checks photo counts and available paths even for image-only sends", () => {
    const raw = "请看图片\n<attached_images>\n/a.png\n</attached_images>";
    expect(queuedRowMatchesMessage(raw, msg("请看图片", { photos: ["/a.png"] }))).toBe(true);
    expect(queuedRowMatchesMessage(raw, msg("请看图片", { photos: ["/b.png"] }))).toBe(false);
    expect(queuedRowMatchesMessage(raw, msg("请看图片"))).toBe(false);
    expect(queuedRowMatchesMessage(raw, msg("请看图片", { images: [{ id: "img", seq: 1, role: "user", kind: "image" }] }))).toBe(true);
  });

  it("compares file kind and path along with text", () => {
    const input = msg("Review", { files: [{ kind: "file", path: "/a.pdf", name: "a.pdf" }] });
    expect(queuedRowMatchesMessage('Review <persona-file kind="file" path="/a.pdf"/>', input)).toBe(true);
    expect(queuedRowMatchesMessage('Review <persona-file kind="file" path="/b.pdf"/>', input)).toBe(false);
    expect(queuedRowMatchesMessage("Review", input)).toBe(false);
  });
});
