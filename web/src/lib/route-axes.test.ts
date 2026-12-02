// The four independent dimensions(four-dimension picker, lib/route-axes.ts): gateways and managed launchers never become engines,
// one gateway serving several runtimes is one channel, and choices that don't fit grey out with a reason instead of
// disappearing.
import { describe, expect, it } from "vitest";
import { axisChoices, effortChoicesFor, NATIVE_CHANNEL, routeAxes, routeWords, sourceFor, type AxisSource } from "./route-axes";

// What a computer's launcher list looks like in the field: native runtimes mixed with gateway launchers.
const sources: AxisSource[] = [
  { id: "claude", name: "Claude Code", engine: "claude" },
  { id: "codex", name: "Codex", engine: "codex" },
  { id: "agy", name: "Antigravity CLI", engine: "agy" },
  { id: "relaygate", name: "relaygate", engine: "claude" },
  { id: "relaygate_api", name: "relaygate_api", engine: "claude" },
  { id: "relaygate-codex", name: "RelayGate Codex", engine: "codex" },
  { id: "relaygate-agy", name: "Antigravity (RelayGate)", engine: "agy" },
];

const GATEWAY_NAMES = ["relaygate", "relaygate_api", "RelayGate Codex", "Antigravity (RelayGate)"];

describe("routeAxes", () => {
  it("lists only real runtimes as engines, never a gateway or launcher name", () => {
    const axes = routeAxes(sources);
    expect(axes.runtimes.map((r) => r.id)).toEqual(["claude", "codex", "agy"]);
    for (const r of axes.runtimes) {
      for (const g of GATEWAY_NAMES) expect(r.label.toLowerCase()).not.toBe(g.toLowerCase());
      expect(r.label.toLowerCase()).not.toContain("relaygate");
    }
  });

  it("puts every gateway in the channel column, one RelayGate for all its runtimes", () => {
    const axes = routeAxes(sources);
    const labels = axes.channels.map((c) => c.label);
    expect(labels[0]).toBe("原生登录");
    const aster = axes.channels.find((c) => c.label.toLowerCase() === "relaygate");
    expect(aster?.runtimes.sort()).toEqual(["agy", "claude", "codex"]);
    expect(labels).toContain("relaygate_api");
    const native = axes.channels.find((c) => c.id === NATIVE_CHANNEL);
    expect(native?.runtimes).toEqual(["claude", "codex", "agy"]);
  });

  it("uses a hub-declared route's runtime and folds its channel name to the gateway", () => {
    const axes = routeAxes([{ id: "execution:relaygate:codex", name: "RelayGate · Codex", runtime: "codex", channel: "relaygate" }]);
    expect(axes.runtimes.map((r) => r.id)).toEqual(["codex"]);
    expect(axes.channels.map((c) => c.label)).toEqual(["RelayGate"]);
  });

  it("never offers an external tool that isn't in the hub's (opted-in) list", () => {
    const axes = routeAxes(sources);
    expect(axes.runtimes.map((r) => r.id)).not.toContain("dsh");
    expect(axes.runtimes.map((r) => r.id)).not.toContain("pi");
    // once the hub lists an opted-in runtime it is an engine of its own, not a channel
    const opted = routeAxes([...sources, { id: "dsh", name: "dsh", engine: "dsh" }]);
    expect(opted.runtimes.map((r) => r.id)).toContain("dsh");
  });
});

describe("axisChoices", () => {
  it("greys a channel the chosen engine has no route on, with which engines it serves", () => {
    const axes = routeAxes(sources);
    const { channels } = axisChoices(axes, { runtime: "codex", channel: NATIVE_CHANNEL });
    const api = channels.find((c) => c.label === "relaygate_api");
    expect(api?.disabled).toBe(true);
    expect(api?.reason).toContain("当前引擎不支持此渠道");
    expect(api?.reason).toContain("Claude Code");
    expect(channels.find((c) => c.id === NATIVE_CHANNEL)?.disabled).toBeFalsy();
  });

  it("keeps engines selectable but says when the current channel doesn't serve them", () => {
    const axes = routeAxes(sources);
    const api = axes.entries.find((e) => e.id === "relaygate_api")!;
    const { runtimes } = axisChoices(axes, { runtime: "claude", channel: api.channel });
    const codex = runtimes.find((r) => r.id === "codex");
    expect(codex?.disabled).toBeFalsy();
    expect(codex?.reason).toBeTruthy();
  });

  it("greys an engine or channel whose every route can't start here, with that reason", () => {
    const axes = routeAxes([{ id: "claude", name: "Claude Code", engine: "claude" }, { id: "codex", name: "Codex", engine: "codex", unavailable: "未登录" }]);
    const { runtimes } = axisChoices(axes, {});
    expect(runtimes.find((r) => r.id === "codex")).toMatchObject({ muted: true, reason: "未登录" });
  });
});

it("blocks an exhausted native channel with its reset while keeping another channel usable", () => {
  const reset = "2026-12-04T08:00:00Z";
  const native = { id: "agy", name: "Antigravity", engine: "agy", unavailable: "Quota exhausted", unavailableUntil: reset };
  const alone = axisChoices(routeAxes([native]), { runtime: "agy", channel: NATIVE_CHANNEL });
  expect(alone.runtimes[0]).toMatchObject({ disabled: true, unavailableUntil: reset });
  expect(alone.channels[0]).toMatchObject({ disabled: true, unavailableUntil: reset });
  const withGateway = axisChoices(routeAxes([native, { id: "gateway-agy", name: "Gateway Antigravity", engine: "agy" }]), { runtime: "agy", channel: NATIVE_CHANNEL });
  expect(withGateway.runtimes[0].disabled).toBeFalsy();
  expect(withGateway.channels.find((c) => c.id === NATIVE_CHANNEL)).toMatchObject({ disabled: true, unavailableUntil: reset });
  expect(withGateway.channels.find((c) => c.id !== NATIVE_CHANNEL)?.disabled).toBeFalsy();
});

describe("linkage", () => {
  it("an engine moves to its route on the current channel, else its native sign-in", () => {
    const axes = routeAxes(sources);
    const aster = axes.entries.find((e) => e.id === "relaygate")!.channel;
    expect(sourceFor(axes, "codex", aster)).toBe("relaygate-codex");
    expect(sourceFor(axes, "codex", "gw:nowhere")).toBe("codex");
    expect(routeWords(axes, "relaygate-codex")).toBe("Codex · RelayGate");
  });

  it("greys efforts the model does not take", () => {
    const out = effortChoicesFor(["low", "medium", "high", "xhigh"], ["low", "high"]);
    expect(out.filter((e) => e.disabled).map((e) => e.id)).toEqual(["medium", "xhigh"]);
    expect(out.find((e) => e.id === "medium")?.reason).toBe("此模型不支持该强度");
  });
});
