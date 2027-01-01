// Shared preview-handoff fixture replay plus client-side handoff validation and open-url request tests
// (RFC #51948 Stage A1 Slice 4). The Go node policy replays the same spec/fixtures/preview-handoff/cases.json.
import { readFileSync } from "node:fs";
import { beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("./api", async (original) => {
  const real = await original<typeof import("./api")>();
  return { ...real, api: apiMock.api };
});

import { ApiError } from "./api";
import {
  handoffIdentityKey,
  machineSupportsOpenURL,
  MAX_HANDOFF_URL_LENGTH,
  newHandoffRequestID,
  openHandoffInBrowser,
  parseBlockedHandoffMessage,
  parsePageHandoffMessage,
  safeHandoffHTTPURL,
} from "./preview-handoff";

const fixture = JSON.parse(
  readFileSync(new URL("../../../spec/fixtures/preview-handoff/cases.json", import.meta.url), "utf8"),
) as {
  version: number;
  cases: {
    name: string;
    description: string;
    source: string;
    input: { kind: string; url: string; origin?: string; allow_private?: boolean };
    expected: {
      include_eligible?: boolean;
      handoff_eligible: boolean;
      handoff_reason: string;
      handoff_url: string;
      handoff_host?: string;
    };
  }[];
};

describe("preview handoff shared fixture", () => {
  it("loads authored cases", () => {
    expect(fixture.version).toBe(1);
    expect(fixture.cases.length).toBeGreaterThanOrEqual(30);
  });

  it.each(fixture.cases.filter((c) => c.input.kind === "blocked"))("parses blocked event: $name", (c) => {
    const message: Record<string, unknown> = {
      t: "blocked",
      code: "link_url_invalid",
      error: "invalid link URL",
      handoff_eligible: c.expected.handoff_eligible,
      ...(c.expected.handoff_reason ? { handoff_reason: c.expected.handoff_reason } : {}),
      ...(c.expected.handoff_url ? { handoff_url: c.expected.handoff_url } : {}),
    };
    const parsed = parseBlockedHandoffMessage(message);
    if (c.expected.handoff_eligible) {
      expect(parsed).toEqual({ eligible: true, reason: "custom_scheme", url: c.expected.handoff_url });
      expect(safeHandoffHTTPURL(c.expected.handoff_url)).toBe(c.expected.handoff_url);
    } else {
      expect(parsed.eligible).toBe(false);
      expect(parsed.url).toBeUndefined();
      if (c.expected.handoff_reason) expect(parsed.reason).toBe(c.expected.handoff_reason);
    }
    // A blocked custom or dangerous scheme input is never itself a valid handoff URL.
    expect(safeHandoffHTTPURL(c.input.url)).toBeNull();
  });

  it.each(fixture.cases.filter((c) => c.input.kind === "page"))("parses page event: $name", (c) => {
    const message: Record<string, unknown> = {
      t: "page",
      url: c.input.url,
      title: "Example",
      loading: false,
      back: false,
      forward: false,
      ...(c.expected.handoff_eligible
        ? {
            handoff_reason: c.expected.handoff_reason,
            handoff_url: c.expected.handoff_url,
            handoff_host: c.expected.handoff_host,
          }
        : {}),
    };
    const parsed = parsePageHandoffMessage(message);
    if (c.expected.handoff_eligible) {
      expect(parsed).toEqual({
        reason: c.expected.handoff_reason,
        url: c.expected.handoff_url,
        host: c.expected.handoff_host,
      });
    } else {
      expect(parsed).toBeNull();
    }
  });

  it("fails closed on hostile additive handoff fields", () => {
    for (const bad of [
      "lark://applink/client/open",
      "javascript:alert(1)",
      "file:///etc/passwd",
      "data:text/html,x",
      "https://user:pass@applink.larkoffice.com/client/open",
      "https://applink.larkoffice.com\\@evil.example/",
    ]) {
      expect(safeHandoffHTTPURL(bad), bad).toBeNull();
      expect(parseBlockedHandoffMessage({ handoff_eligible: true, handoff_reason: "custom_scheme", handoff_url: bad }), bad)
        .toEqual({ eligible: false, reason: "custom_scheme" });
      expect(parsePageHandoffMessage({
        handoff_reason: "app_link",
        handoff_url: bad,
        handoff_host: "applink.larkoffice.com",
      }), bad).toBeNull();
    }
    expect(parsePageHandoffMessage({
      handoff_reason: "app_link",
      handoff_url: "https://applink.larkoffice.com/client/open",
      handoff_host: "applink.larkoffice.com.evil.example",
    })).toBeNull();
    expect(parseBlockedHandoffMessage({ handoff_eligible: false, handoff_reason: "custom_scheme" }))
      .toEqual({ eligible: false, reason: "custom_scheme" });
  });
});

describe("preview handoff client rules", () => {
  it("builds a stable identity from reason, normalized host and normalized URL", () => {
    const base = handoffIdentityKey({
      reason: "app_link",
      url: "https://applink.larkoffice.com/client/moments/detail?postId=1",
      host: "AppLink.LarkOffice.com.",
    });
    expect(base).toBe(
      handoffIdentityKey({ reason: "app_link", url: "https://applink.larkoffice.com/client/moments/detail?postId=1" }),
    );
    expect(base).not.toBe(
      handoffIdentityKey({ reason: "app_link", url: "https://applink.larkoffice.com/client/moments/detail?postId=2" }),
    );
    expect(base).not.toBe(
      handoffIdentityKey({ reason: "sso_device_binding", url: "https://applink.larkoffice.com/client/moments/detail?postId=1" }),
    );
    expect(base).not.toBe(
      handoffIdentityKey({ reason: "app_link", url: "https://applink.feishu.cn/client/moments/detail?postId=1" }),
    );
  });

  it("validates strict http(s) URLs and length bounds", () => {
    expect(safeHandoffHTTPURL("https://applink.larkoffice.com/client/open?postId=1#top"))
      .toBe("https://applink.larkoffice.com/client/open?postId=1#top");
    expect(safeHandoffHTTPURL("http://localhost:5173/app")).toBe("http://localhost:5173/app");
    expect(safeHandoffHTTPURL("https://example.com/" + "a".repeat(MAX_HANDOFF_URL_LENGTH))).toBeNull();
    expect(safeHandoffHTTPURL("https://example.com/a b")).toBeNull();
    expect(safeHandoffHTTPURL("https://@example.com/")).toBeNull();
    expect(safeHandoffHTTPURL(42)).toBeNull();
    expect(safeHandoffHTTPURL("HTTPS://example.com/a")).toBe("HTTPS://example.com/a");
  });

  it("detects open-url capability with explicit capabilities first and preview_url fallback", () => {
    expect(machineSupportsOpenURL({ preview_url: true, capabilities: ["preview_url_v1", "open_url_v1"] })).toBe(true);
    expect(machineSupportsOpenURL({ preview_url: true, capabilities: ["preview_url_v1"] })).toBe(false);
    expect(machineSupportsOpenURL({ preview_url: true })).toBe(true);
    expect(machineSupportsOpenURL({ preview_url: false })).toBe(false);
    expect(machineSupportsOpenURL({})).toBe(false);
    expect(machineSupportsOpenURL(null)).toBe(false);
  });

  it("creates request ids accepted by the node contract", () => {
    const a = newHandoffRequestID();
    const b = newHandoffRequestID();
    expect(a).toMatch(/^handoff_[0-9a-f]{24}$/);
    expect(a.length).toBeGreaterThanOrEqual(8);
    expect(a.length).toBeLessThanOrEqual(128);
    expect(a).not.toBe(b);
  });
});

describe("openHandoffInBrowser", () => {
  beforeEach(() => {
    apiMock.api.mockReset();
  });

  it("posts the validated http(s) URL to the existing open-url route with a fresh request_id per click", async () => {
    apiMock.api.mockResolvedValue({ opened: true });
    const first = await openHandoffInBrowser("m1", "https://docs.example.com/page?q=1#top");
    const second = await openHandoffInBrowser("m1", "https://docs.example.com/page?q=1#top");
    expect(first).toEqual({ ok: true });
    expect(second).toEqual({ ok: true });
    expect(apiMock.api).toHaveBeenCalledTimes(2);
    const [firstPath, firstOpts] = apiMock.api.mock.calls[0] as [string, { method: string; json: { url: string; request_id: string } }];
    const [, secondOpts] = apiMock.api.mock.calls[1] as [string, { method: string; json: { url: string; request_id: string } }];
    expect(firstPath).toBe("/machines/m1/open-url");
    expect(firstOpts.method).toBe("POST");
    expect(firstOpts.json.url).toBe("https://docs.example.com/page?q=1#top");
    expect(firstOpts.json.request_id).toMatch(/^handoff_[0-9a-f]{24}$/);
    expect(secondOpts.json.request_id).not.toBe(firstOpts.json.request_id);
    expect(Object.keys(firstOpts.json).sort()).toEqual(["request_id", "url"]);
  });

  it("forwards allow_private_network only for an already authorized private preview", async () => {
    apiMock.api.mockResolvedValue({ opened: true });
    await openHandoffInBrowser("m1", "http://10.0.0.5/admin", true);
    await openHandoffInBrowser("m1", "http://10.0.0.5/admin", false);
    await openHandoffInBrowser("m1", "http://10.0.0.5/admin");
    const calls = apiMock.api.mock.calls as [string, { json: Record<string, unknown> }][];
    expect(calls).toHaveLength(3);
    expect(calls[0][1].json.allow_private_network).toBe(true);
    expect(calls[0][1].json.url).toBe("http://10.0.0.5/admin");
    // Fail closed: false and default both omit the flag entirely.
    expect(calls[1][1].json).not.toHaveProperty("allow_private_network");
    expect(calls[2][1].json).not.toHaveProperty("allow_private_network");
    expect(Object.keys(calls[0][1].json).sort()).toEqual(["allow_private_network", "request_id", "url"]);
    expect(Object.keys(calls[1][1].json).sort()).toEqual(["request_id", "url"]);
  });

  it.each([
    "lark://applink/client/open",
    "javascript:alert(1)",
    "file:///etc/passwd",
    "data:text/html,x",
    "https://user:pass@example.com/",
  ])("never sends a custom or dangerous URL: %s", async (bad) => {
    const result = await openHandoffInBrowser("m1", bad);
    expect(result.ok).toBe(false);
    expect(result.code).toBe("invalid_url");
    expect(apiMock.api).not.toHaveBeenCalled();
  });

  it("reports a rejected launch and a hub error cleanly", async () => {
    apiMock.api.mockResolvedValueOnce({ opened: false });
    expect(await openHandoffInBrowser("m1", "https://docs.example.com/a")).toMatchObject({ ok: false, code: "open_failed" });

    apiMock.api.mockRejectedValueOnce(new ApiError(403, "private or local network", { code: "link_private_network_blocked" }));
    const failed = await openHandoffInBrowser("m1", "https://docs.example.com/a");
    expect(failed.ok).toBe(false);
    expect(failed.code).toBe("link_private_network_blocked");
    expect(failed.error).toBeTruthy();
  });
});
