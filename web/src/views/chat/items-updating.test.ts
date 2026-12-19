import { describe, expect, it } from "vitest";
import { ApiError } from "../../lib/api";
import { machineUpdating, shownItemsErrorKind } from "./items-updating";
import { classifyItemsError } from "./useTranscript";

describe("a chat whose computer is being updated (#35788)", () => {
  it("reads the update from the machine list", () => {
    expect(machineUpdating(undefined)).toBe(false);
    expect(machineUpdating({})).toBe(false);
    expect(machineUpdating({ deploying: true })).toBe(true);
    expect(machineUpdating({ deploy_phase: "restarting" })).toBe(true);
  });

  it("classifies the hub's node_updating as updating, retryable", () => {
    expect(classifyItemsError(new ApiError(503, "This computer is updating Persona.", { code: "node_updating" })))
      .toEqual({ kind: "updating", retryable: true });
  });

  it("shows a timeout or failure as updating only while the computer is updating", () => {
    expect(shownItemsErrorKind("updating", false)).toBe("updating");
    expect(shownItemsErrorKind("timeout", true)).toBe("updating");
    expect(shownItemsErrorKind("failed", true)).toBe("updating");
    expect(shownItemsErrorKind("timeout", false)).toBe("timeout");
    expect(shownItemsErrorKind("unavailable", true)).toBe("unavailable");
    expect(shownItemsErrorKind(undefined, true)).toBeUndefined();
  });
});
