import { BackgroundProjection, projectionText } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectScreenVideoOrFallback } from './CoreProjections.ts';
import type { ScreenVideoDecodedMessage, ScreenVideoReceiverReport } from './ScreenVideoProtocol.ts';

// Never turn a live stream into a queue of hex frames. The format and control working set
// survives traffic; keep at most one small sample and one outbound report separately.
const controls = new BackgroundProjection(8);
const samples = new BackgroundProjection();
const reports = new BackgroundProjection();
const maxBody = 8192; // Below both the 4 MiB wire limit and the 64 KiB replay cache limit after hex encoding.
let previousFrame = -1;
let previousReport = -1;

export function bindScreenVideoCore(worker: ProjectionWorker | undefined): void {
  controls.bind(worker);
  samples.bind(worker);
  reports.bind(worker);
  previousFrame = previousReport = -1;
}

export function clearScreenVideoCore(): void {
  controls.clear();
  samples.clear();
  reports.clear();
  previousFrame = previousReport = -1;
}

function hex(data: Uint8Array): string {
  const digits = '0123456789abcdef';
  let out = '';
  for (let i = 0; i < data.length; i++) out += digits[data[i] >> 4] + digits[data[i] & 15];
  return out;
}

// Only called on hex strings that matched the complete local frame or decoded body byte for byte.
function bytes(text: string): Uint8Array {
  const out = new Uint8Array(text.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(text.slice(i * 2, i * 2 + 2), 16);
  return out;
}

function encode(cache: BackgroundProjection, message: Record<string, Object>, pureTS: () => Uint8Array): Uint8Array {
  const request: Record<string, Object> = { 'encode': message };
  const input = JSON.stringify(request);
  return projectScreenVideoOrFallback(input, (raw: string): Uint8Array => {
    const reply = JSON.parse(raw) as Record<string, string>;
    return bytes(reply['frame_hex']);
  }, (): Uint8Array => {
    const frame = pureTS();
    if (cache.canSubmit && frame.length <= maxBody + 5) cache.read(input, `{"frame_hex":"${hex(frame)}"}`);
    return frame;
  }, cache);
}

// Only the ordered payload built by the local writer, never a caller's arbitrary object. In
// particular, start writes display FIRST locally and AFTER codecs in the shared encoder.
export function projectedControlFrame(kind: 'start' | 'update', payload: Record<string, Object>,
  pureTS: () => Uint8Array): Uint8Array {
  if (!controls.enabled || (kind === 'start' && payload['display'] !== undefined)) return pureTS();
  const message: Record<string, Object> = { 'type': kind };
  for (const key of Object.keys(payload)) {
    const value = payload[key];
    if (key === 'codecs') {
      if (!Array.isArray(value) || value.length > 16 || Object.getPrototypeOf(value) !== Array.prototype ||
        'toJSON' in value) return pureTS();
      for (let i = 0; i < value.length; i++) {
        const field = Object.getOwnPropertyDescriptor(value, String(i));
        if (!field || field.get || !projectionText(field.value, 64)) return pureTS();
      }
    } else if (key === 'path') {
      const path = value as Record<string, Object>;
      if (!projectionText(path['kind'], 128) || !projectionText(path['via'], 128) ||
        (path['min_rtt_ms'] !== undefined && !Number.isFinite(path['min_rtt_ms']))) return pureTS();
    } else if (key === 'paused' ? typeof value !== 'boolean' :
      key === 'scale' ? !Number.isFinite(value) : !Number.isSafeInteger(value)) return pureTS();
    message[key] = value;
  }
  return encode(controls, message, pureTS);
}

function unsigned(value: number, max: number): boolean {
  return Number.isSafeInteger(value) && value >= 0 && value <= max;
}

function reportMessage(report: ScreenVideoReceiverReport): Record<string, Object> {
  return { 'type': 'report', 'last_frame': report.lastFrame, 'capture_micros': report.captureMicros,
    'arrival_micros': report.arrivalMicros, 'bytes_since_last': report.bytesSinceLast, 'flags': report.flags };
}

export function projectedReport(report: ScreenVideoReceiverReport,
  pureTS: (report: ScreenVideoReceiverReport) => Uint8Array): Uint8Array {
  if (!reports.enabled) return pureTS(report);
  const snapshot: ScreenVideoReceiverReport = { lastFrame: report.lastFrame, captureMicros: report.captureMicros,
    arrivalMicros: report.arrivalMicros, bytesSinceLast: report.bytesSinceLast, flags: report.flags };
  if (!unsigned(snapshot.lastFrame, 0xffffffff) || !unsigned(snapshot.bytesSinceLast, 0xffffffff) ||
    !unsigned(snapshot.flags, 255) || !unsigned(snapshot.captureMicros, Number.MAX_SAFE_INTEGER) ||
    !unsigned(snapshot.arrivalMicros, Number.MAX_SAFE_INTEGER)) return pureTS(snapshot);
  const last = previousReport;
  previousReport = snapshot.lastFrame;
  if (last >= 0 && last !== snapshot.lastFrame) return pureTS(snapshot);
  return encode(reports, reportMessage(snapshot), (): Uint8Array => pureTS(snapshot));
}

function expectedMessage(local: ScreenVideoDecodedMessage, length: number): string {
  if (local.kind === 'format') {
    const sets = local.format.parameterSets;
    // The TS reader permits trailing bytes; the shared decoder consumes the entire body.
    let used = 1;
    for (const set of sets) used += 2 + set.length;
    if (used !== length) return '';
    const format: Record<string, Object> = { 'type': 'format', 'parameter_sets_hex': sets.map(hex) };
    return JSON.stringify(format);
  }
  if (local.kind === 'frame' && Number.isSafeInteger(local.frame.captureMicros)) {
    const frame: Record<string, Object> = { 'type': 'frame', 'number': local.frame.number,
      'capture_micros': local.frame.captureMicros, 'flags': local.frame.flags, 'sample_hex': hex(local.frame.sample) };
    return JSON.stringify(frame);
  }
  if (local.kind === 'report' && length === 25 && Number.isSafeInteger(local.report.captureMicros) &&
    Number.isSafeInteger(local.report.arrivalMicros)) return JSON.stringify(reportMessage(local.report));
  return '';
}

function decodedMessage(raw: string): ScreenVideoDecodedMessage | undefined {
  const row = JSON.parse(raw) as Record<string, Object>;
  if (row['type'] === 'format') {
    return { kind: 'format', format: { parameterSets: (row['parameter_sets_hex'] as string[]).map(bytes) } };
  }
  if (row['type'] === 'frame') {
    return { kind: 'frame', frame: { number: row['number'] as number, captureMicros: row['capture_micros'] as number,
      flags: row['flags'] as number, sample: bytes(row['sample_hex'] as string) } };
  }
  if (row['type'] === 'report') {
    return { kind: 'report', report: { lastFrame: row['last_frame'] as number, captureMicros: row['capture_micros'] as number,
      arrivalMicros: row['arrival_micros'] as number, bytesSinceLast: row['bytes_since_last'] as number,
      flags: row['flags'] as number } };
  }
  return undefined;
}

export function projectedVideoBody(type: number, body: Uint8Array, streaming: boolean,
  frame: (type: number, body: Uint8Array) => Uint8Array,
  pureTS: (type: number, body: Uint8Array) => ScreenVideoDecodedMessage): ScreenVideoDecodedMessage {
  const cache = streaming ? samples : controls;
  if (!cache.enabled || body.length > maxBody || !body.length || !(body.buffer instanceof ArrayBuffer) ||
    Object.getPrototypeOf(body) !== Uint8Array.prototype) return pureTS(type, body);
  if (streaming && body.length >= 13) {
    // Skip advancing frame numbers before copying a sample. This is only a rate gate, never a cache key.
    const number = new DataView(body.buffer, body.byteOffset, 4).getUint32(0);
    const last = previousFrame;
    previousFrame = number;
    if (last >= 0 && last !== number) return pureTS(type, body);
  }
  const input = `{"frame_hex":"${hex(frame(type, body))}"}`;
  return projectScreenVideoOrFallback(input, decodedMessage, (): ScreenVideoDecodedMessage => {
    const local = pureTS(type, body);
    if (cache.canSubmit) {
      const expected = expectedMessage(local, body.length);
      if (expected) cache.read(input, expected);
    }
    return local;
  }, cache);
}
