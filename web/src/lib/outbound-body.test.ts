import { describe, expect, it } from "vitest";
import { isOutwardCard, outboundApprovalAllowed, outboundBodyReview, parseOutboundReviewState } from "./outbound-body";
import type { Interaction } from "./types";

const base: Interaction = {
  id: "ix", machine_id: "m", session_id: "s", kind: "permission", tool_name: "message_send",
};
const ordinary: Interaction = { ...base, tool_name: "Bash" };
const OUTWARD_CHANNELS = ["message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli"];

describe("outboundBodyReview", () => {
  it("shows a complete body and allows it", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "first\n\nlast ZEBRA" } });
    expect(r?.blocked).toBe(false);
    expect(r?.body).toContain("last ZEBRA");
    expect(outboundApprovalAllowed({ ...base, message_preview: { body: "ok" } })).toBe(true);
  });

  it("blocks a truncated preview without an editable draft, even with attachments", () => {
    const ix: Interaction = { ...base, message_preview: { body: "prefix", truncated: true, attachments: ["a.pdf"] } };
    const r = outboundBodyReview(ix);
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_truncated");
    expect(outboundApprovalAllowed(ix)).toBe(false);
  });

  it("blocks truncation without an original rune count", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "prefix", truncated: true } });
    expect(r?.blocked).toBe(true);
  });

  it("allows a complete attachment-only preview and lists every name", () => {
    const r = outboundBodyReview({ ...base, message_preview: { attachments: ["a.pdf", "b.xlsx"] } });
    expect(r?.blocked).toBe(false);
    expect(r?.textless).toBe(true);
    expect(r?.attachments).toEqual(["a.pdf", "b.xlsx"]);
  });

  it("allows a complete subject-only preview", () => {
    const r = outboundBodyReview({ ...base, message_preview: { subject: "Weekly", body: "" } });
    expect(r?.blocked).toBe(false);
    expect(r?.subject).toBe("Weekly");
    expect(r?.textless).toBe(true);
  });

  it("blocks a complete preview with no body, subject, attachments or draft", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "   " } });
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
  });

  it("treats a complete editable draft as the trusted full text even if the preview was cut, keeping its metadata", () => {
    const ix: Interaction = {
      ...base,
      editable_text: "full draft",
      message_preview: { body: "cut", truncated: true, truncation_reason: "preview_cap", original_runes: 9001 },
    };
    const r = outboundBodyReview(ix);
    expect(r?.blocked).toBe(false);
    expect(r?.truncated).toBe(true);
    expect(r?.truncationReason).toBe("preview_cap");
    expect(r?.originalRunes).toBe(9001);
    expect(outboundApprovalAllowed(ix)).toBe(true);
  });

  it("blocks a message card missing a preview and a non-blank editable draft", () => {
    for (const ix of [
      ...OUTWARD_CHANNELS.map((tool_name) => ({ ...base, tool_name })),
      { ...base, tool_name: "Bash", outward_write: true, editable_text: "   \n\t" },
      { ...base, outward_write: true, editable_text: "" },
      { ...base, tool_name: "Bash", outward_write: true, sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
      { ...base, tool_name: "Bash", outward_write: true, default_sender: "larkcli:bot" },
      { ...base, tool_name: "Bash", outward_write: true, draft_sha256: "abc123" },
      { ...base, tool_name: "Bash", outward_write: true, lint_report: { lang: "en" as const, soft_hints: [{ code: "EN_MSG_FILLER" as const, msg: "Filler phrase" }] } },
    ]) {
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("blocks a degraded gated Lark card without a preview, whether titled as a gate or as Bash", () => {
    for (const tool_name of ["飞书", "Bash"]) { // i18n-ignore: server-supplied gated command title
      for (const ix of [
        { ...base, tool_name, outward_write: true, gated_command: { risk: "write" as const, references: ["lark"], line_count: 1 } },
        { ...base, tool_name, outward_write: true, gated_command: { risk: "unknown" as const, line_count: 3 } },
      ]) {
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
        expect(isOutwardCard(ix)).toBe(true);
      }
    }
  });

  it("blocks a generic MCP outward connector without a preview", () => {
    for (const tool_name of ["mcp__feishu__send_message", "mcp__slack__post_message", "mcp__mail__send"]) {
      const ix: Interaction = { ...base, tool_name, outward_write: true, decision_class: "outward" };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
      expect(isOutwardCard(ix)).toBe(true);
    }
  });

  it("blocks an unknown outward_write tool without a preview by default", () => {
    for (const tool_name of ["remote_vcs", "github_comment", "computer_run_extra", "custom_deploy"]) {
      const ix: Interaction = { ...base, tool_name, outward_write: true };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("does not require a message preview for a built-in non-message outward write", () => {
    for (const tool_name of ["Bash", "exec_command", "shell", "computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do"]) {
      for (const ix of [
        { ...base, tool_name, outward_write: true },
        { ...base, tool_name, outward_write: true, requires_review: true },
      ]) {
        expect(outboundBodyReview(ix)).toBeNull();
        expect(outboundApprovalAllowed(ix)).toBe(true);
        expect(isOutwardCard(ix)).toBe(true);
      }
    }
    for (const ix of [
      { ...base, tool_name: "Bash", outward_write: true, tool_input: { command: "git push origin main" } },
      { ...base, tool_name: "Bash", outward_write: true, decision_class: "outward" },
      { ...base, tool_name: " bash ", outward_write: true },
    ]) {
      expect(outboundBodyReview(ix)).toBeNull();
      expect(outboundApprovalAllowed(ix)).toBe(true);
    }
  });

  it("fails closed for a built-in non-message outward write with a blank draft string or any message metadata", () => {
    for (const tool_name of ["Bash", "computer_run"]) {
      for (const extra of [
        { editable_text: "   \n\t" },
        { editable_text: "" },
        { sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
        { default_sender: "larkcli:bot" },
        { draft_sha256: "abc123" },
        { lint_report: { lang: "en" as const, soft_hints: [{ code: "EN_MSG_FILLER" as const, msg: "Filler phrase" }] } },
      ]) {
        const ix: Interaction = { ...base, tool_name, outward_write: true, ...extra };
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
      }
    }
  });

  it("exempts an exact owner proposal without a preview even on an outward message tool", () => {
    for (const ix of [
      { ...base, owner_proposal: true, approval_batch_id: "batch_1", outward_write: true },
      { ...base, tool_name: "message_send", owner_proposal: true, approval_batch_id: "batch_1", outward_write: true },
      { ...base, tool_name: "Bash", owner_proposal: true, approval_batch_id: "batch_1", outward_write: true },
      { ...base, owner_proposal: true, approval_batch_id: " batch_1 ", outward_write: true },
      { ...base, tool_name: "propose_external_actions", owner_proposal: true, outward_write: true },
      { ...base, tool_name: " propose_external_actions ", owner_proposal: true, outward_write: true },
    ]) {
      expect(outboundBodyReview(ix)).toBeNull();
      expect(outboundApprovalAllowed(ix)).toBe(true);
      expect(isOutwardCard(ix)).toBe(true);
    }
    expect(outboundBodyReview({ ...base, tool_name: "message_send", owner_proposal: true, outward_write: true })?.reasonKey).toBe("approval-action.message_preview_missing");
    expect(outboundBodyReview({ ...base, tool_name: "message_send", owner_proposal: true, approval_batch_id: "  ", outward_write: true })?.blocked).toBe(true);
    for (const ix of [
      { ...base, owner_proposal: true, approval_batch_id: "batch_1", editable_text: "   ", outward_write: true },
      { ...base, tool_name: "propose_external_actions", owner_proposal: true, editable_text: "", outward_write: true },
    ]) {
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("fails closed for connector and proxy writes without a canonical preview, even with a visible summary", () => {
    for (const tool_name of [
      "personaphone_run_task", "personaphone_steer_task", "chatgpt_write", "cursorcloud_launch",
      "monday_create_item", "monday_update_status", "jira_create_issue", "jira_create", "linear_create_issue",
      "linear_create", "asana_create_task", "notion_append", "clickup_update_status", "study_change_review_status",
      "chatgpt_plugin_install", "chatgpt_plugin_uninstall", "notion_write_page", "homeassistant_turn_on",
      "homeassistant_watch", "homeassistant_secure_call", "homeassistant_automation_edit", "steam_workspace_apply",
      "mail_move",
    ]) {
      for (const requires_review of [false, true]) {
        for (const editable_text of [undefined, "   \n\t"]) {
          const ix: Interaction = {
            ...base, tool_name, outward_write: true, decision_class: "outward", requires_review,
            summary: "Create the item in the workspace\nTitle: Ship the release", editable_text,
          };
          const r = outboundBodyReview(ix);
          expect(r?.blocked).toBe(true);
          expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
          expect(outboundApprovalAllowed(ix)).toBe(false);
          expect(isOutwardCard(ix)).toBe(true);
        }
      }
    }
  });

  it("blocks an outward card whose connector or proxy tool has no visible summary", () => {
    for (const tool_name of [
      "personaphone_run_task", "personaphone_steer_task", "chatgpt_write", "cursorcloud_launch",
      "monday_create_item", "monday_update_status", "jira_create_issue", "remote_vcs", "custom_deploy",
    ]) {
      for (const summary of [undefined, "", "   \n\t"]) {
        const ix: Interaction = { ...base, tool_name, outward_write: true, decision_class: "outward", summary };
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
      }
    }
  });

  it("blocks message-send actions without a preview even with a visible summary", () => {
    for (const tool_name of [
      ...OUTWARD_CHANNELS,
      "mcp__feishu__send_message", "mcp__mail__send", "mcp__slack__post_message", "mcp__unknown__send_note",
      "slack_send_message", "slack_send_dm", "user_send_mail", "bot_reply_message", "chat_post_message",
      "chat_edit_message", "team_broadcast_notice", "broadcast_update", "sendMessage", "postMessage", "editMessage",
      "telegram_send", "whatsapp_send", "imessage_send", "feishuoncall_reply", "telegram_forward", "notify_oncall",
    ]) {
      const ix: Interaction = { ...base, tool_name, outward_write: true, summary: "Send the update to the team" };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("blocks comment, review and group-chat connector writes without a canonical preview even with a visible summary", () => {
    for (const tool_name of [
      "github_comment", "github_review", "gitlab_comment", "gitea_comment", "graft_comment", "jira_comment",
      "linear_comment", "whatsapp_send", "whatsapp_react", "telegram_send", "telegram_react", "telegram_forward",
      "react_to_message", "pin_message", "invite_chat_member", "write_message", "post_comment", "create_comment",
      "share_document", "publish_post", "broadcast_notice",
    ]) {
      for (const requires_review of [false, true]) {
        const ix: Interaction = {
          ...base, tool_name, outward_write: true, decision_class: "outward", requires_review,
          summary: "Send a comment or review that says: Ship it",
        };
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
      }
    }
  });

  it("blocks opaque proxy wrappers and extension speech, push and follow-up actions without a preview", () => {
    const longPrompt = `Send a follow-up (a new run) to Cursor agent agent_1:\n${"x".repeat(1500)}\n…`;
    expect(longPrompt.length).toBeGreaterThan(1500);
    expect(longPrompt).toContain("…");
    const cases: Array<[string, string]> = [
      ["chatgpt_write", "Calls Example Mail · send_message on Example Mail\n\nTo: owner@example.com\nBody: Ship the release"],
      ["homeassistant_say", "Say on the living room speaker: The laundry is done"],
      ["cursorcloud_followup", longPrompt],
      ["cursorcloud_launch", `Launch a cloud agent:\n${"x".repeat(1500)}\n…`],
      ["rayneo_push", "Ship the release\nShort card people nearby may see"],
      ["app_call_tool", "Call the wrapped connector tool"],
      ["mcp_invoke", "Invoke the wrapped connector action"],
      ["app_proxy", "Run the proxied connector action"],
      ["agent_run", "Run the remote agent"],
      ["chatgpt_call_tool", "Call the connected app tool"],
      ["send_follow_up", "Send the follow-up instruction"],
      ["cursorcloud_follow_up", "Send the follow-up instruction to the agent"],
    ];
    for (const [tool_name, summary] of cases) {
      for (const requires_review of [false, true]) {
        const ix: Interaction = {
          ...base, tool_name, outward_write: true, decision_class: "outward", requires_review, summary,
        };
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
        expect(isOutwardCard(ix)).toBe(true);
      }
    }
  });

  it("fails closed for non-ASCII tool titles even without a gated command", () => {
    for (const tool_name of ["飞书", "发送消息", "评论"]) { // i18n-ignore: server-supplied localized connector title
      const ix: Interaction = { ...base, tool_name, outward_write: true, summary: "Send a message to the team" };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("blocks a connector write whose summary was cut by the server card limit", () => {
    const cut = "Create the item in the board\n\n\uFF08\u540E\u9762\u8FD8\u6709 120 \u5B57\uFF0C\u5361\u7247\u53EA\u663E\u793A\u524D 16000 \u5B57\uFF09";
    const cutWithAudience = cut + "\n\n\u8C01\u4F1A\u770B\u5230\uFF1Aowner";
    for (const tool_name of ["monday_create_item", "monday_update_status", "jira_create_issue"]) {
      for (const summary of [cut, cutWithAudience]) {
        const ix: Interaction = { ...base, tool_name, outward_write: true, decision_class: "outward", summary };
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
      }
    }
  });

  it("fails closed for connector writes at every gated command value and keeps the built-in gated command boundary", () => {
    const connector = {
      ...base, tool_name: "monday_create_item", outward_write: true, summary: "Create monday item in board 7",
    };
    for (const gated_command of [undefined, null, "", { risk: "write", line_count: 1 }, {}]) {
      const r = outboundBodyReview({ ...connector, gated_command } as unknown as Interaction);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed({ ...connector, gated_command } as unknown as Interaction)).toBe(false);
    }
    for (const tool_name of ["Bash", "computer_run"]) {
      const builtin = { ...base, tool_name, outward_write: true, summary: "Run the command" };
      expect(outboundBodyReview({ ...builtin, gated_command: undefined })).toBeNull();
      expect(outboundBodyReview({ ...builtin, gated_command: null } as unknown as Interaction)).toBeNull();
      for (const gated_command of ["", { risk: "unknown", line_count: 1 }, {}]) {
        const r = outboundBodyReview({ ...builtin, gated_command } as unknown as Interaction);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      }
    }
  });

  it("fails closed for a non-message connector write carrying message metadata", () => {
    for (const extra of [
      { editable_text: "   \n\t" },
      { editable_text: "" },
      { sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
      { default_sender: "larkcli:bot" },
      { draft_sha256: "abc123" },
      { lint_report: { lang: "en" as const, soft_hints: [{ code: "EN_MSG_FILLER" as const, msg: "Filler phrase" }] } },
    ]) {
      const ix: Interaction = { ...base, tool_name: "monday_create_item", outward_write: true, summary: "Create item", ...extra };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("does not gate decision_class alone or ordinary preview-less cards", () => {
    expect(outboundBodyReview({ ...ordinary, decision_class: "outward" })).toBeNull();
    expect(outboundBodyReview(ordinary)).toBeNull();
    expect(outboundApprovalAllowed({ ...ordinary, decision_class: "outward" })).toBe(true);
    expect(outboundBodyReview({ ...ordinary, editable_text: "  " })).toBeNull();
  });

  it("detects outward cards from the flag, preview, non-blank editable text or outward channel", () => {
    expect(isOutwardCard(ordinary)).toBe(false);
    expect(isOutwardCard({ ...ordinary, outward_write: true })).toBe(true);
    expect(isOutwardCard({ ...ordinary, message_preview: { body: "" } })).toBe(true);
    expect(isOutwardCard({ ...ordinary, editable_text: " draft " })).toBe(true);
    expect(isOutwardCard({ ...ordinary, editable_text: "  " })).toBe(false);
    expect(isOutwardCard({ ...ordinary, tool_name: " LARKCLI " })).toBe(true);
    for (const tool_name of OUTWARD_CHANNELS) expect(isOutwardCard({ ...ordinary, tool_name })).toBe(true);
  });
});

const CLOSED_REVIEW_STATES = ["message", "external_operation_complete", "external_operation_incomplete", "opaque_agent_proxy", "unknown"] as const;

describe("parseOutboundReviewState", () => {
  it("returns null for an absent declaration so the old Hub U1-V7 fallback stays", () => {
    expect(parseOutboundReviewState(undefined)).toBeNull();
    expect(parseOutboundReviewState("")).toBeNull();
  });

  it("returns each of the five closed values unchanged, with no case or whitespace normalization", () => {
    for (const state of CLOSED_REVIEW_STATES) expect(parseOutboundReviewState(state)).toBe(state);
    for (const raw of [" message", "message ", "MESSAGE", "External_Operation_Complete", " external_operation_complete", "UNKNOWN"]) {
      expect(parseOutboundReviewState(raw)).toBe("unknown");
    }
  });

  it("fails closed to unknown for explicit null, unrecognized strings and non-string values", () => {
    expect(parseOutboundReviewState(null)).toBe("unknown");
    for (const raw of ["message_send", "external_operation", "vendor_future", " ", "\tmessage", 0, 1, false, true, {}, ["message"]]) {
      expect(parseOutboundReviewState(raw)).toBe("unknown");
    }
  });
});

describe("outbound_review_state consumption", () => {
  const connector: Interaction = {
    ...base, tool_name: "monday_create_item", outward_write: true, decision_class: "outward",
    summary: "Create the item in the workspace\nTitle: Ship the release",
  };
  const blockedMissing = (ix: Interaction) => {
    const r = outboundBodyReview(ix);
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
    expect(outboundApprovalAllowed(ix)).toBe(false);
  };

  it("allows a declared complete external operation with a non-blank summary and no message indicators", () => {
    for (const tool_name of ["monday_create_item", "jira_create_issue", "Bash", "computer_run", "remote_vcs"]) {
      const ix: Interaction = { ...connector, tool_name, outbound_review_state: "external_operation_complete" };
      expect(outboundBodyReview(ix)).toBeNull();
      expect(outboundApprovalAllowed(ix)).toBe(true);
    }
  });

  it("downgrades a declared complete external operation with a blank summary to incomplete and fails closed", () => {
    for (const summary of [undefined, "", "   \n\t"]) {
      blockedMissing({ ...connector, summary, outbound_review_state: "external_operation_complete" });
    }
  });

  it("never lets external_operation_complete exempt gated commands, outward channels or message metadata", () => {
    const complete = "external_operation_complete" as const;
    const cases: Interaction[] = [
      { ...base, tool_name: "Bash", outward_write: true, summary: "Run the command", outbound_review_state: complete, gated_command: { risk: "write", line_count: 1 } },
      { ...base, tool_name: "飞书", outward_write: true, summary: "Send the update", outbound_review_state: complete, gated_command: { risk: "unknown", line_count: 3 } }, // i18n-ignore: server-supplied gated command title
      ...OUTWARD_CHANNELS.map((tool_name): Interaction => ({ ...base, tool_name, outward_write: true, summary: "Send the update", outbound_review_state: complete })),
      { ...connector, outbound_review_state: complete, editable_text: "" },
      { ...connector, outbound_review_state: complete, editable_text: "   \n\t" },
      { ...connector, outbound_review_state: complete, sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" }] },
      { ...connector, outbound_review_state: complete, default_sender: "larkcli:bot" },
      { ...connector, outbound_review_state: complete, draft_sha256: "abc123" },
      { ...connector, outbound_review_state: complete, lint_report: { lang: "en", soft_hints: [{ code: "EN_MSG_FILLER", msg: "Filler phrase" }] } },
    ];
    for (const ix of cases) blockedMissing(ix);
  });

  it("routes a declared complete external operation with a canonical preview through message review", () => {
    const complete = "external_operation_complete" as const;
    const withPreview: Interaction = { ...connector, outbound_review_state: complete, message_preview: { body: "Full body" } };
    expect(outboundBodyReview(withPreview)?.blocked).toBe(false);
    expect(outboundApprovalAllowed(withPreview)).toBe(true);
    for (const preview of [{ body: "   " }, { body: "cut", truncated: true }]) {
      const ix: Interaction = { ...connector, outbound_review_state: complete, message_preview: preview };
      expect(outboundBodyReview(ix)?.blocked).toBe(true);
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
    // A non-blank editable draft is message metadata and satisfies message review.
    const withDraft: Interaction = { ...connector, outbound_review_state: complete, editable_text: "Complete draft" };
    expect(outboundBodyReview(withDraft)?.blocked).toBe(false);
  });

  it("fails closed for incomplete, opaque, unknown, explicit null and unrecognized declarations, even on built-in non-message tools", () => {
    for (const state of ["external_operation_incomplete", "opaque_agent_proxy", "unknown", "vendor_future", "External_Operation_Complete", " message", null, 7, false] as unknown[]) {
      for (const tool_name of ["monday_create_item", "Bash", "exec_command", "computer_run", "iphone_do"]) {
        blockedMissing({ ...connector, tool_name, outbound_review_state: state as Interaction["outbound_review_state"] });
      }
    }
  });

  it("holds a declared message state to the message preview floor with no legacy exemption", () => {
    for (const tool_name of ["monday_create_item", "Bash", "message_send", "larkx_send"]) {
      for (const extra of [{}, { editable_text: "" }, { editable_text: "   \n\t" }]) {
        blockedMissing({ ...base, tool_name, outward_write: true, summary: "Send the update", outbound_review_state: "message", ...extra });
      }
    }
    blockedMissing({
      ...base, tool_name: "message_send", outward_write: true, owner_proposal: true, approval_batch_id: "batch_1",
      summary: "Exact owner proposal", outbound_review_state: "message",
    });
    const withDraft: Interaction = { ...connector, outbound_review_state: "message", editable_text: "Complete draft" };
    expect(outboundBodyReview(withDraft)?.blocked).toBe(false);
    const withPreview: Interaction = { ...base, tool_name: "message_send", outward_write: true, outbound_review_state: "message", message_preview: { body: "Full body" } };
    expect(outboundBodyReview(withPreview)?.blocked).toBe(false);
    const truncated: Interaction = { ...base, tool_name: "message_send", outward_write: true, outbound_review_state: "message", message_preview: { body: "cut", truncated: true } };
    expect(outboundBodyReview(truncated)?.reasonKey).toBe("approval-action.message_preview_truncated");
  });

  it("keeps the legacy U1-V7 heuristics when outbound_review_state is absent or empty", () => {
    for (const outbound_review_state of [undefined, ""]) {
      const builtin: Interaction = { ...base, tool_name: "Bash", outward_write: true, outbound_review_state };
      expect(outboundBodyReview(builtin)).toBeNull();
      expect(outboundApprovalAllowed(builtin)).toBe(true);
      blockedMissing({ ...connector, outbound_review_state });
      const proposal: Interaction = { ...base, tool_name: "message_send", outward_write: true, owner_proposal: true, approval_batch_id: "batch_1", outbound_review_state };
      expect(outboundBodyReview(proposal)).toBeNull();
    }
  });
});
