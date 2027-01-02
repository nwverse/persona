// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setConfirmationEnabled } from "../../lib/approval-confirmation";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { resetChatTapGuardForTest } from "./card-tap-guard";
import { InteractionCard } from "./Interactions";

const api = vi.hoisted(() => ({ calls: [] as Array<Record<string, unknown>> }));
vi.mock("../../lib/ops", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ops")>(),
  apiOp: vi.fn(async (_path: string, init: { json: Record<string, unknown> }) => {
    api.calls.push(init.json);
    return {};
  }),
}));
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const base: Interaction = {
  id: "ix_outbound", machine_id: "m", session_id: "s", kind: "permission", tool_name: "message_send",
  summary: "Send note to Ops", outward_write: true, no_hand_back: true,
};

function show(overrides: Partial<Interaction> = {}) {
  const ix = { ...base, ...overrides };
  Object.assign(getState(), {
    interactions: [ix], answered: {},
    sessions: { m: [{ machine_id: "m", session_id: "s", capabilities: { approve: true } } as Session] },
  });
  act(() => root.render(<InteractionCard ix={ix} />));
  return ix;
}

const allowButton = () => host.querySelector<HTMLButtonElement>('[data-permission-action="allow"]')!;
const bodyBlock = () => host.querySelector<HTMLElement>("[data-message-preview-body]");
const flush = async () => { for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); }); };

beforeEach(() => {
  api.calls.length = 0;
  resetChatTapGuardForTest();
  setConfirmationEnabled(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); setConfirmationEnabled(true); });

describe("outbound message completeness on the card", () => {
  it("shows the full multi-paragraph body in place and allows", async () => {
    show({ message_preview: { body: "First.\n\nSecond.\n\nLast marker ZEBRA." } });
    await flush();
    const body = bodyBlock()!;
    expect(body.textContent).toContain("Last marker ZEBRA.");
    expect(body.className).not.toMatch(/line-clamp-/);
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("blocks click and Enter for a truncated body, with confirmation on or off", async () => {
    setConfirmationEnabled(true);
    show({ message_preview: { body: "prefix", truncated: true, attachments: ["a.pdf"] } });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([]);
    // The confirmation panel must not open for a body that cannot be approved.
    expect(host.querySelector("[data-permission-action='confirm']")).toBeNull();

    setConfirmationEnabled(false);
    const card = host.querySelector<HTMLElement>("[data-card-keys]")!;
    act(() => card.focus());
    await act(async () => {
      card.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(api.calls).toEqual([]);
  });

  it("blocks a missing body but keeps Deny available", async () => {
    show({ message_preview: { body: "   " } });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    const deny = [...host.querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent?.startsWith(t("chat-interactions.deny")))!;
    act(() => deny.click());
    await flush();
    expect(api.calls.at(-1)).toMatchObject({ allow: false });
  });

  it("shows subject and every attachment name for a textless complete preview and allows", async () => {
    show({ message_preview: { subject: "Weekly digest", attachments: ["quarterly-report.pdf", "budget.xlsx"] } });
    await flush();
    expect(host.querySelector("[data-message-preview-subject]")?.textContent).toContain("Weekly digest");
    const names = host.querySelector("[data-message-preview-attachments]")?.textContent ?? "";
    expect(names).toContain("quarterly-report.pdf");
    expect(names).toContain("budget.xlsx");
    expect(host.querySelector("[data-message-preview-no-body]")).not.toBeNull();
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("shows the edited draft after collapsing the editor and submits that text", async () => {
    show({ editable_text: "Original draft", message_preview: { body: "Original draft" } });
    await flush();
    const editButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.edit_text")))!;
    act(() => editButton.click());
    await flush();
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-permission-text] textarea")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(textarea, "New draft ZEBRA");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const hideButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.hide_edit")))!;
    act(() => hideButton.click());
    await flush();
    expect(bodyBlock()?.textContent).toBe("New draft ZEBRA");
    act(() => allowButton().click());
    await flush();
    expect(api.calls.at(-1)).toMatchObject({ allow: true, edited_text: "New draft ZEBRA" });
  });

  it("falls back to the canonical preview body when the edited draft is blank", async () => {
    show({ editable_text: "Original draft", message_preview: { body: "Original draft" } });
    await flush();
    const editButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.edit_text")))!;
    act(() => editButton.click());
    await flush();
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-permission-text] textarea")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(textarea, "   ");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const hideButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.hide_edit")))!;
    act(() => hideButton.click());
    await flush();
    expect(bodyBlock()?.textContent).toBe("Original draft");
    expect(allowButton().disabled).toBe(true);
  });

  it("keeps truncation metadata visible and allows the complete editable draft", async () => {
    show({
      editable_text: "Complete draft ZEBRA",
      message_preview: { body: "cut prefix", truncated: true, truncation_reason: "preview_cap", original_runes: 9001 },
    });
    await flush();
    expect(bodyBlock()?.textContent).toBe("Complete draft ZEBRA");
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    const note = host.querySelector("[data-message-preview-truncated-note]")!;
    expect(note.textContent).toContain(t("approval-action.message_preview_truncated_reason_preview_cap"));
    expect(note.textContent).not.toContain("preview_cap");
    expect(note.textContent).toContain("9001");
    expect(note.getAttribute("data-message-preview-truncation-reason")).toBe("preview_cap");
    expect(note.getAttribute("data-message-preview-original-runes")).toBe("9001");
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });
});

it("shows subject, body and attachment names together when the message has text", async () => {
  show({
    message_preview: {
      subject: "Weekly digest",
      body: "Please review the report.",
      attachments: ["report.pdf", "report.pdf"],
    },
  });
  await flush();
  const block = host.querySelector("[data-message-preview]")!;
  expect(block.querySelector("[data-message-preview-subject]")?.textContent).toContain("Weekly digest");
  expect(block.querySelector("[data-message-preview-body]")?.textContent).toContain("Please review the report.");
  const attachments = block.querySelector("[data-message-preview-attachments]")!.textContent ?? "";
  expect(attachments.match(/report\.pdf/g)).toHaveLength(2);
  expect(allowButton().disabled).toBe(false);
});

describe("non-message outward writes and exact owner proposals", () => {
  it("blocks connector and proxy writes without a canonical preview even with a visible summary", async () => {
    for (const tool_name of [
      "personaphone_run_task", "personaphone_steer_task", "chatgpt_write", "cursorcloud_launch",
      "monday_create_item", "monday_update_status", "jira_create_issue", "linear_create_issue",
      "chatgpt_plugin_install", "chatgpt_plugin_uninstall", "notion_write_page", "study_change_review_status",
    ]) {
      for (const requires_review of [false, true]) {
        api.calls.length = 0;
        show({
          id: `ix_connector_${tool_name}_${requires_review}`, tool_name, outward_write: true, decision_class: "outward",
          requires_review, summary: "Create item in board 7\nTitle: Ship the release",
          tool_input: { board_id: 7, name: "Ship the release" },
        });
        await flush();
        expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
        expect(allowButton().disabled).toBe(true);
        act(() => allowButton().click());
        await flush();
        expect(api.calls).toEqual([]);
      }
    }
  });

  it("blocks opaque proxy wrappers and extension speech, push and follow-up actions without a canonical preview", async () => {
    const longPrompt = `Send a follow-up (a new run) to Cursor agent agent_1:\n${"x".repeat(1500)}\n…`;
    expect(longPrompt.length).toBeGreaterThan(1500);
    const cases: Array<[string, string]> = [
      ["chatgpt_write", "Calls Example Mail · send_message on Example Mail\n\nTo: owner@example.com\nBody: Ship the release"],
      ["homeassistant_say", "Say on the living room speaker: The laundry is done"],
      ["cursorcloud_followup", longPrompt],
      ["cursorcloud_launch", `Launch a cloud agent:\n${"x".repeat(1500)}\n…`],
      ["rayneo_push", "Ship the release\nShort card people nearby may see"],
      ["app_call_tool", "Call the wrapped connector tool"],
      ["mcp_invoke", "Invoke the wrapped connector action"],
    ];
    for (const [tool_name, summary] of cases) {
      api.calls.length = 0;
      show({
        id: `ix_opaque_${tool_name}`, tool_name, outward_write: true, decision_class: "outward", summary,
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("still blocks message-send actions that carry only a summary and no preview", async () => {
    for (const tool_name of ["mcp__unknown__send_message", "telegram_send", "slack_post_message", "team_broadcast"]) {
      api.calls.length = 0;
      show({
        id: `ix_message_${tool_name}`, tool_name, outward_write: true, decision_class: "outward",
        summary: "Send the update to the team",
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("still blocks comment and review connector writes without a canonical preview", async () => {
    for (const tool_name of [
      "github_comment", "github_review", "gitlab_comment", "gitea_comment", "graft_comment",
      "jira_comment", "linear_comment",
    ]) {
      api.calls.length = 0;
      show({
        id: `ix_comment_${tool_name}`, tool_name, outward_write: true, decision_class: "outward",
        summary: "Comment on owner/repo#123\n\nLooks good to ship",
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a non-message connector write whose summary was cut by the server card limit", async () => {
    api.calls.length = 0;
    show({
      id: "ix_connector_cut", tool_name: "monday_create_item", outward_write: true, decision_class: "outward",
      summary: "Create item in board 7\n\n\uFF08\u540E\u9762\u8FD8\u6709 120 \u5B57\uFF0C\u5361\u7247\u53EA\u663E\u793A\u524D 16000 \u5B57\uFF09",
      tool_input: { board_id: 7, name: "Ship the release" },
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([]);
  });

  it("fails closed for a localized non-ASCII connector title without a gated command", async () => {
    api.calls.length = 0;
    show({
      id: "ix_localized_title", tool_name: "\u98DE\u4E66", outward_write: true, decision_class: "outward",
      summary: "Send a message to the team",
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([]);
  });

  it("blocks connector writes for every gated command value and keeps the built-in gated command boundary", async () => {
    for (const gated_command of [null, undefined, "", { risk: "write", references: ["lark"], line_count: 1 }]) {
      api.calls.length = 0;
      show({
        id: `ix_connector_gated_${String(gated_command)}`, tool_name: "monday_create_item", outward_write: true,
        summary: "Create item in board 7", gated_command: gated_command as never,
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
    for (const gated_command of [null, undefined]) {
      api.calls.length = 0;
      show({
        id: `ix_builtin_gated_${String(gated_command)}`, tool_name: "Bash", outward_write: true,
        summary: "Run the command", gated_command: gated_command as never,
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
      expect(allowButton().disabled).toBe(false);
    }
    for (const gated_command of ["", { risk: "write", references: ["lark"], line_count: 1 }]) {
      api.calls.length = 0;
      show({
        id: `ix_builtin_gated_${typeof gated_command}`, tool_name: "Bash", outward_write: true,
        summary: "Run the command", gated_command: gated_command as never,
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
    }
  });

  it("allows a taint pivot shell outward write with no gated command or message metadata, even when review is required", async () => {
    for (const tool_name of ["Bash", "exec_command", "shell"]) {
      api.calls.length = 0;
      show({
        id: `ix_taint_${tool_name}`, tool_name, outward_write: true, decision_class: "outward", requires_review: true,
        summary: "Tainted session (external content) requested shell pivot: git push origin main",
        tool_input: { command: "git push origin main" },
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
      expect(allowButton().disabled).toBe(false);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([{ allow: true }]);
    }
  });

  it("allows a built-in device control outward write with no gated command or message metadata", async () => {
    show({
      id: "ix_computer_run", tool_name: "computer_run", outward_write: true, decision_class: "outward",
      summary: "Run the device action", tool_input: { action: "tap" },
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("allows an exact owner proposal without a preview and keeps owner reply enabled", async () => {
    show({
      id: "ix_owner", tool_name: "message_send", outward_write: true, owner_proposal: true,
      approval_batch_id: "batch_1", owner_approval_phrases: ["approve"],
      summary: "Exact owner proposal", no_hand_back: true,
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
    const reply = host.querySelector<HTMLButtonElement>('[data-permission-action="reply"]')!;
    expect(reply.disabled).toBe(false);
    act(() => reply.click());
    await flush();
    expect(api.calls.at(-1)).toMatchObject({ text: "approve", approval_reply_to: "ix_owner" });

    api.calls.length = 0;
    show({
      id: "ix_owner_tool", tool_name: "propose_external_actions", outward_write: true, owner_proposal: true,
      summary: "Exact owner proposal", no_hand_back: true,
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
  });

  it("still blocks an exact owner proposal that carries a blank editable draft string", async () => {
    show({
      id: "ix_owner_blank", tool_name: "propose_external_actions", outward_write: true, owner_proposal: true,
      editable_text: "   ", approval_batch_id: "batch_1", summary: "Exact owner proposal", no_hand_back: true,
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([]);
  });

  it("still blocks a real message card missing a preview and a non-blank draft", async () => {
    for (const tool_name of ["message_send", "larkx_send", "mail_send", "collab_send"]) {
      api.calls.length = 0;
      show({ id: `ix_missing_${tool_name}`, tool_name, outward_write: true });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a degraded gated Lark card without a preview", async () => {
    for (const tool_name of ["飞书", "Bash"]) { // i18n-ignore: server-supplied gated command title
      api.calls.length = 0;
      show({
        id: `ix_lark_${tool_name}`, tool_name, outward_write: true, decision_class: "outward",
        summary: "Send a message to a Lark chat",
        gated_command: { risk: "write", references: ["lark"], line_count: 1 },
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a generic MCP outward connector and an outward write with no visible summary", async () => {
    for (const tool_name of ["mcp__feishu__send_message", "mcp__slack__post_message", "mcp__unknown__send_note", "remote_vcs"]) {
      api.calls.length = 0;
      show({
        id: `ix_connector_${tool_name}`, tool_name, outward_write: true, decision_class: "outward",
        summary: tool_name === "remote_vcs" ? "   " : undefined,
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a built-in non-message outward write that carries a blank draft or message metadata", async () => {
    for (const tool_name of ["Bash", "computer_run"]) {
      for (const extra of [
        { editable_text: "   " },
        { sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
        { default_sender: "larkcli:bot" },
        { draft_sha256: "abc123" },
      ]) {
        api.calls.length = 0;
        show({ id: `ix_meta_${tool_name}`, tool_name, outward_write: true, summary: "Outward write", ...extra });
        await flush();
        expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
        expect(allowButton().disabled).toBe(true);
        act(() => allowButton().click());
        await flush();
        expect(api.calls).toEqual([]);
      }
    }
  });
});

describe("outbound review state on the card", () => {
  const connector = {
    tool_name: "monday_create_item", decision_class: "outward",
    summary: "Create item in board 7\nTitle: Ship the release", tool_input: { board_id: 7 },
  };

  it("allows a complete declared external operation on the full card with no message preview block", async () => {
    api.calls.length = 0;
    show({ id: "ix_complete", ...connector, outward_write: true, outbound_review_state: "external_operation_complete" });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("blocks a declared complete external operation with a blank summary and every fail-closed state", async () => {
    for (const [id, overrides] of [
      ["ix_complete_blank", { ...connector, outward_write: true, summary: "   \n\t", outbound_review_state: "external_operation_complete" }],
      ["ix_incomplete", { ...connector, outward_write: true, outbound_review_state: "external_operation_incomplete" }],
      ["ix_opaque", { ...connector, outward_write: true, outbound_review_state: "opaque_agent_proxy" }],
      ["ix_unknown", { ...connector, outward_write: true, outbound_review_state: "unknown" }],
      ["ix_future", { ...connector, outward_write: true, outbound_review_state: "vendor_future" }],
      ["ix_explicit_null", { ...connector, outward_write: true, outbound_review_state: null }],
    ] as Array<[string, Partial<Interaction>]>) {
      api.calls.length = 0;
      show({ id, ...overrides });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("does not exempt a declared message card, gated command, outward channel or message metadata without a preview", async () => {
    for (const [id, overrides] of [
      ["ix_message_missing", { ...connector, outward_write: true, outbound_review_state: "message" }],
      ["ix_complete_gated", { ...connector, outward_write: true, summary: "Run the command", outbound_review_state: "external_operation_complete", gated_command: { risk: "write", line_count: 1 } }],
      ["ix_complete_channel", { ...connector, tool_name: "message_send", outward_write: true, outbound_review_state: "external_operation_complete" }],
      ["ix_complete_metadata", { ...connector, outward_write: true, outbound_review_state: "external_operation_complete", editable_text: "   " }],
    ] as Array<[string, Partial<Interaction>]>) {
      api.calls.length = 0;
      show({ id, ...overrides });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("allows a declared message card with a complete canonical preview", async () => {
    api.calls.length = 0;
    show({ id: "ix_message_preview", tool_name: "message_send", outward_write: true, outbound_review_state: "message", message_preview: { body: "Complete message body" } });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });
});
