// WebRTC signaling, fallback state machine and DataChannel input bridge for the preview panel
// (spec/fixtures/preview-rtc/{signaling,fsm-cases,rolling-upgrade,datachannel}.json,
// docs/web/preview.md "WebRTC signaling contract"). Pure protocol logic: no React, no panel state.
// The node peer is server/internal/modules/screen-share/nodescreen/rtc_peer.go and the hub relay is
// server/internal/hub/previeworigin/rtc_signal.go; the browser speaks the same versioned wire contract.

export const PREVIEW_WEBRTC_CAPABILITY = "preview_webrtc_v1";
export const RTC_SIGNAL_VERSION = 1;
export const RTC_CONNECT_TIMEOUT_MS = 4000;
export const RTC_SIGNAL_MAX_BODY = 64 << 10;
export const RTC_SIGNAL_MAX_SDP = 32 << 10;
export const RTC_SIGNAL_MAX_CANDIDATE = 2048;
export const RTC_SIGNAL_MAX_DETAIL = 512;
export const DATACHANNEL_MAX_MESSAGE_BYTES = 65536;
export const DATACHANNEL_INPUT = "input";
export const DATACHANNEL_CONTROL = "control";

export type RTCSignalKind = "offer" | "answer" | "candidate" | "degrade";
export type RTCTransport = "webrtc" | "cdp";
export type RTCState = "idle" | "connecting" | "webrtc" | "degraded_cdp" | "closed";
export type RTCFallbackReason = "capability_absent" | "ice_timeout" | "error" | "unsupported" | "hub_legacy";
export type RTCDegradeReason = "capability_absent" | "ice_timeout" | "error" | "unsupported";

export const RTC_SIGNAL_KINDS: readonly RTCSignalKind[] = ["offer", "answer", "candidate", "degrade"];
export const RTC_FALLBACK_REASONS: readonly RTCFallbackReason[] = [
  "capability_absent", "ice_timeout", "error", "unsupported", "hub_legacy",
];
export const RTC_DEGRADE_REASONS: readonly RTCDegradeReason[] = [
  "capability_absent", "ice_timeout", "error", "unsupported",
];

export interface RTCCandidate {
  candidate: string;
  sdp_mid?: string;
  sdp_mline_index?: number;
  username_fragment?: string;
}

export interface RTCDegrade {
  reason: RTCDegradeReason;
  detail?: string;
}

export interface RTCSignal {
  version: 1;
  kind: RTCSignalKind;
  session: string;
  tab: string;
  epoch: number;
  generation: number;
  sdp?: string;
  candidate?: RTCCandidate;
  degrade?: RTCDegrade;
}

export function isRTCSignalKind(value: unknown): value is RTCSignalKind {
  return typeof value === "string" && (RTC_SIGNAL_KINDS as readonly string[]).includes(value);
}

export function isRTCFallbackReason(value: unknown): value is RTCFallbackReason {
  return typeof value === "string" && (RTC_FALLBACK_REASONS as readonly string[]).includes(value);
}

export function isRTCDegradeReason(value: unknown): value is RTCDegradeReason {
  return typeof value === "string" && (RTC_DEGRADE_REASONS as readonly string[]).includes(value);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function invalidSignal(what = "invalid signaling JSON"): never {
  throw new Error(what);
}

function utf8Encoder(): TextEncoder {
  return new TextEncoder();
}

/** UTF-8 byte length of a string, matching Go's len on a decoded JSON string. */
export function utf8ByteLength(text: string): number {
  return utf8Encoder().encode(text).byteLength;
}

function isWellFormedText(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff) {
      const next = text.charCodeAt(i + 1);
      if (!(next >= 0xdc00 && next <= 0xdfff)) return false;
      i++;
    } else if (c >= 0xdc00 && c <= 0xdfff) {
      return false;
    }
  }
  return true;
}

function isPrintableRTCString(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c < 0x20 || c === 0x7f) return false;
  }
  return true;
}

function readString(rec: Record<string, unknown>, key: string, error = "invalid signaling JSON"): string {
  const raw = rec[key];
  if (raw === undefined || raw === null) return "";
  if (typeof raw !== "string") invalidSignal(error);
  return raw;
}

function readInteger(rec: Record<string, unknown>, key: string, min: number, max: number, error = "invalid signaling JSON"): number | undefined {
  const raw = rec[key];
  if (raw === undefined || raw === null) return undefined;
  if (typeof raw !== "number" || !Number.isSafeInteger(raw) || raw < min || raw > max) invalidSignal(error);
  return raw;
}

function validateBinding(raw: unknown, name: "session" | "tab"): string {
  let value = "";
  if (raw !== undefined && raw !== null) {
    if (typeof raw !== "string") invalidSignal();
    value = raw;
  }
  if (value === "") throw new Error(`${name} is required`);
  if (utf8ByteLength(value) > 128) throw new Error(`${name} is too long`);
  for (let i = 0; i < value.length; i++) {
    const c = value.charCodeAt(i);
    const ok = (c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122) ||
      c === 45 || c === 95 || c === 46 || c === 58;
    if (!ok) throw new Error(`${name} contains an invalid character`);
  }
  return value;
}

function readCandidateShape(raw: unknown): Required<Pick<RTCCandidate, "candidate" | "sdp_mid" | "username_fragment">> & { sdp_mline_index?: number } {
  if (!isRecord(raw)) invalidSignal();
  const candidate = readString(raw, "candidate");
  const sdpMid = readString(raw, "sdp_mid");
  const usernameFragment = readString(raw, "username_fragment");
  const rawIndex = raw.sdp_mline_index;
  let index: number | undefined;
  if (rawIndex !== undefined && rawIndex !== null) {
    if (typeof rawIndex !== "number" || !Number.isSafeInteger(rawIndex) || rawIndex < 0 || rawIndex > 65535) invalidSignal();
    index = rawIndex;
  }
  return { candidate, sdp_mid: sdpMid, username_fragment: usernameFragment, sdp_mline_index: index };
}

function validateCandidateValues(shape: ReturnType<typeof readCandidateShape>): RTCCandidate {
  if (shape.candidate.trim() === "") throw new Error("candidate requires a candidate string");
  if (utf8ByteLength(shape.candidate) > RTC_SIGNAL_MAX_CANDIDATE) throw new Error("candidate is too large");
  if (!isPrintableRTCString(shape.candidate) || !isPrintableRTCString(shape.sdp_mid) || !isPrintableRTCString(shape.username_fragment)) {
    throw new Error("candidate contains a control character");
  }
  if (shape.sdp_mid.length > 64 || shape.username_fragment.length > 256) throw new Error("candidate attributes are too large");
  if (shape.sdp_mline_index !== undefined && shape.sdp_mline_index > 255) throw new Error("candidate sdp_mline_index is out of range");
  const out: RTCCandidate = { candidate: shape.candidate };
  if (shape.sdp_mid) out.sdp_mid = shape.sdp_mid;
  if (shape.sdp_mline_index !== undefined) out.sdp_mline_index = shape.sdp_mline_index;
  if (shape.username_fragment) out.username_fragment = shape.username_fragment;
  return out;
}

function readDegradeShape(raw: unknown): { reason: string; detail: string } {
  if (!isRecord(raw)) invalidSignal();
  return { reason: readString(raw, "reason"), detail: readString(raw, "detail") };
}

function validateDegradeValues(shape: { reason: string; detail: string }): RTCDegrade {
  if (!isRTCDegradeReason(shape.reason)) throw new Error(`unknown fallback reason "${shape.reason}"`);
  if (utf8ByteLength(shape.detail) > RTC_SIGNAL_MAX_DETAIL) throw new Error("degrade detail is too large");
  const out: RTCDegrade = { reason: shape.reason };
  if (shape.detail) out.detail = shape.detail;
  return out;
}

/** Validates one decoded signaling envelope against the version 1 wire contract. Unknown additive fields are
 *  ignored; any other deviation throws with the stable error text the fixtures expect. */
export function validateRTCSignal(value: unknown): RTCSignal {
  if (!isRecord(value)) invalidSignal();
  const rawVersion = value.version;
  let version = 0;
  if (rawVersion !== undefined && rawVersion !== null) {
    if (typeof rawVersion !== "number" || !Number.isInteger(rawVersion)) invalidSignal();
    version = rawVersion;
  }
  if (version !== RTC_SIGNAL_VERSION) throw new Error(`unsupported signaling version ${version}`);

  const session = validateBinding(value.session, "session");
  const tab = validateBinding(value.tab, "tab");

  const epoch = readInteger(value, "epoch", 0, Number.MAX_SAFE_INTEGER) ?? 0;
  const generation = readInteger(value, "generation", 0, Number.MAX_SAFE_INTEGER) ?? 0;
  if (epoch === 0 || generation === 0) throw new Error("epoch and generation must be positive");

  let kind = "";
  if (value.kind !== undefined && value.kind !== null) {
    if (typeof value.kind !== "string") invalidSignal();
    kind = value.kind;
  }
  const sdp = readString(value, "sdp");
  const candidateShape = value.candidate !== undefined && value.candidate !== null ? readCandidateShape(value.candidate) : null;
  const degradeShape = value.degrade !== undefined && value.degrade !== null ? readDegradeShape(value.degrade) : null;

  switch (kind) {
    case "offer":
    case "answer": {
      if (candidateShape !== null || degradeShape !== null) throw new Error(`${kind} must not carry candidate or degrade`);
      if (sdp.trim() === "") throw new Error(`${kind} requires sdp`);
      if (utf8ByteLength(sdp) > RTC_SIGNAL_MAX_SDP) throw new Error("sdp is too large");
      return { version: 1, kind, session, tab, epoch, generation, sdp };
    }
    case "candidate": {
      if (sdp !== "" || degradeShape !== null) throw new Error("candidate must not carry sdp or degrade");
      if (candidateShape === null) throw new Error("candidate requires candidate");
      return { version: 1, kind, session, tab, epoch, generation, candidate: validateCandidateValues(candidateShape) };
    }
    case "degrade": {
      if (sdp !== "" || candidateShape !== null || degradeShape === null) {
        throw new Error("degrade requires degrade and no sdp or candidate");
      }
      return { version: 1, kind, session, tab, epoch, generation, degrade: validateDegradeValues(degradeShape) };
    }
    default:
      throw new Error(`unknown signaling kind "${kind}"`);
  }
}

/** Parses and validates one signaling JSON payload (string or UTF-8 bytes). */
export function parseRTCSignal(raw: string | Uint8Array): RTCSignal {
  let text: string;
  if (typeof raw === "string") {
    text = raw;
  } else if (raw instanceof Uint8Array) {
    try {
      text = new TextDecoder("utf-8", { fatal: true }).decode(raw);
    } catch {
      invalidSignal();
    }
  } else {
    invalidSignal();
  }
  if (text.trim() === "") throw new Error("empty signaling payload");
  let decoded: unknown;
  try {
    decoded = JSON.parse(text);
  } catch {
    invalidSignal();
  }
  return validateRTCSignal(decoded);
}

// -- transport negotiation and fallback state machine --

export interface RTCTransportDecision {
  transport: RTCTransport;
  fallback: RTCFallbackReason | "";
  routed: boolean;
}

/** Chooses the preview transport for one hub/node pair: an old hub keeps CDP, a node without the capability is
 *  never called and stays on CDP without an error, and only both together negotiate WebRTC. */
export function negotiateRTCTransport(hubSupportsRTC: boolean, nodeCapabilities: readonly string[]): RTCTransportDecision {
  if (!hubSupportsRTC) return { transport: "cdp", fallback: "hub_legacy", routed: false };
  if (!nodeCapabilities.includes(PREVIEW_WEBRTC_CAPABILITY)) {
    return { transport: "cdp", fallback: "capability_absent", routed: false };
  }
  return { transport: "webrtc", fallback: "", routed: true };
}

export interface RTCRouteEnv {
  hubSupportsRTC: boolean;
  nodeCapabilities: readonly string[];
  signalRoute: "present" | "absent";
}

export interface RTCRouteOutcome {
  negotiatedTransport: RTCTransport;
  fallback: RTCFallbackReason | "";
  routed: boolean;
  httpStatus: number;
  nodeCalls: number;
}

/** One stateless signaling route evaluation, mirroring the hub handler and rolling-upgrade fixtures. */
export function negotiateRTCRoute(env: RTCRouteEnv, signal: unknown): RTCRouteOutcome {
  validateRTCSignal(signal);
  if (env.signalRoute === "absent") {
    return { negotiatedTransport: "cdp", fallback: "hub_legacy", routed: false, httpStatus: 404, nodeCalls: 0 };
  }
  const decision = negotiateRTCTransport(env.hubSupportsRTC, env.nodeCapabilities);
  return {
    negotiatedTransport: decision.transport,
    fallback: decision.fallback,
    routed: decision.routed,
    httpStatus: 200,
    nodeCalls: decision.routed ? 1 : 0,
  };
}

export interface RTCStep {
  from: RTCState;
  to: RTCState;
  accepted: boolean;
  changed: boolean;
  reason: string;
  epoch: number;
  generation: number;
}

export interface RTCSnapshot {
  state: RTCState;
  reason: string;
  epoch: number;
  generation: number;
}

export interface RTCMachineOptions {
  capable?: boolean;
  timeoutMs?: number;
}

function pairsFresher(epoch: number, generation: number, lastEpoch: number, lastGeneration: number): boolean {
  if (epoch === 0 || generation === 0) return false;
  return epoch > lastEpoch || (epoch === lastEpoch && generation > lastGeneration);
}

/** Pure WebRTC transport/fallback state machine mirroring the hub reference model and fsm-cases.json:
 *  idle/connecting -> webrtc -> degraded_cdp/closed, bounded 4 s connect timeout, monotonic degradation,
 *  stale (epoch, generation) rejection and idempotent close. Time is injected in milliseconds; it owns no timers. */
export class RTCMachine {
  private state: RTCState;
  private reason = "";
  private epoch = 0;
  private generation = 0;
  private readonly timeoutMs: number;
  private deadlineMs: number | null = null;
  private nowMs = 0;
  private hasTime = false;

  constructor(options: RTCMachineOptions = {}) {
    this.timeoutMs = options.timeoutMs !== undefined && options.timeoutMs > 0 ? options.timeoutMs : RTC_CONNECT_TIMEOUT_MS;
    if (options.capable === false) {
      this.state = "degraded_cdp";
      this.reason = "capability_absent";
    } else {
      this.state = "idle";
    }
  }

  stateOf(): RTCState {
    return this.state;
  }

  reasonOf(): string {
    return this.reason;
  }

  snapshot(): RTCSnapshot {
    return { state: this.state, reason: this.reason, epoch: this.epoch, generation: this.generation };
  }

  deadline(): number | null {
    return this.state === "connecting" ? this.deadlineMs : null;
  }

  offer(atMs: number, epoch: number, generation: number): RTCStep {
    return this.signal(atMs, epoch, generation, "offer", "");
  }

  answer(atMs: number, epoch: number, generation: number): RTCStep {
    return this.signal(atMs, epoch, generation, "answer", "");
  }

  candidate(atMs: number, epoch: number, generation: number): RTCStep {
    return this.signal(atMs, epoch, generation, "candidate", "");
  }

  connected(atMs: number, epoch: number, generation: number): RTCStep {
    return this.signal(atMs, epoch, generation, "connected", "");
  }

  degrade(atMs: number, epoch: number, generation: number, reason: string): RTCStep {
    return this.signal(atMs, epoch, generation, "degrade", reason);
  }

  /** Records a peer connection becoming established without consuming a signaling counter. */
  connectedNow(atMs: number): RTCStep {
    const from = this.state;
    this.advance(atMs);
    if (this.state === "idle" || this.state === "connecting") {
      this.state = "webrtc";
      this.reason = "";
      this.deadlineMs = null;
    }
    return this.step(from, true);
  }

  /** Records an internal transport failure without consuming a signaling counter; degraded_cdp is one-way and
   *  keeps the first reason. */
  fail(atMs: number, reason: string): RTCStep {
    const from = this.state;
    this.advance(atMs);
    if (this.state !== "closed" && this.state !== "degraded_cdp") {
      this.state = "degraded_cdp";
      this.reason = isRTCDegradeReason(reason) ? reason : "error";
      this.deadlineMs = null;
    }
    return this.step(from, true);
  }

  tick(atMs: number): RTCStep {
    const from = this.state;
    this.advance(atMs);
    return this.step(from, true);
  }

  close(): RTCStep {
    const from = this.state;
    if (this.state !== "closed") {
      this.state = "closed";
      this.reason = "closed";
      this.deadlineMs = null;
    }
    return this.step(from, true);
  }

  private signal(atMs: number, epoch: number, generation: number, kind: RTCSignalKind | "connected", reason: string): RTCStep {
    const from = this.state;
    this.advance(atMs);
    let accepted = false;
    if (this.state !== "closed" && pairsFresher(epoch, generation, this.epoch, this.generation)) {
      accepted = true;
      this.epoch = epoch;
      this.generation = generation;
      switch (kind) {
        case "offer":
        case "answer":
          if (this.state === "idle") {
            this.state = "connecting";
            this.reason = "";
            this.deadlineMs = this.hasTime ? this.nowMs + this.timeoutMs : null;
          }
          break;
        case "candidate":
          break;
        case "connected":
          if (this.state === "idle" || this.state === "connecting") {
            this.state = "webrtc";
            this.reason = "";
            this.deadlineMs = null;
          }
          break;
        case "degrade":
          if (this.state !== "degraded_cdp") {
            this.state = "degraded_cdp";
            this.reason = isRTCDegradeReason(reason) ? reason : "error";
            this.deadlineMs = null;
          }
          break;
      }
    }
    return this.step(from, accepted);
  }

  private advance(atMs: number): void {
    if (!this.hasTime) {
      this.nowMs = atMs;
      this.hasTime = true;
    } else if (atMs > this.nowMs) {
      this.nowMs = atMs;
    }
    if (this.state === "connecting" && this.deadlineMs !== null && this.nowMs >= this.deadlineMs) {
      this.state = "degraded_cdp";
      this.reason = "ice_timeout";
      this.deadlineMs = null;
    }
  }

  private step(from: RTCState, accepted: boolean): RTCStep {
    return {
      from,
      to: this.state,
      accepted,
      changed: from !== this.state,
      reason: this.reason,
      epoch: this.epoch,
      generation: this.generation,
    };
  }
}

// -- DataChannel input/control events --

export const RTC_FRAME_TAGS: Readonly<Record<string, number>> = {
  mouse: 1,
  wheel: 2,
  key: 3,
  text: 4,
  cmd: 5,
  nav: 6,
  reload: 7,
  back: 8,
  forward: 9,
  select_choose: 10,
  select_close: 11,
  dialog: 12,
  resize: 13,
  degrade: 14,
  heartbeat: 15,
};

const RTC_TAG_KINDS: Readonly<Record<number, string>> = Object.fromEntries(
  Object.entries(RTC_FRAME_TAGS).map(([kind, tag]) => [tag, kind]),
);

export const RTC_EVENT_KINDS: readonly string[] = Object.keys(RTC_FRAME_TAGS);
export const RTC_BINARY_FRAME_VERSION = 1;
export const RTC_BINARY_FRAME_HEADER = 6;

export type PreviewInputEvent = { t: string } & Record<string, unknown>;

const EVENT_STRING_FIELDS = ["t", "type", "button", "key", "code", "text", "url", "name", "reason", "detail"] as const;
const EVENT_INT_FIELDS = ["buttons", "clicks", "mods", "key_code", "location", "w", "h", "index"] as const;
const EVENT_UINT32_FIELDS = ["seq", "id"] as const;
const EVENT_FLOAT_FIELDS = ["x", "y", "dx", "dy", "dpr"] as const;
const EVENT_BOOL_FIELDS = ["repeat", "mobile", "full", "on", "accept", "select", "png"] as const;

const EDIT_CMD_ALLOWLIST = ["selectAll", "undo", "redo", "delete", "copy", "cut"] as const;
const MOUSE_TYPES = ["down", "up", "move"] as const;
const MOUSE_BUTTON_ALLOWLIST = ["", "none", "left", "middle", "right", "back", "forward"] as const;
const RTC_MAX_EVENT_TEXT_BYTES = 16 << 10;
const RTC_MAX_EVENT_URL_BYTES = 4096;
const RTC_MAX_EVENT_KEY_BYTES = 64;
const RTC_MAX_EVENT_DETAIL_BYTES = 512;
const RTC_MAX_SELECT_INDEX = 1_000_000;
const RTC_MAX_RESIZE_SIDE = 16384;
const RTC_MAX_RESIZE_DPR = 8;
const RTC_MAX_MODS = 15;
const RTC_MAX_BUTTONS = 31;
const RTC_MAX_CLICKS = 10;

function decodeEventObject(value: unknown): PreviewInputEvent {
  if (!isRecord(value)) throw new Error("invalid data channel JSON");
  for (const key of EVENT_STRING_FIELDS) {
    const raw = value[key];
    if (raw !== undefined && raw !== null && typeof raw !== "string") throw new Error("invalid data channel JSON");
  }
  for (const key of EVENT_INT_FIELDS) {
    const raw = value[key];
    if (raw !== undefined && raw !== null && (typeof raw !== "number" || !Number.isSafeInteger(raw))) {
      throw new Error("invalid data channel JSON");
    }
  }
  for (const key of EVENT_UINT32_FIELDS) {
    const raw = value[key];
    if (raw !== undefined && raw !== null && (typeof raw !== "number" || !Number.isSafeInteger(raw) || raw < 0 || raw > 0xffffffff)) {
      throw new Error("invalid data channel JSON");
    }
  }
  for (const key of EVENT_FLOAT_FIELDS) {
    const raw = value[key];
    if (raw !== undefined && raw !== null && (typeof raw !== "number" || !Number.isFinite(raw))) {
      throw new Error("invalid data channel JSON");
    }
  }
  for (const key of EVENT_BOOL_FIELDS) {
    const raw = value[key];
    if (raw !== undefined && raw !== null && typeof raw !== "boolean") throw new Error("invalid data channel JSON");
  }
  if (typeof value.t !== "string") throw new Error("unknown data channel event \"\"");
  return value as PreviewInputEvent;
}

function eventString(ev: Record<string, unknown>, key: string): string {
  const raw = ev[key];
  return typeof raw === "string" ? raw : "";
}

function eventNumber(ev: Record<string, unknown>, key: string): number {
  const raw = ev[key];
  return typeof raw === "number" ? raw : 0;
}

function eventHas(ev: Record<string, unknown>, key: string): boolean {
  return ev[key] !== undefined && ev[key] !== null;
}

function validateBoundedText(what: string, value: string, maxBytes: number, allowEmpty: boolean): void {
  if (!allowEmpty && value === "") throw new Error(`${what} is empty`);
  if (utf8ByteLength(value) > maxBytes) throw new Error(`${what} is too large`);
  if (!isWellFormedText(value)) throw new Error(`${what} is not valid UTF-8`);
}

/** Fail-closed validation of one decoded DataChannel event (all 15 event kinds). */
export function validatePreviewInputEvent(value: unknown): PreviewInputEvent {
  const ev = decodeEventObject(value);
  const kind = eventString(ev, "t");
  switch (kind) {
    case "mouse": {
      const type = eventString(ev, "type");
      if (!(MOUSE_TYPES as readonly string[]).includes(type)) throw new Error(`mouse type "${type}" is not down, up or move`);
      const x = eventNumber(ev, "x");
      const y = eventNumber(ev, "y");
      if (!Number.isFinite(x) || !Number.isFinite(y)) throw new Error("mouse coordinates must be finite");
      const button = eventString(ev, "button");
      if (!(MOUSE_BUTTON_ALLOWLIST as readonly string[]).includes(button)) throw new Error(`mouse button "${button}" is not supported`);
      const buttons = eventNumber(ev, "buttons");
      if (buttons < 0 || buttons > RTC_MAX_BUTTONS) throw new Error("mouse buttons is out of range");
      const clicks = eventNumber(ev, "clicks");
      if (clicks < 0 || clicks > RTC_MAX_CLICKS) throw new Error("mouse clicks is out of range");
      const mods = eventNumber(ev, "mods");
      if (mods < 0 || mods > RTC_MAX_MODS) throw new Error("mouse mods is out of range");
      break;
    }
    case "wheel": {
      const x = eventNumber(ev, "x");
      const y = eventNumber(ev, "y");
      const dx = eventNumber(ev, "dx");
      const dy = eventNumber(ev, "dy");
      if (!Number.isFinite(x) || !Number.isFinite(y) || !Number.isFinite(dx) || !Number.isFinite(dy)) {
        throw new Error("wheel coordinates and deltas must be finite");
      }
      if (Math.abs(dx) > 1e6 || Math.abs(dy) > 1e6) throw new Error("wheel delta is out of range");
      const mods = eventNumber(ev, "mods");
      if (mods < 0 || mods > RTC_MAX_MODS) throw new Error("wheel mods is out of range");
      break;
    }
    case "key": {
      const type = eventString(ev, "type");
      if (type !== "down" && type !== "up") throw new Error(`key type "${type}" is not down or up`);
      const key = eventString(ev, "key");
      const code = eventString(ev, "code");
      if (utf8ByteLength(key) > RTC_MAX_EVENT_KEY_BYTES || utf8ByteLength(code) > RTC_MAX_EVENT_KEY_BYTES) {
        throw new Error("key or code is too large");
      }
      if (!isWellFormedText(key) || !isWellFormedText(code)) throw new Error("key or code is not valid UTF-8");
      const keyCode = eventNumber(ev, "key_code");
      if (key === "" && code === "" && keyCode === 0) throw new Error("key event needs key, code or key_code");
      if (keyCode < 0 || keyCode > 0xffff) throw new Error("key_code is out of range");
      const location = eventNumber(ev, "location");
      if (location < 0 || location > 7) throw new Error("key location is out of range");
      const mods = eventNumber(ev, "mods");
      if (mods < 0 || mods > RTC_MAX_MODS) throw new Error("key mods is out of range");
      validateBoundedText("key text", eventString(ev, "text"), RTC_MAX_EVENT_TEXT_BYTES, true);
      break;
    }
    case "text": {
      const text = eventString(ev, "text");
      if (text === "") throw new Error("text event needs text");
      validateBoundedText("text", text, RTC_MAX_EVENT_TEXT_BYTES, false);
      break;
    }
    case "cmd": {
      const name = eventString(ev, "name");
      if (!(EDIT_CMD_ALLOWLIST as readonly string[]).includes(name)) throw new Error(`unknown edit command "${name}"`);
      break;
    }
    case "nav": {
      const url = eventString(ev, "url");
      if (url === "") throw new Error("nav needs url");
      if (utf8ByteLength(url) > RTC_MAX_EVENT_URL_BYTES) throw new Error("nav url is too large");
      if (!isWellFormedText(url) || !isPrintableRTCString(url)) throw new Error("nav url contains a control character");
      break;
    }
    case "reload":
    case "back":
    case "forward":
      break;
    case "select_choose": {
      const id = eventNumber(ev, "id");
      if (id === 0) throw new Error("select_choose needs id");
      if (!eventHas(ev, "index")) throw new Error("select_choose needs index");
      const index = eventNumber(ev, "index");
      if (index < 0 || index > RTC_MAX_SELECT_INDEX) throw new Error("select_choose index is out of range");
      break;
    }
    case "select_close": {
      const id = eventNumber(ev, "id");
      if (id === 0) throw new Error("select_close needs id");
      break;
    }
    case "dialog":
      validateBoundedText("dialog text", eventString(ev, "text"), RTC_MAX_EVENT_TEXT_BYTES, true);
      break;
    case "resize": {
      const w = eventNumber(ev, "w");
      const h = eventNumber(ev, "h");
      if (w <= 0 || w > RTC_MAX_RESIZE_SIDE || h <= 0 || h > RTC_MAX_RESIZE_SIDE) {
        throw new Error("resize dimensions are out of range");
      }
      const dpr = eventNumber(ev, "dpr");
      if (!Number.isFinite(dpr) || dpr < 0 || dpr > RTC_MAX_RESIZE_DPR) throw new Error("resize dpr is out of range");
      break;
    }
    case "degrade": {
      const reason = eventString(ev, "reason");
      if (!isRTCDegradeReason(reason)) throw new Error(`unknown fallback reason "${reason}"`);
      const detail = eventString(ev, "detail");
      if (utf8ByteLength(detail) > RTC_MAX_EVENT_DETAIL_BYTES) throw new Error("degrade detail is too large");
      if (!isWellFormedText(detail)) throw new Error("degrade detail is not valid UTF-8");
      break;
    }
    case "heartbeat":
      break;
    default:
      throw new Error(`unknown data channel event "${kind}"`);
  }
  return ev;
}

function decodeEventJSONBytes(data: Uint8Array): PreviewInputEvent {
  let text: string;
  try {
    text = new TextDecoder("utf-8", { fatal: true }).decode(data);
  } catch {
    throw new Error("data channel message is not valid UTF-8");
  }
  if (text.trim() === "") throw new Error("empty data channel message");
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    throw new Error("invalid data channel JSON");
  }
  return validatePreviewInputEvent(parsed);
}

function toBytes(data: Uint8Array | ArrayBuffer): Uint8Array {
  if (data instanceof Uint8Array) return data;
  if (data instanceof ArrayBuffer) return new Uint8Array(data);
  throw new Error("invalid data channel JSON");
}

/** Validates and decodes one DataChannel message on channel "input" or "control" (JSON text or the versioned
 *  binary frame: version=1, one-byte kind tag, big-endian uint32 payload length, JSON payload). */
export function decodeRTCDataChannelMessage(
  channel: string,
  isText: boolean,
  data: Uint8Array | ArrayBuffer | string,
): PreviewInputEvent {
  if (channel !== DATACHANNEL_INPUT && channel !== DATACHANNEL_CONTROL) {
    throw new Error(`unsupported data channel "${channel}"`);
  }
  if (isText) {
    let text: string;
    if (typeof data === "string") {
      if (!isWellFormedText(data)) throw new Error("data channel message is not valid UTF-8");
      text = data;
    } else {
      const bytes = toBytes(data);
      if (bytes.length === 0) throw new Error("empty data channel message");
      if (bytes.length > DATACHANNEL_MAX_MESSAGE_BYTES) throw new Error(`data channel message is too large: ${bytes.length} bytes`);
      try {
        text = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
      } catch {
        throw new Error("data channel message is not valid UTF-8");
      }
    }
    const bytesLength = utf8ByteLength(text);
    if (bytesLength === 0) throw new Error("empty data channel message");
    if (bytesLength > DATACHANNEL_MAX_MESSAGE_BYTES) throw new Error(`data channel message is too large: ${bytesLength} bytes`);
    if (text.trim() === "") throw new Error("empty data channel message");
    let parsed: unknown;
    try {
      parsed = JSON.parse(text);
    } catch {
      throw new Error("invalid data channel JSON");
    }
    return validatePreviewInputEvent(parsed);
  }
  if (typeof data === "string") throw new Error("truncated data channel frame");
  const bytes = toBytes(data);
  if (bytes.length === 0) throw new Error("empty data channel message");
  if (bytes.length > DATACHANNEL_MAX_MESSAGE_BYTES) throw new Error(`data channel message is too large: ${bytes.length} bytes`);
  if (bytes.length < RTC_BINARY_FRAME_HEADER) throw new Error("truncated data channel frame");
  if (bytes[0] !== RTC_BINARY_FRAME_VERSION) throw new Error(`unsupported data channel frame version ${bytes[0]}`);
  const kind = RTC_TAG_KINDS[bytes[1]];
  if (!kind) throw new Error(`unknown data channel frame tag ${bytes[1]}`);
  const view = new DataView(bytes.buffer, bytes.byteOffset + 2, 4);
  const payloadLength = view.getUint32(0, false);
  if (payloadLength === 0) throw new Error("empty data channel message");
  if (payloadLength !== bytes.length - RTC_BINARY_FRAME_HEADER) throw new Error("invalid data channel frame length");
  if (bytes.length - RTC_BINARY_FRAME_HEADER > DATACHANNEL_MAX_MESSAGE_BYTES - RTC_BINARY_FRAME_HEADER) {
    throw new Error(`data channel message is too large: ${bytes.length} bytes`);
  }
  const ev = decodeEventJSONBytes(bytes.subarray(RTC_BINARY_FRAME_HEADER));
  if (ev.t !== kind) throw new Error("data channel frame tag does not match event");
  return ev;
}

/** Validates one event and builds its versioned binary frame; enforces the 64 KiB message bound. */
export function encodeRTCDataChannelEvent(value: unknown): Uint8Array {
  const ev = validatePreviewInputEvent(value);
  const tag = RTC_FRAME_TAGS[ev.t];
  if (!tag) throw new Error(`unknown data channel event "${ev.t}"`);
  let payload: Uint8Array;
  try {
    payload = utf8Encoder().encode(JSON.stringify(ev));
  } catch {
    throw new Error("could not encode data channel event");
  }
  if (RTC_BINARY_FRAME_HEADER + payload.length > DATACHANNEL_MAX_MESSAGE_BYTES) {
    throw new Error(`data channel message is too large: ${RTC_BINARY_FRAME_HEADER + payload.length} bytes`);
  }
  const out = new Uint8Array(RTC_BINARY_FRAME_HEADER + payload.length);
  out[0] = RTC_BINARY_FRAME_VERSION;
  out[1] = tag;
  new DataView(out.buffer).setUint32(2, payload.length, false);
  out.set(payload, RTC_BINARY_FRAME_HEADER);
  return out;
}

/** Which ordered DataChannel carries an event kind, or null for stream-only preview messages (features, pick,
 *  shot, ack and the like) that always stay on the CDP WebSocket. */
export function datachannelForEvent(kind: string): "input" | "control" | null {
  switch (kind) {
    case "mouse":
    case "wheel":
    case "key":
    case "text":
      return DATACHANNEL_INPUT;
    case "cmd":
    case "nav":
    case "reload":
    case "back":
    case "forward":
    case "select_choose":
    case "select_close":
    case "dialog":
    case "resize":
    case "degrade":
    case "heartbeat":
      return DATACHANNEL_CONTROL;
    default:
      return null;
  }
}

/** The signaling route path relative to the API prefix. */
export function rtcSignalPath(mid: string): string {
  return `/machines/${encodeURIComponent(mid)}/preview/rtc/signal`;
}

/** Whether a machine explicitly advertises the preview WebRTC capability (`preview_webrtc === true`). An
 *  undeclared or false machine stays on CDP: no peer connection is created and no signal is sent. */
export function nodePreviewWebRTCAdvertised(machine: unknown): boolean {
  return isRecord(machine) && machine.preview_webrtc === true;
}

function isRTCState(value: unknown): value is RTCState {
  return value === "idle" || value === "connecting" || value === "webrtc" || value === "degraded_cdp" || value === "closed";
}

function isNotFoundError(error: unknown): boolean {
  return isRecord(error) && (error.status === 404 || error.statusCode === 404);
}

function remoteCandidateInit(raw: unknown): RTCIceCandidateInit | null {
  if (!isRecord(raw)) return null;
  const candidate = typeof raw.candidate === "string" ? raw.candidate : "";
  if (!candidate) return null;
  const init: RTCIceCandidateInit = { candidate };
  if (typeof raw.sdp_mid === "string" && raw.sdp_mid) init.sdpMid = raw.sdp_mid;
  const idx = raw.sdp_mline_index;
  if (typeof idx === "number" && Number.isInteger(idx) && idx >= 0 && idx <= 255) init.sdpMLineIndex = idx;
  if (typeof raw.username_fragment === "string" && raw.username_fragment) init.usernameFragment = raw.username_fragment;
  return init;
}

type RTCTimerHandle = ReturnType<typeof globalThis.setTimeout>;
type RTCSetTimer = (handler: () => void, timeout: number) => RTCTimerHandle;
type RTCClearTimer = (handle: RTCTimerHandle) => void;

interface SignalTask {
  signal: RTCSignal;
  resolve: (reply: unknown) => void;
  reject: (error: unknown) => void;
}

export interface PreviewRTCClientOptions {
  session: string;
  tab?: string;
  /** False when the node advertises no preview_webrtc_v1 or the browser cannot use WebRTC; stays on CDP. */
  capable?: boolean;
  sendSignal: (signal: RTCSignal, abortSignal: AbortSignal) => Promise<unknown>;
  onState?: (state: RTCState, reason: string, fallback: RTCFallbackReason | "") => void;
  onTrack?: (stream: MediaStream | null) => void;
  createPeerConnection?: (config: RTCConfiguration) => RTCPeerConnection;
  createMediaStream?: (track: MediaStreamTrack) => MediaStream;
  now?: () => number;
  setTimer?: RTCSetTimer;
  clearTimer?: RTCClearTimer;
  timeoutMs?: number;
}

/** One WebRTC transport attempt for a preview stream: negotiates an offer over the signaling route, enforces the
 *  bounded connect timeout, carries input/control over ordered DataChannels when open, and falls back one-way to
 *  the existing CDP stream without errors. close() releases the peer connection, channels, tracks, listeners and
 *  timers so unmount, tab switch and reconnect leave nothing behind. */
export class PreviewRTCClient {
  readonly machine: RTCMachine;
  private readonly session: string;
  private readonly tab: string;
  private readonly sendSignal: (signal: RTCSignal, abortSignal: AbortSignal) => Promise<unknown>;
  private readonly onState?: (state: RTCState, reason: string, fallback: RTCFallbackReason | "") => void;
  private readonly onTrack?: (stream: MediaStream | null) => void;
  private readonly createPC?: (config: RTCConfiguration) => RTCPeerConnection;
  private readonly createStream?: (track: MediaStreamTrack) => MediaStream;
  private readonly now: () => number;
  private readonly setTimer: RTCSetTimer;
  private readonly clearTimer: RTCClearTimer;
  private readonly timeoutMs: number;
  private started = false;
  private closed = false;
  private fallback: RTCFallbackReason | "";
  private signalSuppressed = false;
  private epoch = 1;
  private generation = 0;
  private signalQueue: SignalTask[] = [];
  private signalPumping = false;
  private signalAbort: AbortController | null = null;
  private pendingCandidates: RTCCandidate[] = [];
  private offerAccepted = false;
  private pc: RTCPeerConnection | null = null;
  private inputChannel: RTCDataChannel | null = null;
  private controlChannel: RTCDataChannel | null = null;
  private timeout: RTCTimerHandle | null = null;
  private stream: MediaStream | null = null;
  private track: MediaStreamTrack | null = null;
  private readonly capable: boolean;

  constructor(options: PreviewRTCClientOptions) {
    this.session = options.session;
    this.tab = options.tab || "tab-1";
    this.sendSignal = options.sendSignal;
    this.onState = options.onState;
    this.onTrack = options.onTrack;
    this.createPC = options.createPeerConnection;
    this.createStream = options.createMediaStream;
    this.now = options.now ?? (() => Date.now());
    this.setTimer = options.setTimer ?? ((handler: () => void, timeout: number) => globalThis.setTimeout(handler, timeout));
    this.clearTimer = options.clearTimer ?? ((handle: RTCTimerHandle) => globalThis.clearTimeout(handle));
    this.timeoutMs = options.timeoutMs !== undefined && options.timeoutMs > 0 ? options.timeoutMs : RTC_CONNECT_TIMEOUT_MS;
    this.capable = options.capable !== false;
    this.machine = new RTCMachine({ capable: this.capable, timeoutMs: this.timeoutMs });
    this.fallback = this.capable ? "" : "capability_absent";
  }

  state(): RTCState {
    return this.machine.stateOf();
  }

  fallbackReason(): RTCFallbackReason | "" {
    return this.fallback;
  }

  dataChannelsOpen(): { input: boolean; control: boolean } {
    return {
      input: this.inputChannel?.readyState === "open",
      control: this.controlChannel?.readyState === "open",
    };
  }

  start(): void {
    if (this.closed || this.started) return;
    this.started = true;
    if (!this.capable) {
      this.emit();
      return;
    }
    if (!this.createPC && typeof RTCPeerConnection === "undefined") {
      this.enterFallback("unsupported", false);
      return;
    }
    const create = this.createPC ?? ((config: RTCConfiguration) => new RTCPeerConnection(config));
    let pc: RTCPeerConnection;
    try {
      pc = create({ iceServers: [] });
    } catch {
      this.enterFallback("error", true);
      return;
    }
    this.pc = pc;
    try {
      this.inputChannel = pc.createDataChannel(DATACHANNEL_INPUT, { ordered: true });
      this.controlChannel = pc.createDataChannel(DATACHANNEL_CONTROL, { ordered: true });
      this.bindChannel(this.inputChannel);
      this.bindChannel(this.controlChannel);
      if (typeof pc.addTransceiver === "function") pc.addTransceiver("video", { direction: "recvonly" });
    } catch {
      this.enterFallback("error", true);
      return;
    }
    pc.onicecandidate = (ev) => {
      if (this.closed || this.pc !== pc) return;
      const candidate = ev.candidate;
      if (!candidate || !candidate.candidate) return;
      this.sendLocalCandidate(candidate);
    };
    pc.ontrack = (ev) => {
      if (this.closed || this.pc !== pc) return;
      this.acceptTrack(ev);
    };
    pc.onconnectionstatechange = () => {
      if (this.closed || this.pc !== pc) return;
      this.onConnectionState(pc.connectionState);
    };
    void this.runOffer(pc);
  }

  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.machine.close();
    this.releasePeer();
  }

  /** Routes one preview message through the DataChannel when the matching channel is open. Returns false when
   *  the caller must keep using the CDP WebSocket (not open, degraded, unsupported kind or invalid/oversized). */
  sendEvent(message: Record<string, unknown>): boolean {
    if (this.closed) return false;
    const state = this.machine.stateOf();
    if (state === "degraded_cdp" || state === "closed" || state === "idle") return false;
    let ev: Record<string, unknown> = message;
    const kind = typeof message.t === "string" ? message.t : "";
    if (kind === "size") {
      ev = { t: "resize", w: message.w, h: message.h, dpr: message.dpr, mobile: Boolean(message.mobile) };
    }
    const channelName = datachannelForEvent(typeof ev.t === "string" ? ev.t : "");
    if (!channelName) return false;
    const channel = channelName === DATACHANNEL_INPUT ? this.inputChannel : this.controlChannel;
    if (!channel || channel.readyState !== "open") return false;
    let frame: Uint8Array;
    try {
      frame = encodeRTCDataChannelEvent(ev);
    } catch {
      return false;
    }
    try {
      channel.send(frame.buffer as ArrayBuffer);
      return true;
    } catch {
      return false;
    }
  }

  private nextPair(): { epoch: number; generation: number } {
    this.generation += 1;
    return { epoch: this.epoch, generation: this.generation };
  }

  /** One serial signaling pipeline: every POST (offer, trickled candidates, degrade) waits for the previous
   *  request to settle, so monotonic generations never overtake each other in the network. A task whose epoch is
   *  no longer current is rejected instead of sent. */
  private enqueueSignal(signal: RTCSignal): Promise<unknown> {
    return new Promise((resolve, reject) => {
      this.signalQueue.push({ signal, resolve, reject });
      this.pumpSignals();
    });
  }

  private pumpSignals(): void {
    if (this.signalPumping || this.closed) return;
    this.signalPumping = true;
    void (async () => {
      try {
        while (!this.closed && this.signalQueue.length > 0) {
          const task = this.signalQueue.shift()!;
          if (task.signal.epoch !== this.epoch) {
            task.reject(new Error("stale signaling epoch"));
            continue;
          }
          const abort = new AbortController();
          this.signalAbort = abort;
          try {
            task.resolve(await this.sendSignal(task.signal, abort.signal));
          } catch (error) {
            task.reject(error);
          } finally {
            if (this.signalAbort === abort) this.signalAbort = null;
          }
        }
      } finally {
        this.signalPumping = false;
        if (!this.closed && this.signalQueue.length > 0) this.pumpSignals();
      }
    })();
  }

  /** Drops every unsent candidate and queued signal on teardown, degradation or reconnect, and aborts the one
   *  request currently on the wire so a hung POST cannot hold the queue (and a queued degrade) behind it. */
  private clearSignalQueue(): void {
    this.offerAccepted = false;
    this.pendingCandidates = [];
    const queued = this.signalQueue;
    this.signalQueue = [];
    for (const task of queued) task.reject(new Error("rtc signaling cancelled"));
    const abort = this.signalAbort;
    this.signalAbort = null;
    abort?.abort();
  }

  /** Posts the locally gathered candidates that waited for the offer to be accepted, in arrival order. */
  private flushPendingCandidates(): void {
    const candidates = this.pendingCandidates;
    this.pendingCandidates = [];
    for (const wire of candidates) {
      const pair = this.nextPair();
      let signal: RTCSignal;
      try {
        signal = validateRTCSignal({
          version: 1, kind: "candidate", session: this.session, tab: this.tab,
          epoch: pair.epoch, generation: pair.generation, candidate: wire,
        });
      } catch {
        continue;
      }
      void this.enqueueSignal(signal).catch(() => undefined);
    }
  }

  private async runOffer(pc: RTCPeerConnection): Promise<void> {
    try {
      const pair = this.nextPair();
      const at = this.now();
      this.machine.offer(at, pair.epoch, pair.generation);
      this.emit();
      this.armTimeout();
      const offer = await pc.createOffer();
      if (this.closed || this.pc !== pc) return;
      await pc.setLocalDescription(offer);
      if (this.closed || this.pc !== pc) return;
      const sdp = (pc.localDescription && pc.localDescription.sdp) || offer.sdp || "";
      let signal: RTCSignal;
      try {
        signal = validateRTCSignal({
          version: 1, kind: "offer", session: this.session, tab: this.tab,
          epoch: pair.epoch, generation: pair.generation, sdp,
        });
      } catch {
        this.enterFallback("error", true);
        return;
      }
      let raw: unknown;
      try {
        raw = await this.enqueueSignal(signal);
      } catch (error) {
        if (this.closed || this.pc !== pc) return;
        if (isNotFoundError(error)) {
          this.enterFallback("hub_legacy", false);
          return;
        }
        this.enterFallback("error", true);
        return;
      }
      if (this.closed || this.pc !== pc) return;
      const reply = isRecord(raw) ? raw : {};
      if (reply.routed !== true) {
        const fallback = isRTCFallbackReason(reply.fallback) ? reply.fallback : "capability_absent";
        this.enterFallback(fallback, false);
        return;
      }
      if (reply.accepted === false) {
        this.enterFallback("error", false);
        return;
      }
      const answer = typeof reply.answer_sdp === "string" ? reply.answer_sdp : "";
      if (!answer.trim()) {
        this.enterFallback("error", true);
        return;
      }
      try {
        await pc.setRemoteDescription({ type: "answer", sdp: answer });
      } catch {
        if (!this.closed && this.pc === pc) this.enterFallback("error", true);
        return;
      }
      if (this.closed || this.pc !== pc) return;
      this.offerAccepted = true;
      this.flushPendingCandidates();
      const candidates = Array.isArray(reply.candidates) ? reply.candidates : [];
      for (const rawCandidate of candidates) {
        if (this.closed || this.pc !== pc) return;
        const init = remoteCandidateInit(rawCandidate);
        if (!init) continue;
        try {
          await pc.addIceCandidate(init);
        } catch {
          // A malformed or already-settled remote candidate does not abort the transport.
        }
      }
    } catch {
      if (!this.closed && this.pc === pc) this.enterFallback("error", true);
    }
  }

  private armTimeout(): void {
    this.clearTimeoutNow();
    const deadline = this.machine.deadline();
    const delay = deadline === null ? this.timeoutMs : Math.max(0, deadline - this.now());
    this.timeout = this.setTimer(() => {
      this.timeout = null;
      if (this.closed) return;
      if (this.machine.stateOf() !== "connecting") return;
      const at = this.now();
      const step = this.machine.fail(at, "ice_timeout");
      if (!step.changed) return;
      this.fallback = "ice_timeout";
      this.releasePeer();
      this.sendDegrade("ice_timeout", "no candidate pair within timeout");
      this.emit();
    }, delay);
  }

  private clearTimeoutNow(): void {
    if (this.timeout !== null) {
      this.clearTimer(this.timeout);
      this.timeout = null;
    }
  }

  private onConnectionState(state: RTCPeerConnectionState): void {
    if (state === "connected") {
      if (this.machine.stateOf() === "connecting" || this.machine.stateOf() === "idle") {
        const step = this.machine.connectedNow(this.now());
        if (step.changed) this.clearTimeoutNow();
        this.emit();
      }
      return;
    }
    if (state === "failed" || state === "closed") {
      const current = this.machine.stateOf();
      if (current === "connecting" || current === "webrtc") this.enterFallback("error", true);
    }
  }

  private acceptTrack(ev: RTCTrackEvent): void {
    const track = ev.track;
    if (!track || track.kind !== "video") return;
    if (this.track === track && this.stream) return;
    this.detachTrack();
    let stream: MediaStream | null = null;
    if (ev.streams && ev.streams.length > 0) {
      stream = ev.streams[0];
    } else {
      try {
        stream = this.createStream ? this.createStream(track) : new MediaStream([track]);
      } catch {
        stream = null;
      }
    }
    if (!stream) return;
    this.track = track;
    this.stream = stream;
    try {
      track.onended = () => {
        if (this.closed || this.track !== track) return;
        this.clearTrack();
        this.emit();
      };
    } catch {
      // A frozen track object without an assignable handler still plays.
    }
    this.onTrack?.(stream);
  }

  private detachTrack(): void {
    if (this.track) {
      try {
        this.track.onended = null;
      } catch {
        // ignore
      }
    }
  }

  private clearTrack(): void {
    this.detachTrack();
    const had = this.track !== null || this.stream !== null;
    this.track = null;
    this.stream = null;
    if (had) this.onTrack?.(null);
  }

  private bindChannel(dc: RTCDataChannel): void {
    dc.onopen = () => {
      if (this.closed) return;
      this.emit();
    };
    dc.onclose = () => {
      if (this.closed) return;
      if (this.inputChannel === dc) this.inputChannel = null;
      if (this.controlChannel === dc) this.controlChannel = null;
      const state = this.machine.stateOf();
      if (state === "connecting" || state === "webrtc") this.enterFallback("error", true);
    };
    dc.onerror = () => {
      if (this.closed) return;
      const state = this.machine.stateOf();
      if (state === "connecting" || state === "webrtc") this.enterFallback("error", true);
    };
  }

  private sendLocalCandidate(candidate: RTCIceCandidate): void {
    const wire: RTCCandidate = { candidate: candidate.candidate };
    if (typeof candidate.sdpMid === "string" && candidate.sdpMid !== "") wire.sdp_mid = candidate.sdpMid;
    if (typeof candidate.sdpMLineIndex === "number" && Number.isInteger(candidate.sdpMLineIndex) &&
      candidate.sdpMLineIndex >= 0 && candidate.sdpMLineIndex <= 255) {
      wire.sdp_mline_index = candidate.sdpMLineIndex;
    }
    const ufrag = (candidate as { usernameFragment?: string | null }).usernameFragment;
    if (typeof ufrag === "string" && ufrag !== "") wire.username_fragment = ufrag;
    // Buffer local trickle candidates until the offer has been accepted by the hub/node; assigning generations and
    // posting them after that keeps every signal behind the offer and in strictly increasing order.
    if (!this.offerAccepted) {
      this.pendingCandidates.push(wire);
      return;
    }
    const pair = this.nextPair();
    let signal: RTCSignal;
    try {
      signal = validateRTCSignal({
        version: 1, kind: "candidate", session: this.session, tab: this.tab,
        epoch: pair.epoch, generation: pair.generation, candidate: wire,
      });
    } catch {
      return;
    }
    void this.enqueueSignal(signal).catch(() => undefined);
  }

  private sendDegrade(reason: RTCDegradeReason, detail?: string): void {
    if (this.closed || this.signalSuppressed) return;
    const pair = this.nextPair();
    let signal: RTCSignal;
    try {
      signal = validateRTCSignal({
        version: 1, kind: "degrade", session: this.session, tab: this.tab,
        epoch: pair.epoch, generation: pair.generation,
        degrade: detail ? { reason, detail } : { reason },
      });
    } catch {
      return;
    }
    void this.enqueueSignal(signal).catch(() => undefined);
  }

  private enterFallback(reason: RTCFallbackReason, notifyNode: boolean): void {
    if (this.closed) return;
    const state = this.machine.stateOf();
    if (state === "degraded_cdp" || state === "closed") return;
    const at = this.now();
    const machineReason: RTCDegradeReason = isRTCDegradeReason(reason) ? reason : "error";
    this.machine.fail(at, machineReason);
    this.fallback = reason;
    this.clearTimeoutNow();
    if (!notifyNode) this.signalSuppressed = true;
    this.releasePeer();
    if (notifyNode) this.sendDegrade(machineReason);
    this.emit();
  }

  private releasePeer(): void {
    this.clearTimeoutNow();
    this.clearSignalQueue();
    const channels = [this.inputChannel, this.controlChannel];
    this.inputChannel = null;
    this.controlChannel = null;
    for (const dc of channels) {
      if (!dc) continue;
      dc.onopen = null;
      dc.onclose = null;
      dc.onerror = null;
      dc.onmessage = null;
      try {
        dc.close();
      } catch {
        // ignore
      }
    }
    const pc = this.pc;
    this.pc = null;
    if (pc) {
      pc.onicecandidate = null;
      pc.ontrack = null;
      pc.onconnectionstatechange = null;
      pc.ondatachannel = null;
      try {
        pc.close();
      } catch {
        // ignore
      }
    }
    this.clearTrack();
  }

  private emit(): void {
    if (this.closed) return;
    const snapshot = this.machine.snapshot();
    const state = isRTCState(snapshot.state) ? snapshot.state : "idle";
    this.onState?.(state, snapshot.reason, this.fallback);
  }
}
