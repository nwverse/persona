// @vitest-environment jsdom
// An Agent's avatar draws its letter until the vendor and engine tables are in (ui/CodingAgentAvatar.tsx avatarParts,
// #18057), then its mark and its engine's badge, in the same box. This file does not load the tables ahead.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { avatarParts, CodingAgentAvatar } from "./CodingAgentAvatar";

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

describe("CodingAgentAvatar before its tables are in", () => {
  it("draws the letter in the avatar's box first, then the mark and the engine badge", async () => {
    act(() => root.render(<CodingAgentAvatar session={{ agent: "codex", model: "gpt-5.4", host: "orca" }} size={24} markSize={14} ring="canvas" />));
    const avatar = () => host.querySelector<HTMLElement>("[data-coding-agent-avatar]")!;
    expect(avatar().dataset.codingAgentAvatar).toBe("letter");
    expect(avatar().style.width).toBe("24px");
    expect(host.querySelector("[data-engine-badge]")).toBeNull();
    await act(() => avatarParts.load());
    expect(avatar().dataset.codingAgentAvatar).toBe("codex");
    expect(avatar().style.width).toBe("24px");
    expect(host.querySelector<HTMLElement>("[data-engine-badge]")?.dataset.engineBadge).toBe("orca");
  });
});
