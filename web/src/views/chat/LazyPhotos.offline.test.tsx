// @vitest-environment jsdom
// The photos' code loads on demand (LazyPhotos.tsx) and cannot offline, where its failure takes the page: a text
// message, whose list of photos is empty, never asks for it.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { parseUserText, type UserMessage } from "../../lib/turns";
import { UserBubble } from "./SegmentView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const asked = vi.hoisted(() => ({ count: 0 }));
vi.mock("./AttachedPhotos", () => {
  asked.count++;
  return { AttachedPhotos: () => <i data-photos /> };
});

const host = document.body.appendChild(document.createElement("div"));
const root = createRoot(host);
afterEach(() => act(() => root.render(null)));

// as ChatView builds the bubble of a message it sends
const sent = (text: string, images: UserMessage["images"] = []): UserMessage => ({ id: "pending:1", ...parseUserText(text), images });
const draw = async (message: UserMessage) => {
  await act(async () => root.render(<UserBubble msg={message} mid="m" sid="s" pending sendState="sending" />));
  await act(() => vi.dynamicImportSettled());
};

it("asks for the photos' code only for a message with a picture", async () => {
  await draw(sent("Continue"));
  expect(host.textContent).toContain("Continue");
  expect(asked.count).toBe(0);
  // sent with a picture: the transcript brings it back as an attached photo, whose code is in by then
  await draw(sent("Look", [{ id: "pending:1#0", seq: 0, role: "user", kind: "image", image: { mime: "image/png", data: "cGhvdG8=" } }]));
  expect(asked.count).toBe(1);
  expect(host.querySelector("[data-photos]")).toBeNull();
  await draw(sent("Look\n<attached_images>\n/p/one.png\n</attached_images>"));
  expect(host.querySelector("[data-photos]")).not.toBeNull();
});
