// @vitest-environment jsdom
import { beforeEach, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { askConfirm } from "../ui/confirm";
import { api, ApiError, credentialOwner } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import { cancelFollowUp } from "./owner-cancel";

vi.mock("../ui/confirm", () => ({ askConfirm: vi.fn() }));
vi.mock("./api", async orig => ({ ...await orig<typeof import("./api")>(), api: vi.fn(), credentialOwner: vi.fn() }));

const task = { id: "follow-up", manager: "assistant", title: "Check logs", state_revision: 4 };
const headers = { [MANAGER_HEADER]: task.manager };
const card = { id: "answer", todo_id: task.id, source: "card", question: "Stop investigating?", choice: "Stop",
  source_machine: "", source_session: "", ask_id: "round", source_message: "round" };
const keepDecision = {
  id: "dec_keep",
  todo_id: task.id,
  source: "manual",
  question: "Keep this follow-up?",
  choice: "Keep",
  reason: "",
  source_machine: "",
  source_session: "",
  source_message: "",
  supersedes_id: "",
  superseded_by: "",
  created_at: "2026-12-30T00:05:00Z",
};
const scopeHash = "a".repeat(64);
const keyHash = "b".repeat(64);

beforeEach(async () => {
  await initI18n("en");
  vi.resetAllMocks();
  vi.mocked(credentialOwner).mockReturnValue("owner-1");
  vi.mocked(askConfirm).mockResolvedValue(true);
});

it.each(["POST", "PATCH", "DELETE"] as const)("confirms the latest owner card before %s", async method => {
  vi.mocked(api).mockResolvedValueOnce({ decisions: [card, { ...card, source: "outcome", id: "result" }] });
  expect(await cancelFollowUp(task, method)).toBe(true);
  expect(api).toHaveBeenNthCalledWith(1, "/tasks/follow-up/decisions?all=1", { headers });
  expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({ message: expect.stringContaining(card.question + "\n" + card.choice) }));
  expect(api).toHaveBeenNthCalledWith(2, method === "POST" ? "/tasks/follow-up/cancel" : "/tasks/follow-up", {
    headers, method, json: { ...(method === "PATCH" ? { done: true } : {}), owner_cancel_decision_id: "answer", expected_version: 4 },
  });
});

it.each(["POST", "PATCH", "DELETE"] as const)("mints a cardless owner_cancel_intent decision before %s when no card exists", async method => {
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decision: { id: "dec_intent" }, inserted: true })
    .mockResolvedValueOnce({ ok: true });
  expect(await cancelFollowUp(task, method)).toBe(true);
  expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({
    title: t("tasks-core.cancel_follow_up_title", { title: task.title }),
    message: t(method === "DELETE" ? "tasks-core.delete_follow_up_direct_effect" : "tasks-core.cancel_follow_up_direct_effect"),
    destructive: true,
  }));
  expect(api).toHaveBeenNthCalledWith(2, "/tasks/follow-up/decisions?all=1", { headers });
  expect(api).toHaveBeenNthCalledWith(3, "/tasks/follow-up/decisions", {
    method: "POST",
    headers,
    json: { owner_cancel_intent: true, expected_version: 4 },
  });
  expect(api).toHaveBeenNthCalledWith(4, method === "POST" ? "/tasks/follow-up/cancel" : "/tasks/follow-up", {
    headers,
    method,
    json: { ...(method === "PATCH" ? { done: true } : {}), owner_cancel_decision_id: "dec_intent", expected_version: 4 },
  });
});

it.each([{ source: "manual" }, { source: "thread" }, { superseded_by: "new" }, { ask_id: "" }, { todo_id: "other" }, { choice: "" }])(
  "never falls back to an older card answer for %o and mints a fresh intent instead", async change => {
    const decisions = [card, { ...card, id: "later", ...change }];
    vi.mocked(api)
      .mockResolvedValueOnce({ decisions })
      .mockResolvedValueOnce({ decisions })
      .mockResolvedValueOnce({ decision: { id: "dec_fresh" }, inserted: true })
      .mockResolvedValueOnce({ ok: true });
    expect(await cancelFollowUp(task, "POST")).toBe(true);
    expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({
      message: t("tasks-core.cancel_follow_up_direct_effect"),
    }));
    expect(api).toHaveBeenNthCalledWith(2, "/tasks/follow-up/decisions?all=1", { headers });
    expect(api).toHaveBeenNthCalledWith(3, "/tasks/follow-up/decisions", {
      method: "POST",
      headers,
      json: { owner_cancel_intent: true, expected_version: 4 },
    });
    expect(api).toHaveBeenNthCalledWith(4, "/tasks/follow-up/cancel", {
      headers,
      method: "POST",
      json: { owner_cancel_decision_id: "dec_fresh", expected_version: 4 },
    });
  });

it("supersedes an existing active owner_cancel_intent when another client's intent triggers state_conflict", async () => {
  const existingIntent = {
    id: "dec_other_device",
    todo_id: task.id,
    source: "manual",
    question: "owner_cancel_intent",
    choice: "cancel_follow_up",
    reason: "",
    source_machine: "",
    source_session: "",
    source_message: `owner-cancel-intent:dec_other_device:scope:${scopeHash}:key:${keyHash}`,
    supersedes_id: "",
    superseded_by: "",
    created_at: "2026-12-30T00:00:00Z",
  };
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [existingIntent] })
    .mockResolvedValueOnce({ decisions: [existingIntent] })
    .mockRejectedValueOnce(new ApiError(409, "active intent exists", { code: "state_conflict" }))
    .mockResolvedValueOnce({ decision: { id: "dec_replaced" }, inserted: true })
    .mockResolvedValueOnce({ ok: true });

  expect(await cancelFollowUp(task, "POST")).toBe(true);
  // Never exposes raw audit tokens in confirmation copy.
  expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({
    message: t("tasks-core.cancel_follow_up_direct_effect"),
  }));
  expect(api).toHaveBeenNthCalledWith(2, "/tasks/follow-up/decisions?all=1", { headers });
  expect(api).toHaveBeenNthCalledWith(3, "/tasks/follow-up/decisions", {
    method: "POST",
    headers,
    json: { owner_cancel_intent: true, expected_version: 4 },
  });
  expect(api).toHaveBeenNthCalledWith(4, "/tasks/follow-up/decisions", {
    method: "POST",
    headers,
    json: { owner_cancel_intent: true, expected_version: 4, supersedes_id: "dec_other_device" },
  });
  expect(api).toHaveBeenNthCalledWith(5, "/tasks/follow-up/cancel", {
    headers,
    method: "POST",
    json: { owner_cancel_decision_id: "dec_replaced", expected_version: 4 },
  });
});

it("fails closed without minting when another device records a Keep decision while the cardless dialog is open", async () => {
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [keepDecision] });

  await expect(cancelFollowUp(task, "DELETE")).rejects.toMatchObject({ status: 409, code: "state_conflict" });
  expect(askConfirm).toHaveBeenCalledTimes(1);
  expect(api).toHaveBeenCalledTimes(2);
  expect(api).toHaveBeenNthCalledWith(2, "/tasks/follow-up/decisions?all=1", { headers });
});

it("fails closed without minting when another device answers a valid new card while the cardless dialog is open", async () => {
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [card] });

  await expect(cancelFollowUp(task, "POST")).rejects.toMatchObject({ status: 409, code: "state_conflict" });
  expect(askConfirm).toHaveBeenCalledTimes(1);
  expect(api).toHaveBeenCalledTimes(2);
});

it("fails closed without minting when the pre-mint decision re-fetch fails in the cardless flow", async () => {
  const fetchErr = new ApiError(503, "hub unavailable", { code: "unavailable" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockRejectedValueOnce(fetchErr);

  await expect(cancelFollowUp(task, "POST")).rejects.toBe(fetchErr);
  expect(api).toHaveBeenCalledTimes(2);
});

it("fails closed without minting when another device records a newer decision while the card dialog is open", async () => {
  const conflictErr = new ApiError(409, "stale owner decision", { code: "state_conflict" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(conflictErr)
    .mockResolvedValueOnce({ decisions: [card, keepDecision] });

  await expect(cancelFollowUp(task, "DELETE")).rejects.toBe(conflictErr);
  expect(askConfirm).toHaveBeenCalledTimes(1);
  expect(api).toHaveBeenCalledTimes(3);
  expect(api).toHaveBeenNthCalledWith(3, "/tasks/follow-up/decisions?all=1", { headers });
});

it("fails closed without minting when the card is superseded while the card dialog is open", async () => {
  const conflictErr = new ApiError(409, "superseded card", { code: "state_conflict" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(conflictErr)
    .mockResolvedValueOnce({ decisions: [{ ...card, superseded_by: "dec_newer" }] });

  await expect(cancelFollowUp(task, "POST")).rejects.toBe(conflictErr);
  expect(askConfirm).toHaveBeenCalledTimes(1);
  expect(api).toHaveBeenCalledTimes(3);
});

it("re-fetches and requires explicit cardless re-confirmation when an unchanged stale card gets state_conflict", async () => {
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(new ApiError(409, "stale card", { code: "state_conflict" }))
    .mockResolvedValueOnce({ decisions: [card] })
    .mockResolvedValueOnce({ decisions: [card] })
    .mockResolvedValueOnce({ decision: { id: "dec_minted" }, inserted: true })
    .mockResolvedValueOnce({ ok: true });

  expect(await cancelFollowUp(task, "PATCH")).toBe(true);
  expect(askConfirm).toHaveBeenCalledTimes(2);
  expect(askConfirm).toHaveBeenNthCalledWith(2, expect.objectContaining({
    title: t("tasks-core.cancel_follow_up_title", { title: task.title }),
    message: t("tasks-core.cancel_follow_up_direct_effect"),
    destructive: true,
  }));
  expect(api).toHaveBeenNthCalledWith(2, "/tasks/follow-up", {
    headers,
    method: "PATCH",
    json: { done: true, owner_cancel_decision_id: "answer", expected_version: 4 },
  });
  expect(api).toHaveBeenNthCalledWith(3, "/tasks/follow-up/decisions?all=1", { headers });
  expect(api).toHaveBeenNthCalledWith(4, "/tasks/follow-up/decisions?all=1", { headers });
  expect(api).toHaveBeenNthCalledWith(5, "/tasks/follow-up/decisions", {
    method: "POST",
    headers,
    json: { owner_cancel_intent: true, expected_version: 4 },
  });
  expect(api).toHaveBeenNthCalledWith(6, "/tasks/follow-up", {
    headers,
    method: "PATCH",
    json: { done: true, owner_cancel_decision_id: "dec_minted", expected_version: 4 },
  });
});

it("fails closed without minting when another device writes Keep while the 409 re-confirmation dialog is open", async () => {
  const conflictErr = new ApiError(409, "stale card", { code: "state_conflict" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(conflictErr)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockResolvedValueOnce({ decisions: [card, keepDecision] });

  await expect(cancelFollowUp(task, "PATCH")).rejects.toBe(conflictErr);
  expect(askConfirm).toHaveBeenCalledTimes(2);
  expect(api).toHaveBeenCalledTimes(4);
});

it("fails closed without minting when another device answers a valid new card while the 409 re-confirmation dialog is open", async () => {
  const conflictErr = new ApiError(409, "stale card", { code: "state_conflict" });
  const newerCard = { ...card, id: "answer_2", ask_id: "round_2", source_message: "round_2" };
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(conflictErr)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockResolvedValueOnce({ decisions: [card, newerCard] });

  await expect(cancelFollowUp(task, "POST")).rejects.toBe(conflictErr);
  expect(askConfirm).toHaveBeenCalledTimes(2);
  expect(api).toHaveBeenCalledTimes(4);
});

it("fails closed without minting when re-fetch fails after the 409 re-confirmation dialog", async () => {
  const conflictErr = new ApiError(409, "stale card", { code: "state_conflict" });
  const fetchErr = new ApiError(503, "hub unavailable", { code: "unavailable" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(conflictErr)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(fetchErr);

  await expect(cancelFollowUp(task, "DELETE")).rejects.toBe(fetchErr);
  expect(askConfirm).toHaveBeenCalledTimes(2);
  expect(api).toHaveBeenCalledTimes(4);
});

it("stops without minting if the owner dismisses the stale-card re-confirmation prompt", async () => {
  vi.mocked(askConfirm)
    .mockResolvedValueOnce(true)
    .mockResolvedValueOnce(false);
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(new ApiError(409, "stale card", { code: "state_conflict" }))
    .mockResolvedValueOnce({ decisions: [card] });

  expect(await cancelFollowUp(task, "DELETE")).toBe(false);
  expect(askConfirm).toHaveBeenCalledTimes(2);
  expect(askConfirm).toHaveBeenNthCalledWith(2, expect.objectContaining({
    message: t("tasks-core.delete_follow_up_direct_effect"),
  }));
  expect(api).toHaveBeenCalledTimes(3);
});

it("does not mint on version_conflict or forbidden errors", async () => {
  const versionErr = new ApiError(409, "stale version", { code: "version_conflict" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(versionErr);
  await expect(cancelFollowUp(task, "POST")).rejects.toBe(versionErr);
  expect(api).toHaveBeenCalledTimes(2);

  vi.mocked(api).mockReset();
  const forbiddenErr = new ApiError(403, "full device required", { code: "forbidden" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [] })
    .mockRejectedValueOnce(forbiddenErr);
  await expect(cancelFollowUp(task, "POST")).rejects.toBe(forbiddenErr);
  expect(api).toHaveBeenCalledTimes(3);
});

it("surfaces the close-guard message on older hubs that reject cardless owner_cancel_intent with 400", async () => {
  const legacy400 = new ApiError(400, "question and choice cannot be empty", {
    code: "bad_request",
    error: "question and choice cannot be empty",
  });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [] })
    .mockRejectedValueOnce(legacy400);
  await expect(cancelFollowUp(task, "POST")).rejects.toThrow(t("assistant-taskpanel.close_guard_investigation_handoff"));
  expect(api).toHaveBeenCalledTimes(3);

  // Stale-card 409 fallback preserves the original 409 state_conflict on older hubs instead of masking it.
  vi.mocked(api).mockReset();
  const conflictErr = new ApiError(409, "stale card", { code: "state_conflict" });
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(conflictErr)
    .mockResolvedValueOnce({ decisions: [card] })
    .mockResolvedValueOnce({ decisions: [card] })
    .mockRejectedValueOnce(legacy400);
  await expect(cancelFollowUp(task, "POST")).rejects.toBe(conflictErr);
  expect(api).toHaveBeenCalledTimes(5);
});

it("does not write after dismissal or a change of account", async () => {
  vi.mocked(api).mockResolvedValue({ decisions: [] });
  vi.mocked(askConfirm).mockResolvedValueOnce(false);
  expect(await cancelFollowUp(task, "DELETE")).toBe(false);

  vi.mocked(credentialOwner).mockReturnValueOnce("first").mockReturnValueOnce("first").mockReturnValue("next");
  expect(await cancelFollowUp(task, "PATCH")).toBe(false);
  expect(api).toHaveBeenCalledTimes(2);

  // Account switches during pre-mint re-fetch: never issues POST /decisions.
  vi.mocked(api).mockReset();
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [] });
  vi.mocked(credentialOwner)
    .mockReturnValueOnce("first")
    .mockReturnValueOnce("first")
    .mockReturnValueOnce("first")
    .mockReturnValue("next");
  expect(await cancelFollowUp(task, "POST")).toBe(false);
  expect(api).toHaveBeenCalledTimes(2);

  // Account switches while POST /decisions is in flight: never issues the cancel write.
  vi.mocked(api).mockReset();
  vi.mocked(api)
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decisions: [] })
    .mockResolvedValueOnce({ decision: { id: "dec_intent" }, inserted: true });
  vi.mocked(credentialOwner)
    .mockReturnValueOnce("first")
    .mockReturnValueOnce("first")
    .mockReturnValueOnce("first")
    .mockReturnValueOnce("first")
    .mockReturnValue("next");
  expect(await cancelFollowUp(task, "POST")).toBe(false);
  expect(api).toHaveBeenCalledTimes(3);
});
