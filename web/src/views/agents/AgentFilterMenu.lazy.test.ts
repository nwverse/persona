import { readFileSync } from "node:fs";
import { expect, it } from "vitest";

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");

it("loads the Agents filter menu on demand while keeping its button and chips eager", () => {
  const controls = read("./AgentChatListControls.tsx");
  expect(controls).not.toContain("<Menu anchor=");
  expect(controls).toContain('lazyOverlay(() => import("./AgentFilterMenu").then((m) => m.AgentFilterMenu))');
  expect(controls).toContain("export const preloadAgentFilterMenu");
  expect(read("./AgentFilterMenu.tsx")).toContain("<Menu anchor=");
});
