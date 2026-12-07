import { readFileSync } from "node:fs";
import { expect, it } from "vitest";

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");

it("loads the comments popover on demand while keeping the chip and sent cards eager", () => {
  const card = read("./CommentCard.tsx");
  expect(card).not.toContain('from "react-dom"');
  expect(card).toContain('lazyOverlay(() => import("./CommentsPopover").then((m) => m.CommentsPopover))');
  expect(card).toContain("export const preloadCommentsPopover");
  expect(read("./CommentsPopover.tsx")).toContain('from "react-dom"');
});
