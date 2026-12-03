import { describe, expect, it } from "vitest";
import { clock, headsetInvitation, invitationWebBase, loopbackOnly, pairedDevice, secondsLeft, webBase } from "./connect-device";

describe("connect a new device (#2731)", () => {
  it("points the sign-in link at the page's root, under the hub's sub-path", () => {
    expect(webBase("https://hub.example.com", "")).toBe("https://hub.example.com/");
    expect(webBase("https://example.com", "/persona")).toBe("https://example.com/persona/");
  });

  it("tells an address only this computer can open", () => {
    for (const o of ["http://127.0.0.1:5173", "http://localhost:5173", "http://app.localhost", "http://[::1]:18660"]) expect(loopbackOnly(o)).toBe(true);
    for (const o of ["https://hub.example.com", "http://192.0.2.10:18660", "https://[2001:db8::1]", "not a url"]) expect(loopbackOnly(o)).toBe(false);
  });

  it("prefers the hub's advertised HTTPS name and keeps its reverse proxy path", () => {
    const endpoints = [
      { kind: "ipv6", url: "https://[2001:db8::1]:8443/" },
      { kind: "name", url: "https://hub.example.com/persona/" },
    ];
    expect(invitationWebBase({ endpoints })).toBe("https://hub.example.com/persona/");
    expect(invitationWebBase({ public_url: "https://primary.example.com/work/", endpoints })).toBe("https://primary.example.com/work/");
    expect(invitationWebBase({ endpoints: [endpoints[0]] })).toBe("https://[2001:db8::1]:8443/");
  });

  it("keeps a code usable when no shareable HTTPS browser address is advertised", () => {
    const invalid = ["http://hub.example.com", "https://127.0.0.1:8999/", "https://private.localhost./",
      "https://[::ffff:127.0.0.1]/", "https://0.0.0.0/", "https://[::]/", "https://user:pass@hub.example.com",
      "https://hub.example.com/?token=example", "https://hub.example.com/#private"];
    expect(invitationWebBase({ endpoints: invalid.map((url) => ({ url })) })).toBeUndefined();
    const reply = { token: "jp_example", expires_at: "2100-01-01", pair_url: "persona://pair?token=jp_example",
      web_url: "https://hub.example.com/#token=jp_example", web_qr: { size: 1, rows: ["1"] } };
    expect(headsetInvitation(reply, "https://hub.example.com/")).toBe(reply);
    for (const result of [headsetInvitation(reply, undefined), headsetInvitation(reply, "https://other.example.com/"),
      headsetInvitation({ ...reply, web_url: "https://hub.example.com/#token=jp_old" }, "https://hub.example.com/")]) {
      expect(result.web_url).toBeUndefined();
      expect(result.web_qr).toBeUndefined();
      expect(result.token).toBe("jp_example");
      expect(result.pair_url).toBe(reply.pair_url);
    }
  });

  it("counts down to the code's expiry and stops at 0", () => {
    const now = Date.parse("2026-11-05T10:00:00Z");
    expect(secondsLeft("2026-11-05T10:10:00Z", now)).toBe(600);
    expect(secondsLeft("2026-11-05T10:00:00.400Z", now)).toBe(1);
    expect(secondsLeft("2026-11-05T09:59:00Z", now)).toBe(0);
    expect(secondsLeft("", now)).toBe(0);
    expect(clock(600)).toBe("10:00");
    expect(clock(65)).toBe("1:05");
    expect(clock(-3)).toBe("0:00");
  });

  it("finds the device that used the code: in use and new since the code was made", () => {
    const before = new Set(["a", "b"]);
    expect(pairedDevice(before, [{ id: "a" }, { id: "b" }])).toBeUndefined();
    expect(pairedDevice(before, [{ id: "a" }, { id: "c", revoked_at: "2026-11-05T10:01:00Z" }])).toBeUndefined();
    expect(pairedDevice(before, [{ id: "a" }, { id: "d" }])?.id).toBe("d");
  });
});
