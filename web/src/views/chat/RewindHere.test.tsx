// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { rewindPointAction } from "../shell/chat/ReplyBar";
import { ChatActionsContext, type ChatActions } from "./chat-actions";
import { RefusedTurnRecovery, RewindHere } from "./RewindHere";
import { projectRewind, REWIND_REGION, REWIND_TURN, rewindPlacementBinding } from "./rewind-placements";

const placements = vi.hoisted(() => ({ current: undefined as unknown }));
vi.mock("../../lib/ui-placements-client", async (original) => ({ ...(await original<object>()), usePublicUIPlacements: () => placements.current }));
const regions = ["web:regular", "web:compact"].map((scope) => ({ scope, region_id: REWIND_REGION, entries: [{ id: REWIND_TURN, binding: { hosts: ["web"] }, visibility: "pinned" }] }));
const turnedOn = { layout: { baseline: regions, overrides: [] }, recommendation: { baseline: regions } };

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
let opened: (string | undefined)[];
const chat = (over: Partial<ChatActions> = {}): ChatActions =>
  ({ draftKey: "m/s", title: "", canCompose: true, speaker: "Persona", images: () => [], rewindPoint: { open: (id?: string) => { opened.push(id); } }, ...over }) as unknown as ChatActions;
const show = (node: ReactNode, actions: ChatActions | null = chat()) => act(() => root.render(<ChatActionsContext.Provider value={actions}>{node}</ChatActionsContext.Provider>));
const buttons = () => [...host.querySelectorAll("button")];

beforeEach(() => { opened = []; placements.current = undefined; host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(() => { act(() => root.unmount()); host.remove(); });

describe("Rewind to here outside a message's menu", () => {
  it("is hidden until it is turned on in Interface Layout", () => {
    show(<RewindHere itemId="sup#0" />);
    expect(buttons()).toEqual([]);
    expect(projectRewind(undefined, "regular")).toEqual({ showTurn: false });
    expect(rewindPlacementBinding.entries[REWIND_TURN].defaultVisibility).toBe("hidden");
  });

  it("opens the confirmation of the turn, and is not there without the capability or a line to name", () => {
    placements.current = turnedOn;
    show(<RewindHere itemId="sup#0" />);
    act(() => buttons()[0].click());
    expect(opened).toEqual(["sup#0"]);
    show(<RewindHere itemId="sup#0" />, chat({ rewindPoint: undefined }));
    expect(buttons()).toEqual([]);
    show(<RewindHere itemId="line12#0" />);
    expect(buttons()).toEqual([]);
  });

  it("offers a refused turn's way out, and nothing when the error names no line of the chat", () => {
    show(<RefusedTurnRecovery itemId="refusal#0" />);
    expect(buttons().map((b) => b.textContent)).toEqual([t("chat-rewind-list.refused_action")]);
    act(() => buttons()[0].click());
    expect(opened).toEqual(["refusal#0"]);
    show(<RefusedTurnRecovery itemId="err-turn:u1#0:API Error" />);
    expect(buttons()).toEqual([]);
  });

  it("works for the error over the composer, which has no chat context", () => {
    show(<RefusedTurnRecovery itemId="refusal#0" rewind={{ open: (id) => { opened.push(id); } }} />, null);
    act(() => buttons()[0].click());
    expect(opened).toEqual(["refusal#0"]);
  });
});

describe("rewindPointAction", () => {
  it("is one row for any message or reply, off only where the point is out of reach", () => {
    const [row] = rewindPointAction("a1#0", chat(), "");
    expect(row).toMatchObject({ key: "rewind", label: t("rewind.menu"), disabled: false });
    expect(row.children).toBeUndefined();
    void row.onSelect();
    expect(opened).toEqual(["a1#0"]);
    expect(rewindPointAction("u1#0", chat(), "before_compact")[0]).toMatchObject({ disabled: true, hint: t("chat-rewind-edit.block_before_compact") });
    expect(rewindPointAction("u1#0", chat({ viewingHistory: true }), "")).toEqual([]);
    expect(rewindPointAction("u1#0", chat({ rewindPoint: undefined }), "")).toEqual([]);
  });
});
