import { afterEach, describe, expect, it, vi } from "vitest";
import en from "../src/i18n/locales/en/public-review.json";
import ja from "../src/i18n/locales/ja/public-review.json";
import zh from "../src/i18n/locales/zh-Hans/public-review.json";
import { MAX_COMMENT_CHARS, ReviewViewerController, sendErrorText } from "./viewer";

// A comment or a name that fails to send leaves the document on the page and says why beside the form (#40571).

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

const review = { id: "r1", title: "Doc", markdown: "# Doc\n\nText.", locked: false, expires_at: null, created_at: "2026-12-11T00:00:00Z", assets: [] };
const earlier = { id: "c0", parent_id: null, section_key: "sec-1", author_name: "Ann", body: "Earlier", is_mine: false, created_at: "2026-12-11T01:00:00Z" };
const opened = (named: boolean) => jsonResponse(200, {
  status: "active", requires_passcode: false, unlocked: true, review, comments: [earlier],
  viewer: named ? { display_name: "Dee", has_name: true } : { display_name: "", has_name: false },
});
const posted = (id: string, parent: string | null) => jsonResponse(201, {
  comment: { id, parent_id: parent, section_key: "sec-1", author_name: "Dee", body: "Looks good", is_mine: true, created_at: "2026-12-11T02:00:00Z" },
  viewer: { display_name: "Dee", has_name: true },
});

/** A controller on an open review, with what the hub answers next. */
async function open(named: boolean, ...next: (Response | Error)[]) {
  const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(opened(named));
  for (const answer of next) {
    if (answer instanceof Error) fetchMock.mockRejectedValueOnce(answer);
    else fetchMock.mockResolvedValueOnce(answer);
  }
  vi.stubGlobal("fetch", fetchMock);
  const ctrl = new ReviewViewerController("tok12345678901234567890", () => {});
  await ctrl.load();
  expect(ctrl.state.phase).toBe("ready");
  return { ctrl, fetchMock };
}

describe("a comment that fails to send on the shared review page", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("keeps the document, the comments and the text when the connection is lost, and sends on the next try", async () => {
    const { ctrl } = await open(true, new TypeError("Failed to fetch"), posted("c1", null));
    ctrl.selectSection("sec-1");
    ctrl.setDraftBody(null, "Looks good");

    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review?.id).toBe("r1");
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0"]);
    expect(ctrl.state.activeSection).toBe("sec-1");
    expect(ctrl.state.draftCommentBody).toBe("Looks good");
    expect(ctrl.state.busy).toBe(false);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");

    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(ctrl.state.errorCode).toBe("");
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
    expect(ctrl.state.draftCommentBody).toBe("");
  });

  it("keeps a reply open with its text when the hub says there were too many attempts", async () => {
    const { ctrl } = await open(true, jsonResponse(429, { code: "rate_limited" }));
    ctrl.selectSection("sec-1");
    ctrl.setReplyTo("c0");
    ctrl.setDraftBody("c0", "Agreed");

    expect(await ctrl.submitComment("sec-1", "Agreed", "c0")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.replyToId).toBe("c0");
    expect(ctrl.state.draftReplyBody).toBe("Agreed");
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("rate_limited");

    // leaving the reply takes its note with it: it does not move under the new comment's form
    ctrl.setReplyTo(null);
    expect(ctrl.state.errorCode).toBe("");
  });

  it.each([
    [500, "internal", "comment_failed"],
    [503, "unavailable", "comment_failed"],
    [400, "invalid_comment", "comment_too_long"],
    [400, "invalid_quote", "comment_failed"],
  ] as const)("stays on the document after a %i %s", async (status, code, text) => {
    const { ctrl } = await open(true, jsonResponse(status, { code }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review).not.toBeNull();
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe(text);
  });

  it.each([
    [410, "expired", "expired"],
    [410, "revoked", "revoked"],
    [404, "not_found", "unavailable"],
    [403, "passcode_required", "error"], // Retry loads the link again, which asks for the passcode
    [403, "invite_revoked", "error"],
  ] as const)("still leaves the document for a link that answers %i %s", async (status, code, phase) => {
    const { ctrl } = await open(true, jsonResponse(status, { code }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe(phase);
  });

  it("still marks a review locked by its owner, with no note of its own", async () => {
    const { ctrl } = await open(true, jsonResponse(423, { code: "locked" }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review?.locked).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("");
  });
});

describe("a name that fails to save on the shared review page", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("keeps the popover open on the document, and closing it clears the note", async () => {
    const { ctrl } = await open(true, new TypeError("Failed to fetch"));
    ctrl.openNicknameModal();
    expect(await ctrl.saveNickname("Dee Dee")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.nicknamePrompt.open).toBe(true);
    expect(ctrl.state.viewer.display_name).toBe("Dee");
    expect(sendErrorText(ctrl.state.errorCode, "name")).toBe("name_failed");

    ctrl.closeNicknameModal();
    expect(ctrl.state.errorCode).toBe("");
  });

  it("says a refused name cannot be used", async () => {
    const { ctrl } = await open(true, jsonResponse(400, { code: "invalid_display_name" }));
    ctrl.openNicknameModal();
    expect(await ctrl.saveNickname("\u0000")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(sendErrorText(ctrl.state.errorCode, "name")).toBe("name_invalid");
  });

  it("keeps a first comment's text when the name typed beside it is saved but the comment is not", async () => {
    const { ctrl } = await open(false, jsonResponse(200, { viewer: { display_name: "Dee", has_name: true } }), jsonResponse(503, { code: "unavailable" }), posted("c1", null));
    ctrl.setDraftBody(null, "Looks good");
    expect(await ctrl.submitComment("sec-1", "Looks good", null, "Dee")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.viewer.has_name).toBe(true);
    expect(ctrl.state.nicknamePrompt.open).toBe(false);
    expect(ctrl.state.draftCommentBody).toBe("Looks good");
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");

    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
  });
});

describe("what a failed send says", () => {
  it("names the reason for each form", () => {
    expect(sendErrorText("", "comment")).toBe("");
    expect(sendErrorText("locked", "comment")).toBe("");
    expect(sendErrorText("network_error", "comment")).toBe("comment_failed");
    expect(sendErrorText("network_error", "name")).toBe("name_failed");
    expect(sendErrorText("rate_limited", "comment")).toBe("rate_limited");
    expect(sendErrorText("rate_limited", "name")).toBe("rate_limited");
    expect(sendErrorText("display_name_required", "comment")).toBe("name_required");
    expect(sendErrorText("invalid_display_name", "comment")).toBe("name_invalid");
    expect(sendErrorText("invalid_display_name", "name")).toBe("name_invalid");
    expect(sendErrorText("invalid_comment", "comment")).toBe("comment_too_long");
  });

  it("has its words in English, Chinese and Japanese", () => {
    for (const key of ["comment_failed", "comment_too_long", "name_failed", "name_invalid", "name_required", "rate_limited"] as const) {
      for (const words of [en, zh, ja]) expect(words[key], key).toBeTruthy();
    }
    for (const words of [en, zh, ja]) expect(words.comment_too_long).toContain("{max}");
    expect(MAX_COMMENT_CHARS).toBe(4000);
  });
});
