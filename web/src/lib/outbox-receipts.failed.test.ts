import { expect, it, vi } from "vitest";

vi.mock("./outbox-receipts", () => { throw new Error("chunk gone"); });
vi.mock("./outbox-ask", () => { throw new Error("sender unavailable"); });
vi.stubGlobal("localStorage", { length: 0, key: () => null, getItem: () => "test", setItem: () => {}, removeItem: () => {} });

const { ApiError } = await import("./api");
const { checkOutbox, keepFailed, retryOutbox, settleOutbox } = await import("./outbox");
const { getState } = await import("./store");

it("keeps the draft under its original ID if the sender cannot load on retry", async () => {
  const draft = { id: "22222222-2222-4222-8222-222222222222", text: "Review spacing", images: [] };
  keepFailed("m", "b", { ...draft, at: Date.now() }, new TypeError("Failed to fetch"));
  const fetcher = vi.fn();
  vi.stubGlobal("fetch", fetcher);
  expect(await retryOutbox("m", "b", draft.id)).toBe(false);
  expect(fetcher).not.toHaveBeenCalled();
  expect(getState().outbox["m/b"]).toMatchObject([{ ...draft, state: "failed", newId: false }]);
});

it("keeps the message when the code that reads its receipt does not load", async () => {
  const id = "11111111-1111-4111-8111-111111111111", at = Date.now();
  keepFailed("m", "a", { id, text: "An earlier question", images: [], at }, new ApiError(502, "Delivery unknown", { delivered: "unknown" }));
  const body = { id, kind: "message", state: "done", model_input: "read", target: { path: "/api/v1/sessions/m/a/messages" } };
  vi.stubGlobal("fetch", vi.fn(async () => Response.json(body)));
  expect(await checkOutbox("m", "a", id)).toBe("unavailable");
  settleOutbox("m", "a", [{ id: "later", text: "A later question", images: [], ts: new Date(at + 600_000).toISOString() }]);
  expect(getState().outbox["m/a"]).toHaveLength(1);
});
