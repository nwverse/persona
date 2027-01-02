// WebRTC preview signaling, fallback state machine, rolling-upgrade negotiation and DataChannel contract
// (spec/fixtures/preview-rtc). Replays every shared fixture and exercises the client timeout, silent fallback,
// monotonic counters and teardown release.
import { describe, expect, it } from "vitest";
import signalingFixture from "../../../spec/fixtures/preview-rtc/signaling.json";
import fsmFixture from "../../../spec/fixtures/preview-rtc/fsm-cases.json";
import rollingFixture from "../../../spec/fixtures/preview-rtc/rolling-upgrade.json";
import datachannelFixture from "../../../spec/fixtures/preview-rtc/datachannel.json";
import {
  DATACHANNEL_MAX_MESSAGE_BYTES, decodeRTCDataChannelMessage, encodeRTCDataChannelEvent, negotiateRTCRoute,
  negotiateRTCTransport, nodePreviewWebRTCAdvertised, parseRTCSignal, PreviewRTCClient, RTC_CONNECT_TIMEOUT_MS,
  RTC_FRAME_TAGS, rtcSignalPath, RTCMachine, validatePreviewInputEvent, validateRTCSignal,
  type PreviewRTCClientOptions, type RTCFallbackReason, type RTCSignal, type RTCState,
} from "./preview-rtc";

type SignalCase = {
  name: string;
  valid: boolean;
  error?: string;
  payload: unknown;
};

type FsmStep = {
  op: string;
  at_ms: number;
  epoch?: number;
  generation?: number;
  degrade_reason?: string;
  state: string;
  accepted?: boolean;
  changed?: boolean;
  reason?: string;
};

type FsmCase = {
  name: string;
  capable: boolean;
  timeout_ms: number;
  initial: { state: string; reason: string };
  steps: FsmStep[];
};

type RollingCase = {
  name: string;
  hub_supports_rtc: boolean;
  node_capabilities: string[];
  signal_route: "present" | "absent";
  legacy_preview_route: boolean;
  signal: unknown;
  negotiated_transport: "webrtc" | "cdp";
  fallback: string;
  routed: boolean;
  http_status: number;
  node_calls: number;
};

type DataChannelCase = {
  name: string;
  valid: boolean;
  error?: string;
  channel: string;
  payload: Record<string, unknown>;
};

const signalingCases = signalingFixture.cases as SignalCase[];
const fsmCases = fsmFixture.cases as FsmCase[];
const rollingCases = rollingFixture.cases as RollingCase[];
const dataChannelCases = datachannelFixture.cases as DataChannelCase[];

const flush = async () => {
  for (let i = 0; i < 12; i++) await Promise.resolve();
};

type FakeTrack = { kind: string; readyState?: string; onended?: (() => void) | null };

class FakeDataChannel {
  readyState: RTCDataChannelState = "connecting";
  sent: (string | ArrayBuffer)[] = [];
  onopen: (() => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  closed = false;

  constructor(readonly label: string) {}

  send(data: string | ArrayBuffer) {
    this.sent.push(data);
  }

  close() {
    this.closed = true;
    this.readyState = "closed";
  }

  open() {
    this.readyState = "open";
    this.onopen?.();
  }
}

class FakePeerConnection {
  static created: FakePeerConnection[] = [];
  channels: FakeDataChannel[] = [];
  localDescription: { type: string; sdp: string } | null = null;
  remoteDescription: { type: string; sdp: string } | null = null;
  candidates: RTCIceCandidateInit[] = [];
  transceivers: { kind: string; init?: unknown }[] = [];
  connectionState: RTCPeerConnectionState = "new";
  closed = false;
  closeCount = 0;
  onicecandidate: ((ev: RTCPeerConnectionIceEvent) => void) | null = null;
  ontrack: ((ev: RTCTrackEvent) => void) | null = null;
  onconnectionstatechange: (() => void) | null = null;
  ondatachannel: (() => void) | null = null;

  constructor(readonly config: RTCConfiguration) {
    FakePeerConnection.created.push(this);
  }

  createDataChannel(label: string) {
    const dc = new FakeDataChannel(label);
    this.channels.push(dc);
    return dc as unknown as RTCDataChannel;
  }

  addTransceiver(kind: string, init?: RTCRtpTransceiverInit) {
    this.transceivers.push({ kind, init });
    return {} as RTCRtpTransceiver;
  }

  async createOffer() {
    return { type: "offer" as RTCSdpType, sdp: "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\n" };
  }

  async setLocalDescription(desc: { type: string; sdp?: string }) {
    this.localDescription = { type: desc.type, sdp: desc.sdp ?? "" };
  }

  async setRemoteDescription(desc: { type: string; sdp: string }) {
    this.remoteDescription = { type: desc.type, sdp: desc.sdp };
  }

  async addIceCandidate(init: RTCIceCandidateInit) {
    this.candidates.push(init);
  }

  close() {
    this.closed = true;
    this.closeCount += 1;
  }

  setConnectionState(state: RTCPeerConnectionState) {
    this.connectionState = state;
    this.onconnectionstatechange?.();
  }

  emitIce(candidate: RTCIceCandidate | null) {
    this.onicecandidate?.({ candidate } as unknown as RTCPeerConnectionIceEvent);
  }

  emitTrack(track: FakeTrack, streams: MediaStream[] = []) {
    this.ontrack?.({ track, streams } as unknown as RTCTrackEvent);
  }

  channel(label: string): FakeDataChannel {
    const found = this.channels.find((dc) => dc.label === label);
    if (!found) throw new Error(`missing channel ${label}`);
    return found;
  }
}

function manualTimers() {
  let seq = 1;
  const pending = new Map<number, { handler: () => void; delay: number }>();
  return {
    pending,
    setTimer: (handler: () => void, timeout: number) => {
      const id = seq++;
      pending.set(id, { handler, delay: timeout });
      return id as unknown as ReturnType<typeof setTimeout>;
    },
    clearTimer: (handle: ReturnType<typeof setTimeout>) => {
      pending.delete(handle as unknown as number);
    },
    fireAll: () => {
      const entries = [...pending.entries()];
      pending.clear();
      for (const [, timer] of entries) timer.handler();
    },
  };
}

const OFFER_REPLY = {
  ok: true,
  accepted: true,
  state: "connecting",
  transport: "webrtc",
  routed: true,
  epoch: 1,
  generation: 1,
  answer_sdp: "v=0\r\no=- 2 2 IN IP4 127.0.0.1\r\n",
  candidates: [
    { candidate: "candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host", sdp_mid: "0", sdp_mline_index: 0 },
  ],
};

function recorder() {
  const signals: RTCSignal[] = [];
  const states: { state: RTCState; reason: string; fallback: RTCFallbackReason | "" }[] = [];
  const tracks: (MediaStream | null)[] = [];
  return { signals, states, tracks };
}

function makeClient(
  overrides: Partial<PreviewRTCClientOptions> = {},
  reply: (signal: RTCSignal, abortSignal: AbortSignal) => Promise<unknown> = async (signal) => (signal.kind === "offer" ? OFFER_REPLY : { ok: true, routed: true, accepted: true }),
) {
  const rec = recorder();
  const timers = manualTimers();
  FakePeerConnection.created = [];
  const sendSignal = async (signal: RTCSignal, abortSignal: AbortSignal) => {
    rec.signals.push(signal);
    return reply(signal, abortSignal);
  };
  const client = new PreviewRTCClient({
    session: "sess-1",
    tab: "tab-1",
    sendSignal,
    onState: (state, reason, fallback) => rec.states.push({ state, reason, fallback }),
    onTrack: (stream) => rec.tracks.push(stream),
    createPeerConnection: (config) => new FakePeerConnection(config) as unknown as RTCPeerConnection,
    createMediaStream: (track) => ({ id: "stream-1", track } as unknown as MediaStream),
    now: () => 1000,
    setTimer: timers.setTimer,
    clearTimer: timers.clearTimer,
    ...overrides,
  });
  return { client, rec, timers };
}

describe("preview-rtc signaling fixture replay", () => {
  it("replays every signaling.json case against validateRTCSignal and parseRTCSignal", () => {
    expect(signalingCases.length).toBeGreaterThan(0);
    for (const c of signalingCases) {
      if (c.valid) {
        const parsed = validateRTCSignal(c.payload);
        expect(parsed.version).toBe(1);
        expect(parsed.kind).toBe((c.payload as { kind: string }).kind);
        expect(parseRTCSignal(JSON.stringify(c.payload))).toEqual(parsed);
        expect(parseRTCSignal(new TextEncoder().encode(JSON.stringify(c.payload)))).toEqual(parsed);
        // Unknown additive fields are ignored rather than rejected.
        const extended = { ...(c.payload as Record<string, unknown>), future_additive: { nested: [1, 2, 3] } };
        expect(validateRTCSignal(extended)).toEqual(parsed);
      } else {
        const error = c.error ?? "";
        expect(() => validateRTCSignal(c.payload), c.name).toThrow(error);
        expect(() => parseRTCSignal(JSON.stringify(c.payload)), c.name).toThrow(error);
      }
    }
  });

  it("rejects empty, malformed, oversized and mistyped signaling payloads", () => {
    expect(() => parseRTCSignal("   ")).toThrow("empty signaling payload");
    expect(() => parseRTCSignal("{")).toThrow("invalid signaling JSON");
    expect(() => validateRTCSignal(null)).toThrow("invalid signaling JSON");
    expect(() => validateRTCSignal({ ...(signalingCases[0].payload as Record<string, unknown>), session: 7 })).toThrow("invalid signaling JSON");
    expect(() => validateRTCSignal({
      version: 1, kind: "offer", session: "s1", tab: "tab-1", epoch: 1, generation: 1, sdp: "v=0\r\n", candidate: {},
    })).toThrow("offer must not carry candidate or degrade");
    expect(() => validateRTCSignal({
      version: 1, kind: "answer", session: "s1", tab: "tab-1", epoch: 1, generation: 1, sdp: "v=0\r\n", degrade: { reason: "error" },
    })).toThrow("answer must not carry candidate or degrade");
    expect(() => validateRTCSignal({
      version: 1, kind: "candidate", session: "s1", tab: "tab-1", epoch: 1, generation: 1, sdp: "v=0\r\n",
      candidate: { candidate: "c" },
    })).toThrow("candidate must not carry sdp or degrade");
    expect(() => validateRTCSignal({
      version: 1, kind: "candidate", session: "s1", tab: "tab-1", epoch: 1, generation: 1, candidate: { candidate: "" },
    })).toThrow("candidate requires a candidate string");
    expect(() => validateRTCSignal({
      version: 1, kind: "degrade", session: "s1", tab: "tab-1", epoch: 1, generation: 1, degrade: { reason: "error", detail: "x".repeat(513) },
    })).toThrow("degrade detail is too large");
    expect(() => validateRTCSignal({
      version: 1, kind: "offer", session: "s1", tab: "tab-1", epoch: 1, generation: 1, sdp: "x".repeat((32 << 10) + 1),
    })).toThrow("sdp is too large");
    expect(() => validateRTCSignal({
      version: 1, kind: "offer", session: "s1", tab: "tab-1", epoch: 1, generation: 1, sdp: "v=0\r\n", extra: true,
    })).not.toThrow();
  });
});

describe("preview-rtc fallback FSM fixture replay", () => {
  it("replays every fsm-cases.json step, including stale epoch/generation rejection and bounded timeout", () => {
    expect(fsmCases.length).toBeGreaterThan(0);
    for (const c of fsmCases) {
      const machine = new RTCMachine({ capable: c.capable, timeoutMs: c.timeout_ms });
      expect(machine.snapshot().state, `${c.name} initial state`).toBe(c.initial.state);
      expect(machine.snapshot().reason, `${c.name} initial reason`).toBe(c.initial.reason);
      for (const [index, step] of c.steps.entries()) {
        const label = `${c.name}[${index}] ${step.op}`;
        let result;
        switch (step.op) {
          case "offer":
            result = machine.offer(step.at_ms, step.epoch ?? 0, step.generation ?? 0);
            break;
          case "answer":
            result = machine.answer(step.at_ms, step.epoch ?? 0, step.generation ?? 0);
            break;
          case "candidate":
            result = machine.candidate(step.at_ms, step.epoch ?? 0, step.generation ?? 0);
            break;
          case "connected":
            result = machine.connected(step.at_ms, step.epoch ?? 0, step.generation ?? 0);
            break;
          case "degrade":
            result = machine.degrade(step.at_ms, step.epoch ?? 0, step.generation ?? 0, step.degrade_reason ?? "");
            break;
          case "tick":
            result = machine.tick(step.at_ms);
            break;
          case "close":
            result = machine.close();
            break;
          default:
            throw new Error(`${label}: unknown fixture op`);
        }
        expect(result.to, `${label} state`).toBe(step.state);
        expect(machine.snapshot().state, `${label} snapshot state`).toBe(step.state);
        if (step.reason !== undefined) expect(result.reason, `${label} reason`).toBe(step.reason);
        if (step.accepted !== undefined) expect(result.accepted, `${label} accepted`).toBe(step.accepted);
        if (step.changed !== undefined) expect(result.changed, `${label} changed`).toBe(step.changed);
      }
    }
  });

  it("rejects stale pairs and keeps degradation one-way and close idempotent", () => {
    const machine = new RTCMachine({ capable: true, timeoutMs: RTC_CONNECT_TIMEOUT_MS });
    expect(machine.snapshot()).toEqual({ state: "idle", reason: "", epoch: 0, generation: 0 });
    expect(machine.offer(0, 1, 1).to).toBe("connecting");
    expect(machine.deadline()).toBe(RTC_CONNECT_TIMEOUT_MS);
    expect(machine.connected(100, 1, 1).accepted).toBe(false);
    expect(machine.answer(100, 1, 0).accepted).toBe(false);
    expect(machine.connected(100, 0, 9).accepted).toBe(false);
    expect(machine.connected(100, 1, 2).to).toBe("webrtc");
    expect(machine.deadline()).toBeNull();
    expect(machine.degrade(200, 1, 3, "bogus").reason).toBe("error");
    expect(machine.snapshot().state).toBe("degraded_cdp");
    // Already degraded keeps its first reason and cannot move back.
    expect(machine.degrade(300, 2, 1, "ice_timeout").reason).toBe("error");
    expect(machine.connected(400, 3, 1).to).toBe("degraded_cdp");
    expect(machine.offer(500, 4, 1).to).toBe("degraded_cdp");
    const closed = machine.close();
    expect(closed).toMatchObject({ to: "closed", reason: "closed", accepted: true, changed: true });
    expect(machine.close()).toMatchObject({ to: "closed", reason: "closed", accepted: true, changed: false });
    expect(machine.offer(600, 9, 9).accepted).toBe(false);
  });

  it("bounds the connect timeout from the offer time even with later events", () => {
    const machine = new RTCMachine({ capable: true, timeoutMs: 4000 });
    machine.offer(10_000, 1, 1);
    expect(machine.deadline()).toBe(14_000);
    expect(machine.candidate(13_999, 1, 2).to).toBe("connecting");
    expect(machine.tick(14_000)).toMatchObject({ to: "degraded_cdp", reason: "ice_timeout" });
    expect(machine.tick(30_000).reason).toBe("ice_timeout");
  });
});

describe("preview-rtc rolling-upgrade fixture replay", () => {
  it("replays every rolling-upgrade.json negotiation case", () => {
    expect(rollingCases.length).toBeGreaterThan(0);
    for (const c of rollingCases) {
      const outcome = negotiateRTCRoute({
        hubSupportsRTC: c.hub_supports_rtc,
        nodeCapabilities: c.node_capabilities,
        signalRoute: c.signal_route,
      }, c.signal);
      expect(outcome.negotiatedTransport, c.name).toBe(c.negotiated_transport);
      expect(outcome.fallback, c.name).toBe(c.fallback);
      expect(outcome.routed, c.name).toBe(c.routed);
      expect(outcome.httpStatus, c.name).toBe(c.http_status);
      expect(outcome.nodeCalls, c.name).toBe(c.node_calls);
    }
  });

  it("negotiates WebRTC only when hub and node both support it", () => {
    expect(negotiateRTCTransport(false, ["preview_webrtc_v1"])).toEqual({ transport: "cdp", fallback: "hub_legacy", routed: false });
    expect(negotiateRTCTransport(true, ["sessions", "preview"])).toEqual({ transport: "cdp", fallback: "capability_absent", routed: false });
    expect(negotiateRTCTransport(true, ["sessions", "preview", "preview_webrtc_v1"])).toEqual({ transport: "webrtc", fallback: "", routed: true });
  });
});

describe("preview-rtc DataChannel fixture replay", () => {
  it("replays every datachannel.json case for text, validation and binary round trip", () => {
    expect(dataChannelCases.length).toBeGreaterThan(0);
    for (const c of dataChannelCases) {
      if (c.valid) {
        const textDecoded = decodeRTCDataChannelMessage(c.channel, true, JSON.stringify(c.payload));
        expect(textDecoded, c.name).toEqual(c.payload);
        const frame = encodeRTCDataChannelEvent(c.payload);
        expect(frame[0], `${c.name} version`).toBe(1);
        expect(frame[1], `${c.name} tag`).toBe(RTC_FRAME_TAGS[String(c.payload.t)]);
        const view = new DataView(frame.buffer, frame.byteOffset, frame.byteLength);
        expect(view.getUint32(2, false), `${c.name} length`).toBe(frame.byteLength - 6);
        const binaryDecoded = decodeRTCDataChannelMessage(c.channel, false, frame);
        expect(binaryDecoded, c.name).toEqual(c.payload);
        expect(decodeRTCDataChannelMessage(c.channel, false, frame.buffer as ArrayBuffer), c.name).toEqual(c.payload);
        expect(validatePreviewInputEvent(c.payload), c.name).toEqual(c.payload);
      } else {
        const error = c.error ?? "";
        expect(() => validatePreviewInputEvent(c.payload), c.name).toThrow(error);
        expect(() => decodeRTCDataChannelMessage(c.channel, true, JSON.stringify(c.payload)), c.name).toThrow(error);
        expect(() => encodeRTCDataChannelEvent(c.payload), c.name).toThrow(error);
      }
    }
  });

  it("enforces the 64 KiB message bound, frame structure and channel contract", () => {
    expect(DATACHANNEL_MAX_MESSAGE_BYTES).toBe(65536);
    expect(datachannelFixture.max_message_bytes).toBe(65536);
    expect(() => decodeRTCDataChannelMessage("unknown", true, "{}")).toThrow("unsupported data channel");
    expect(() => decodeRTCDataChannelMessage("input", true, "  ")).toThrow("empty data channel message");
    expect(() => decodeRTCDataChannelMessage("input", true, " ".repeat(DATACHANNEL_MAX_MESSAGE_BYTES + 1))).toThrow("data channel message is too large");
    expect(() => decodeRTCDataChannelMessage("input", true, new Uint8Array([0xff, 0xfe]))).toThrow("not valid UTF-8");
    expect(() => decodeRTCDataChannelMessage("input", false, new Uint8Array([1, 2, 3]))).toThrow("truncated data channel frame");
    expect(() => decodeRTCDataChannelMessage("input", false, new Uint8Array([1, 1, 0, 0, 0, 0]))).toThrow("empty data channel message");
    const wrongVersion = encodeRTCDataChannelEvent({ t: "reload" });
    wrongVersion[0] = 2;
    expect(() => decodeRTCDataChannelMessage("control", false, wrongVersion)).toThrow("unsupported data channel frame version 2");
    const unknownTag = encodeRTCDataChannelEvent({ t: "reload" });
    unknownTag[1] = 99;
    expect(() => decodeRTCDataChannelMessage("control", false, unknownTag)).toThrow("unknown data channel frame tag 99");
    const mismatch = encodeRTCDataChannelEvent({ t: "reload" });
    mismatch[1] = RTC_FRAME_TAGS.back;
    expect(() => decodeRTCDataChannelMessage("control", false, mismatch)).toThrow("data channel frame tag does not match event");
    const badLength = encodeRTCDataChannelEvent({ t: "reload" });
    new DataView(badLength.buffer).setUint32(2, 1, false);
    expect(() => decodeRTCDataChannelMessage("control", false, badLength)).toThrow("invalid data channel frame length");
    expect(() => decodeRTCDataChannelMessage("control", false, "{}")).toThrow("truncated data channel frame");

    const huge = { t: "text", text: "ok", padding: "x".repeat(DATACHANNEL_MAX_MESSAGE_BYTES) };
    expect(() => encodeRTCDataChannelEvent(huge)).toThrow("data channel message is too large");
    const hugeText = { t: "text", text: "x".repeat(17 << 10) };
    expect(() => encodeRTCDataChannelEvent(hugeText)).toThrow("text is too large");
    expect(() => validatePreviewInputEvent({ t: "mouse", type: "down", x: "1", y: 2 })).toThrow("invalid data channel JSON");
    expect(() => validatePreviewInputEvent({ t: "mouse", type: "down", x: 1, y: 2, buttons: 1.5 })).toThrow("invalid data channel JSON");
    expect(() => validatePreviewInputEvent({ t: "select_choose", id: 1, index: 1.5 })).toThrow("invalid data channel JSON");
    expect(() => validatePreviewInputEvent({ t: "heartbeat", seq: -1 })).toThrow("invalid data channel JSON");
    expect(() => validatePreviewInputEvent({ t: "nav", url: "" })).toThrow("nav needs url");
    expect(() => validatePreviewInputEvent({ t: "key", type: "down", key: "", code: "", key_code: 0 })).toThrow("key event needs key, code or key_code");
    expect(() => validatePreviewInputEvent({ t: "resize", w: 500, h: 600, dpr: 9 })).toThrow("resize dpr is out of range");
    expect(() => validatePreviewInputEvent({ t: "select_choose", id: 1, index: 1_000_001 })).toThrow("select_choose index is out of range");
    expect(() => validatePreviewInputEvent({ t: "select_close", id: 0 })).toThrow("select_close needs id");
    expect(() => validatePreviewInputEvent({ t: "dialog", accept: true, text: "x".repeat(17 << 10) })).toThrow("dialog text is too large");
  });
});

describe("preview-rtc route and advertisement helpers", () => {
  it("builds the signaling path and reads the additive machine capability projection", () => {
    expect(rtcSignalPath("m 1/x")).toBe("/machines/m%201%2Fx/preview/rtc/signal");
    expect(nodePreviewWebRTCAdvertised({ preview_webrtc: true })).toBe(true);
    expect(nodePreviewWebRTCAdvertised({ preview_webrtc: false })).toBe(false);
    expect(nodePreviewWebRTCAdvertised({ id: "m1", name: "box" })).toBe(false);
    expect(nodePreviewWebRTCAdvertised({ capabilities: ["preview", "preview_webrtc_v1"] })).toBe(false);
    expect(nodePreviewWebRTCAdvertised({ preview_webrtc: "true" })).toBe(false);
    expect(nodePreviewWebRTCAdvertised(null)).toBe(false);
  });
});

describe("PreviewRTCClient negotiation, timeout and silent fallback", () => {
  it("enforces the 4 s connect timeout, sends degrade(ice_timeout) and falls back one-way", async () => {
    const { client, rec, timers } = makeClient();
    client.start();
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
    const offer = rec.signals[0];
    expect(validateRTCSignal(offer)).toMatchObject({ kind: "offer", session: "sess-1", tab: "tab-1", epoch: 1, generation: 1 });
    expect(offer.sdp).toContain("v=0");
    expect(client.state()).toBe("connecting");
    expect([...timers.pending.values()].map((t) => t.delay)).toEqual([RTC_CONNECT_TIMEOUT_MS]);
    const pc = FakePeerConnection.created[0];
    expect(pc.remoteDescription).toEqual({ type: "answer", sdp: OFFER_REPLY.answer_sdp });
    expect(pc.candidates).toHaveLength(1);
    expect(pc.transceivers.map((t) => t.kind)).toEqual(["video"]);
    expect(FakePeerConnection.created).toHaveLength(1);

    pc.emitIce({ candidate: "candidate:2 1 udp 1 127.0.0.1 6000 typ host", sdpMid: "0", sdpMLineIndex: 0, usernameFragment: null } as unknown as RTCIceCandidate);
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "candidate"]);
    expect(rec.signals[1].generation).toBeGreaterThan(offer.generation);

    timers.fireAll();
    await flush();
    const degrade = rec.signals[rec.signals.length - 1];
    expect(degrade.kind).toBe("degrade");
    expect(degrade.degrade).toEqual({ reason: "ice_timeout", detail: "no candidate pair within timeout" });
    expect(degrade.generation).toBeGreaterThan(rec.signals[1].generation);
    expect(validateRTCSignal(degrade).kind).toBe("degrade");
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("ice_timeout");
    expect(rec.states[rec.states.length - 1]).toMatchObject({ state: "degraded_cdp", reason: "ice_timeout", fallback: "ice_timeout" });
    expect(pc.closed).toBe(true);
    expect(pc.onicecandidate).toBeNull();
    expect(pc.ontrack).toBeNull();
    expect(pc.onconnectionstatechange).toBeNull();
    for (const dc of pc.channels) {
      expect(dc.closed).toBe(true);
      expect(dc.onopen).toBeNull();
      expect(dc.onclose).toBeNull();
      expect(dc.onerror).toBeNull();
    }
    expect(timers.pending.size).toBe(0);
    expect(client.sendEvent({ t: "reload" })).toBe(false);

    // A late connected event cannot revive WebRTC and no further signals leave the client.
    const count = rec.signals.length;
    pc.emitIce({ candidate: "candidate:3 1 udp 1 127.0.0.1 7000 typ host", sdpMid: "0", sdpMLineIndex: 0 } as unknown as RTCIceCandidate);
    await flush();
    expect(rec.signals).toHaveLength(count);
    expect(client.state()).toBe("degraded_cdp");
    expect(client.machine.connected(2000, 9, 9).to).toBe("degraded_cdp");
  });

  it("stays silently on CDP when the node does not advertise preview_webrtc_v1", () => {
    const { client, rec, timers } = makeClient({ capable: false });
    client.start();
    expect(rec.signals).toEqual([]);
    expect(FakePeerConnection.created).toEqual([]);
    expect(timers.pending.size).toBe(0);
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("capability_absent");
    expect(rec.states).toEqual([{ state: "degraded_cdp", reason: "capability_absent", fallback: "capability_absent" }]);
    expect(client.sendEvent({ t: "mouse", type: "move", x: 1, y: 2 })).toBe(false);
  });

  it("stays silently on CDP when the hub returns 404 (old hub)", async () => {
    const { client, rec, timers } = makeClient({}, async () => {
      throw Object.assign(new Error("not found"), { status: 404 });
    });
    client.start();
    await flush();
    expect(rec.signals).toHaveLength(1);
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("hub_legacy");
    expect(rec.states[rec.states.length - 1]).toMatchObject({ state: "degraded_cdp", fallback: "hub_legacy" });
    expect(timers.pending.size).toBe(0);
    const pc = FakePeerConnection.created[0];
    expect(pc.closed).toBe(true);
    expect(client.sendEvent({ t: "reload" })).toBe(false);
  });

  it("stays silently on CDP when the hub returns routed=false with capability_absent", async () => {
    const { client, rec, timers } = makeClient({}, async () => ({
      ok: true, transport: "cdp", fallback: "capability_absent", routed: false, epoch: 1, generation: 1,
    }));
    client.start();
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("capability_absent");
    expect(timers.pending.size).toBe(0);
    expect(FakePeerConnection.created[0].closed).toBe(true);
    expect(rec.tracks).toEqual([]);
  });

  it("reports unsupported when the browser has no WebRTC implementation", () => {
    const signals: RTCSignal[] = [];
    const states: { state: RTCState; fallback: RTCFallbackReason | "" }[] = [];
    const client = new PreviewRTCClient({
      session: "sess-1",
      sendSignal: async (signal) => {
        signals.push(signal);
        return OFFER_REPLY;
      },
      onState: (state, _reason, fallback) => states.push({ state, fallback }),
    });
    client.start();
    expect(signals).toEqual([]);
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("unsupported");
    expect(states).toEqual([{ state: "degraded_cdp", fallback: "unsupported" }]);
  });
});

describe("PreviewRTCClient DataChannel input, track and teardown", () => {
  it("routes open DataChannel input/control events, falls back per channel and surfaces the video track", async () => {
    const { client, rec, timers } = makeClient();
    client.start();
    await flush();
    const pc = FakePeerConnection.created[0];
    const input = pc.channel("input");
    const control = pc.channel("control");
    expect(client.sendEvent({ t: "mouse", type: "move", x: 1, y: 2 })).toBe(false);
    input.open();
    control.open();
    expect(client.dataChannelsOpen()).toEqual({ input: true, control: true });

    // While still connecting, an open channel already carries input.
    expect(client.sendEvent({ t: "mouse", type: "move", x: 12, y: 22, buttons: 1, mods: 0, button: "left" })).toBe(true);
    expect(input.sent).toHaveLength(1);
    expect(decodeRTCDataChannelMessage("input", false, input.sent[0] as ArrayBuffer)).toEqual({
      t: "mouse", type: "move", x: 12, y: 22, buttons: 1, mods: 0, button: "left",
    });

    pc.setConnectionState("connected");
    expect(client.state()).toBe("webrtc");
    expect(timers.pending.size).toBe(0);
    expect(rec.states[rec.states.length - 1]).toMatchObject({ state: "webrtc", reason: "" });

    // size maps to the control channel's resize event; stream-only messages stay on CDP.
    expect(client.sendEvent({ t: "size", w: 500, h: 600, dpr: 2, mobile: false })).toBe(true);
    expect(decodeRTCDataChannelMessage("control", false, control.sent[0] as ArrayBuffer)).toEqual({
      t: "resize", w: 500, h: 600, dpr: 2, mobile: false,
    });
    expect(client.sendEvent({ t: "select_choose", id: 4, index: 0 })).toBe(true);
    expect(client.sendEvent({ t: "features", select: true, png: true })).toBe(false);
    expect(client.sendEvent({ t: "shot", id: 1 })).toBe(false);
    expect(client.sendEvent({ t: "text", text: "" })).toBe(false);
    expect(input.sent).toHaveLength(1);
    expect(control.sent).toHaveLength(2);

    // Video track is surfaced once and audio tracks are ignored.
    const track: FakeTrack = { kind: "video", readyState: "live", onended: null };
    pc.emitTrack({ kind: "audio" }, []);
    expect(rec.tracks).toEqual([]);
    pc.emitTrack(track, []);
    expect(rec.tracks).toHaveLength(1);
    expect(rec.tracks[0]).not.toBeNull();
    pc.emitTrack(track, []);
    expect(rec.tracks).toHaveLength(1);
    track.onended?.();
    expect(rec.tracks[rec.tracks.length - 1]).toBeNull();

    // Closing a channel degrades once to CDP with an error degrade signal and closes the peer.
    input.open();
    control.open();
    control.onclose?.();
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("error");
    expect(rec.signals[rec.signals.length - 1]).toMatchObject({ kind: "degrade", degrade: { reason: "error" } });
    expect(pc.closed).toBe(true);
    expect(client.sendEvent({ t: "mouse", type: "move", x: 1, y: 2 })).toBe(false);

    // Closing the same channel again after fallback does not emit another degrade.
    const signalCount = rec.signals.length;
    control.onclose?.();
    expect(rec.signals).toHaveLength(signalCount);
  });

  it("releases peer, channels, listeners and timers on close with zero leaks", async () => {
    const { client, rec, timers } = makeClient();
    client.start();
    await flush();
    const pc = FakePeerConnection.created[0];
    pc.channel("input").open();
    pc.channel("control").open();
    const track: FakeTrack = { kind: "video", readyState: "live", onended: null };
    pc.emitTrack(track, []);
    pc.setConnectionState("connected");
    const stream = rec.tracks[0];
    expect(stream).not.toBeNull();

    client.close();
    expect(client.state()).toBe("closed");
    expect(pc.closed).toBe(true);
    expect(pc.closeCount).toBe(1);
    expect(pc.onicecandidate).toBeNull();
    expect(pc.ontrack).toBeNull();
    expect(pc.onconnectionstatechange).toBeNull();
    expect(pc.ondatachannel).toBeNull();
    for (const dc of pc.channels) {
      expect(dc.closed).toBe(true);
      expect(dc.onopen).toBeNull();
      expect(dc.onclose).toBeNull();
      expect(dc.onerror).toBeNull();
      expect(dc.onmessage).toBeNull();
    }
    expect(track.onended).toBeNull();
    expect(rec.tracks[rec.tracks.length - 1]).toBeNull();
    expect(timers.pending.size).toBe(0);
    const signalsAfterClose = rec.signals.length;
    const statesAfterClose = rec.states.length;
    expect(client.sendEvent({ t: "reload" })).toBe(false);
    client.close();
    expect(pc.closeCount).toBe(1);
    expect(rec.signals).toHaveLength(signalsAfterClose);
    expect(rec.states).toHaveLength(statesAfterClose);
  });

  it("ignores a late offer reply and clears the connect timer when closed while connecting", async () => {
    const resolvers: ((value: unknown) => void)[] = [];
    const { client, rec, timers } = makeClient({}, (signal) => {
      if (signal.kind !== "offer") return Promise.resolve({ ok: true, routed: true });
      return new Promise((resolve) => {
        resolvers.push(resolve);
      });
    });
    client.start();
    await flush();
    expect(timers.pending.size).toBe(1);
    const pc = FakePeerConnection.created[0];
    client.close();
    expect(timers.pending.size).toBe(0);
    const statesAtClose = rec.states.length;
    resolvers[0]?.(OFFER_REPLY);
    await flush();
    expect(pc.remoteDescription).toBeNull();
    expect(rec.states).toHaveLength(statesAtClose);
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
  });
});

describe("PreviewRTCClient serial signaling queue", () => {
  const iceCandidate = (seq: number) => ({
    candidate: `candidate:${seq} 1 udp 2122260223 127.0.0.1 ${5000 + seq} typ host`,
    sdpMid: "0",
    sdpMLineIndex: 0,
    usernameFragment: null,
  }) as unknown as RTCIceCandidate;

  it("buffers local ICE candidates until the offer is accepted and posts signals serially with monotonic generations", async () => {
    const offerResolvers: ((value: unknown) => void)[] = [];
    const candidateResolvers: ((value: unknown) => void)[] = [];
    const { client, rec } = makeClient({}, (signal) => {
      if (signal.kind === "offer") {
        return new Promise((resolve) => {
          offerResolvers.push(resolve);
        });
      }
      if (signal.kind === "candidate") {
        return new Promise((resolve) => {
          candidateResolvers.push(resolve);
        });
      }
      return Promise.resolve({ ok: true, accepted: true, routed: true });
    });
    client.start();
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
    const pc = FakePeerConnection.created[0];

    // Candidates gathered while the offer POST is still in flight wait in memory.
    pc.emitIce(iceCandidate(1));
    pc.emitIce(iceCandidate(2));
    pc.emitIce(iceCandidate(3));
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
    expect(candidateResolvers).toHaveLength(0);

    offerResolvers[0]?.(OFFER_REPLY);
    await flush();
    // The first candidate is on the wire; the second waits for its response before being posted.
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "candidate"]);
    expect(rec.signals[1].candidate?.candidate).toContain("candidate:1 ");
    expect(rec.signals[1].generation).toBeGreaterThan(rec.signals[0].generation);
    expect(rec.signals[1].generation).toBeGreaterThan(0);
    expect(candidateResolvers).toHaveLength(1);

    candidateResolvers[0]?.({ ok: true, accepted: true, routed: true });
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "candidate", "candidate"]);
    expect(rec.signals[2].candidate?.candidate).toContain("candidate:2 ");
    expect(candidateResolvers).toHaveLength(2);

    candidateResolvers[1]?.({ ok: true, accepted: true, routed: true });
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "candidate", "candidate", "candidate"]);
    expect(rec.signals[3].candidate?.candidate).toContain("candidate:3 ");
    expect(candidateResolvers).toHaveLength(3);
    candidateResolvers[2]?.({ ok: true, accepted: true, routed: true });
    await flush();

    // A candidate gathered after acceptance joins the same serial queue in order.
    pc.emitIce(iceCandidate(4));
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "candidate", "candidate", "candidate", "candidate"]);
    expect(rec.signals[4].candidate?.candidate).toContain("candidate:4 ");
    expect(rec.signals.map((s) => s.generation)).toEqual([1, 2, 3, 4, 5]);
    expect(rec.signals.map((s) => s.epoch)).toEqual([1, 1, 1, 1, 1]);
    for (const signal of rec.signals) expect(() => validateRTCSignal(signal)).not.toThrow();
  });

  it("discards unsent queued candidates on timeout fallback while ordering degrade after the offer", async () => {
    const offerResolvers: ((value: unknown) => void)[] = [];
    const { client, rec, timers } = makeClient({}, (signal) => {
      if (signal.kind === "offer") {
        return new Promise((resolve) => {
          offerResolvers.push(resolve);
        });
      }
      return Promise.resolve({ ok: true, accepted: true, routed: true, state: "degraded_cdp", transport: "cdp" });
    });
    client.start();
    await flush();
    const pc = FakePeerConnection.created[0];
    pc.emitIce(iceCandidate(1));
    pc.emitIce(iceCandidate(2));
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);

    timers.fireAll();
    await flush();
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("ice_timeout");
    // Degrade waits for the in-flight offer to settle so no POST overtakes another.
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);

    offerResolvers[0]?.(OFFER_REPLY);
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "degrade"]);
    expect(rec.signals[1].degrade?.reason).toBe("ice_timeout");
    expect(rec.signals[1].generation).toBeGreaterThan(rec.signals[0].generation);
    expect(rec.signals.some((s) => s.kind === "candidate")).toBe(false);
    expect(rec.signals).toHaveLength(2);
  });

  it("aborts a hung in-flight offer POST on the 4s ICE timeout so the queued degrade posts", async () => {
    let offerAborted = false;
    const { client, rec, timers } = makeClient({}, (signal, abortSignal) => {
      if (signal.kind === "offer") {
        return new Promise((_resolve, reject) => {
          abortSignal.addEventListener("abort", () => {
            offerAborted = abortSignal.aborted;
            reject(new Error("offer POST aborted"));
          }, { once: true });
        });
      }
      return Promise.resolve({ ok: true, accepted: true, routed: true, state: "degraded_cdp", transport: "cdp" });
    });
    client.start();
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
    expect(offerAborted).toBe(false);
    expect(timers.pending.size).toBe(1);

    timers.fireAll();
    await flush();
    expect(offerAborted).toBe(true);
    expect(client.state()).toBe("degraded_cdp");
    expect(client.fallbackReason()).toBe("ice_timeout");
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer", "degrade"]);
    expect(rec.signals[1].degrade?.reason).toBe("ice_timeout");
    expect(rec.signals[1].epoch).toBe(rec.signals[0].epoch);
    expect(rec.signals[1].generation).toBeGreaterThan(rec.signals[0].generation);
    for (const signal of rec.signals) expect(() => validateRTCSignal(signal)).not.toThrow();
  });

  it("drops buffered candidates on close while the offer is still in flight", async () => {
    const offerResolvers: ((value: unknown) => void)[] = [];
    const { client, rec } = makeClient({}, (signal) => {
      if (signal.kind === "offer") {
        return new Promise((resolve) => {
          offerResolvers.push(resolve);
        });
      }
      return Promise.resolve({ ok: true, accepted: true, routed: true });
    });
    client.start();
    await flush();
    const pc = FakePeerConnection.created[0];
    pc.emitIce(iceCandidate(1));
    pc.emitIce(iceCandidate(2));
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);

    client.close();
    expect(client.state()).toBe("closed");
    offerResolvers[0]?.(OFFER_REPLY);
    await flush();
    await flush();
    expect(rec.signals.map((s) => s.kind)).toEqual(["offer"]);
    expect(client.sendEvent({ t: "reload" })).toBe(false);
  });
});
