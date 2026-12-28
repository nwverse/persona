import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';
import { deflateSync, crc32 } from 'node:zlib';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const etsRoot = path.resolve(__dirname, '../entry/src/main/ets');

function readEts(rel) {
  return fs.readFileSync(path.join(etsRoot, rel), 'utf8');
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flushMicrotasks(rounds = 20) {
  for (let i = 0; i < rounds; i++) await Promise.resolve();
}

function pngChunk(type, data) {
  const kind = Buffer.from(type, 'ascii');
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const body = Buffer.concat([kind, data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body) >>> 0, 0);
  return Buffer.concat([len, body, crc]);
}

function makePng(width = 16, height = 16) {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; ihdr[9] = 6;
  const rows = Buffer.alloc((width * 4 + 1) * height);
  const idat = deflateSync(rows);
  return Buffer.concat([
    Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', idat),
    pngChunk('IEND', Buffer.alloc(0))
  ]);
}

function extractMethod(src, signature) {
  const start = src.indexOf(signature);
  assert.ok(start >= 0, `Could not find method: ${signature}`);
  const braceStart = src.indexOf('{', start);
  let depth = 0;
  let i = braceStart;
  for (; i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}') {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  assert.fail(`Unterminated method: ${signature}`);
}

// ============================================================================
// P1 #1 & P1 #6a: DeviceLook.ets
// ============================================================================
test('P1 #1 & #6a: DeviceLook rechecks forgetEpoch after cachedSize() await and never double-closes fd on close() rejection', async () => {
  const files = new Map();
  const dirs = new Set(['/']);
  const saved = new Map();
  const VALID_PNG = makePng();
  const missing = () => Object.assign(new Error('ENOENT'), { code: 13900002 });
  const parent = (p) => p.slice(0, p.lastIndexOf('/')) || '/';
  const ensureDir = (p) => { if (!p || dirs.has(p)) return; ensureDir(parent(p)); dirs.add(p); };
  const children = (p) => {
    const out = new Set();
    for (const d of dirs) if (d !== p && parent(d) === p) out.add(d.slice(p.length + 1));
    for (const f of files.keys()) if (parent(f) === p) out.add(f.slice(p.length + 1));
    return [...out];
  };

  let statGate = null;
  let statHit = null;
  let closeReject = false;
  let closeCalls = 0;
  let unlinkedParts = [];

  const fdPaths = new Map();
  let nextDlFd = 10;

  globalThis.__w25RaceDl = {
    saved,
    io: {
      OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
      async stat(p) {
        if (statGate && p.endsWith('/64.png')) {
          const g = statGate;
          const h = statHit;
          statGate = null;
          statHit = null;
          h?.resolve();
          await g.promise;
        }
        if (files.has(p)) return { size: files.get(p).byteLength, isDirectory: () => false };
        if (dirs.has(p)) return { size: 0, isDirectory: () => true };
        throw missing();
      },
      async mkdir(p, recursive = false) {
        if (!recursive && !dirs.has(parent(p))) throw missing();
        ensureDir(p);
      },
      async listFile(p) {
        if (!dirs.has(p)) throw missing();
        return children(p);
      },
      async open(p) { const fd = nextDlFd++; fdPaths.set(fd, p); return { fd }; },
      async write(fd, bytes) { files.set(fdPaths.get(fd), new Uint8Array(bytes.slice(0))); return bytes.byteLength; },
      async fsync() {},
      async close() {
        closeCalls++;
        if (closeReject) throw new Error('close_eio');
      },
      async rename(from, to) {
        const b = files.get(from);
        if (!b) throw missing();
        files.set(to, b); files.delete(from);
      },
      async unlink(p) {
        if (p.includes('.part-')) unlinkedParts.push(p);
        if (!files.delete(p)) throw missing();
      },
      async rmdir(p) {
        if (children(p).length) throw new Error('ENOTEMPTY');
        dirs.delete(p);
      }
    }
  };

  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (ctx.parentURL?.includes('/DeviceLook.ets')) {
        if (['@kit.ImageKit', '@kit.AbilityKit', '@kit.BasicServicesKit', '@kit.CoreFileKit',
          '../platform/HubTransport', '../platform/LocalStore', '../platform/Haptics'].includes(specifier)) {
          return { url: 'w25r-dl:' + specifier, shortCircuit: true };
        }
        if (specifier === './Wire') return { url: new URL('./Wire.ets', ctx.parentURL).href, shortCircuit: true };
        if (specifier === '../core/DeviceLook') return { url: new URL('../core/DeviceLook.ts', ctx.parentURL).href, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25r-dl:')) {
        const s = url.slice('w25r-dl:'.length);
        const map = {
          '@kit.AbilityKit': 'export const common = {};',
          '@kit.ImageKit': 'export const image = { createImageSource(data) { return { async getImageInfo() { return { size: { width: new DataView(data).getUint32(16), height: new DataView(data).getUint32(20) } }; }, async createPixelMap() { return { async release() {} }; }, async release() {} }; } };',
          '@kit.BasicServicesKit': 'export class BusinessError extends Error {}',
          '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25RaceDl.io; export const fileUri = { getUriFromPath: p => "file://app" + p };',
          '../platform/HubTransport': 'export class HttpFailure extends Error { constructor(status, code = "") { super(code); this.status = status; this.code = code; } }',
          '../platform/LocalStore': 'export class LocalStore { async open() {} async get(k) { return globalThis.__w25RaceDl.saved.get(k) || ""; } async close() {} async put(k, v) { globalThis.__w25RaceDl.saved.set(k, v); } }',
          '../platform/Haptics': 'export class Haptics { static setEnabled() {} }'
        };
        return { format: 'module', shortCircuit: true, source: map[s] };
      }
      if (url.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(url).pathname)) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, ctx);
    }
  });

  try {
    const { DeviceLook } = await import('../entry/src/main/ets/models/DeviceLook.ets?w25race1');
    const look = new DeviceLook();
    await look.initialize({ filesDir: '/app/files' });

    const pack = {
      id: 'pack-a',
      rev: 'a'.repeat(64),
      bytes: 4096,
      manifest: {
        format: 1, id: 'pack-a', name: 'Pack A',
        avatar: { sizes: { '64': 'avatar/64.png', '128': 'avatar/128.png' } },
        dot: { states: { idle: { file: 'dot/idle.png' } } },
        colors: { light: { accent: '#7A6A52', bubble: '#996920', bubble_text: '#FFFFFF' }, dark: { accent: '#958469', bubble: '#9A6B21', bubble_text: '#FFFFFF' } }
      }
    };
    const makeClient = (pid, hid) => {
      const repo = {
        transport: {
          request: async () => JSON.stringify({ looks: [pack] }),
          requestBytes: async () => ({ data: VALID_PNG.buffer.slice(VALID_PNG.byteOffset, VALID_PNG.byteOffset + VALID_PNG.byteLength), contentType: 'image/png' })
        }
      };
      return {
        connected: true, demo: false,
        profile: { id: pid, hubId: hid, name: pid, manager: 'default' },
        pairingRevision: () => 0, connectionGeneration: () => 1,
        scope: () => `${pid}:${hid}`, owns: () => true,
        repo: () => repo
      };
    };

    // Sub-test 1 (P1 #6a): close() failure during fetchImage must NOT double-close the fd and must unlink temp part
    closeReject = true;
    closeCalls = 0;
    unlinkedParts = [];
    await look.bind(makeClient('prof-close', 'hub-close'));
    assert.equal(closeCalls, 1, 'fetchImage must attempt fileIo.close exactly once when close() rejects');
    assert.equal(unlinkedParts.length, 1, 'temporary .part file must be unlinked after close() failure');
    closeReject = false;

    // Sub-test 2 (P1 #1): forgetHub during commitSelection's final cachedSize() await must NOT commit forgotten avatar
    await look.bind(makeClient('prof-a', 'hub-a'));
    const avatarA = look.avatars.find((a) => a.id === 'pack-a');
    assert.ok(avatarA, 'pack-a avatar should be cached');
    const cachedPath = avatarA.imagePath;
    assert.equal(files.has(cachedPath), true);

    // Pause the 4th stat inside commitSelection's post-put current() check by intercepting store.put -> arming statGate
    const origPut = look.storage.put.bind(look.storage);
    let armed = false;
    let activeStatGate = null;
    let activeStatHit = null;
    look.storage.put = async (k, v) => {
      await origPut(k, v);
      if (!armed) {
        armed = true;
        activeStatGate = deferred();
        activeStatHit = deferred();
        statGate = activeStatGate;
        statHit = activeStatHit;
      }
    };

    const selecting = look.setAvatar(avatarA.optionKey());
    while (!activeStatHit) await Promise.resolve();
    await activeStatHit.promise;

    // Forget Hub A while commitSelection's final cachedSize() stat is still suspended!
    const forgetting = look.forgetHub('prof-a', 'hub-a');
    await flushMicrotasks();

    // Now release the stat (still returns size > 0 because forgetHub is awaiting commitTail!)
    activeStatGate.resolve();
    const committed = await selecting;
    await forgetting;

    assert.equal(committed, false, 'forgotten Hub avatar must NOT commit');
    assert.equal(look.avatarId, 'persona', 'selectedAvatar must stay builtin after forgetHub race');
    assert.equal(files.has(cachedPath), false, 'forgotten avatar file must be pruned from disk');

    // Restarting DeviceLook must NOT restore the forgotten avatar
    const restarted = new DeviceLook();
    await restarted.initialize({ filesDir: '/app/files' });
    assert.equal(restarted.avatarId, 'persona', 'restarted DeviceLook must restore builtin, not forgotten avatar');
  } finally {
    hooks.deregister();
    delete globalThis.__w25RaceDl;
  }
});

// ============================================================================
// P1 #6b: EntryBackupAbility.writeFileAtomically single-close on close() error
// ============================================================================
test('P1 #6b: EntryBackupAbility.writeFileAtomically never double-closes fd when close() rejects', async () => {
  let closeCalls = 0;
  const unlinked = [];
  const existing = new Set();

  globalThis.__w25RaceBackup = {
    io: {
      OpenMode: { CREATE: 1, READ_WRITE: 2, TRUNC: 4, READ_ONLY: 8 },
      async access(p) { return existing.has(p); },
      async unlink(p) { unlinked.push(p); existing.delete(p); },
      async open(p) { existing.add(p); return { fd: 91 }; },
      async write(_fd, buf) { return buf.byteLength; },
      async fsync() {},
      async close() {
        closeCalls++;
        throw new Error('close_eio');
      },
      async rename() { assert.fail('rename must not run when close rejects'); }
    }
  };

  const stubs = {
    '@kit.CoreFileKit': 'export class BackupExtensionAbility {} export const fileIo = globalThis.__w25RaceBackup.io;',
    '@kit.ArkData': 'export const preferences = {};',
    '@kit.BasicServicesKit': 'export class BusinessError extends Error {}',
    '@kit.AbilityKit': 'export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1 }) };',
    '@kit.ArkTS': 'export const util = { TextEncoder: class { encodeInto(s) { return new globalThis.TextEncoder().encode(s); } }, TextDecoder: { create: () => ({ decodeToString: b => new globalThis.TextDecoder().decode(b) }) } };',
    '@kit.PerformanceAnalysisKit': 'export const hilog = { info() {}, warn() {}, error() {} };',
    '../core/BackupMigrationPolicy': 'export const BACKUP_MANIFEST_FILENAME = "m.json"; export const BACKUP_MANIFEST_MAX_BYTES = 1048576; export const BACKUP_MANIFEST_TMP_FILENAME = "m.json.tmp"; export const BACKUP_SAFE_PREF_STORES = []; export function buildBackupExtensionResultJson() { return "{}"; } export function parseAndValidateBackupManifestForRestore() { return { ok: false }; } export function resolveSafeBackupFilePath(_d, f) { return f; } export function sanitizeBackupManifestForExport() { return { json: "{}" }; }'
  };

  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25r-bk:' + specifier, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25r-bk:')) return { format: 'module', shortCircuit: true, source: stubs[url.slice('w25r-bk:'.length)] };
      if (url.startsWith('file:') && url.includes('/EntryBackupAbility.ets')) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, ctx);
    }
  });

  try {
    const { default: EntryBackupAbility } = await import('../entry/src/main/ets/entrybackupability/EntryBackupAbility.ets?w25race6b');
    const ability = new EntryBackupAbility();
    await assert.rejects(() => ability.writeFileAtomically('/backup/manifest.json', '/backup/manifest.json.tmp', '{"ok":true}'), /backup_write_failed/);
    assert.equal(closeCalls, 1, 'writeFileAtomically must close fd exactly once even when close() rejects');
    assert.ok(unlinked.includes('/backup/manifest.json.tmp'), 'tmpPath must be cleaned up on close() error');
  } finally {
    hooks.deregister();
    delete globalThis.__w25RaceBackup;
  }
});

// ============================================================================
// P1 #2 & P1 #3: NativeRecording.ets (stop vs truncate + ASR onComplete during read)
// ============================================================================
test('P1 #2: NativeRecording serializes stop() and truncateTrailingAudio() in both race orders', async () => {
  const files = new Map();
  const dirs = new Set();
  const events = [];
  let truncateGate = null;
  let truncateHit = null;
  let fsyncGate = null;
  let fsyncHit = null;
  let nextFd = 50;

  globalThis.__w25RaceRec = {
    io: {
      OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4, READ_ONLY: 8, APPEND: 32 },
      async stat(p) {
        if (dirs.has(p)) return { size: 0 };
        if (files.has(p)) return { size: files.get(p) };
        throw new Error('ENOENT');
      },
      async mkdir(p) { dirs.add(p); },
      async listFile() { return []; },
      async open(p, flags) {
        const fd = nextFd++;
        events.push(`open:${flags}`);
        if ((flags & 4) !== 0 || !files.has(p)) files.set(p, 0);
        return { fd };
      },
      async write(_fd, buf) { return buf.byteLength; },
      async fsync(fd) {
        events.push(`fsync:${fd}`);
        if (fsyncGate) {
          const g = fsyncGate; const h = fsyncHit;
          fsyncGate = null; fsyncHit = null;
          h?.resolve();
          await g.promise;
        }
      },
      async close(fd) { events.push(`close:${fd}`); },
      async unlink(p) { files.delete(p); },
      async truncate(p, len) {
        events.push(`truncate:${len}`);
        if (truncateGate) {
          const g = truncateGate; const h = truncateHit;
          truncateGate = null; truncateHit = null;
          h?.resolve();
          await g.promise;
        }
        files.set(p, len);
      }
    }
  };

  const stubs = {
    './MeetingAudioNetwork': 'export const meetingAudioNetwork = { async initialize() {} };',
    '@kit.AbilityKit': 'export const abilityAccessCtrl = {}; export const common = {}; export const Permissions = {};',
    '@kit.AudioKit': 'export const audio = { AudioState: { STATE_RUNNING: 2, STATE_STOPPED: 3 } };',
    '@kit.CoreSpeechKit': 'export const speechRecognizer = {}; export const textToSpeech = {};',
    '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25RaceRec.io;',
    '@kit.ArkTS': 'export const util = { generateRandomUUID: () => "u1" };'
  };

  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25r-rec:' + specifier, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25r-rec:')) return { format: 'module', shortCircuit: true, source: stubs[url.slice('w25r-rec:'.length)] };
      if (url.startsWith('file:') && url.includes('/NativeRecording.ets')) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, ctx);
    }
  });

  try {
    const { NativeRecording, AudioWriteQueue } = await import('../entry/src/main/ets/platform/NativeRecording.ets?w25race2');
    const id = '11111111-2222-4333-8444-555555555555';
    const rec = new NativeRecording();
    await rec.initialize({ filesDir: '/app/files' });
    const pcmPath = `/app/files/knowledge-recordings/${id}.pcm`;

    // Order A: truncateTrailingAudio in flight -> stop() called during awaited fileIo.truncate()
    files.set(pcmPath, 6);
    events.length = 0;
    let capturerStarts = 0;
    const fakeCapturer = {
      state: 2,
      off() {},
      async stop() { this.state = 3; events.push('capturer.stop'); },
      async start() { capturerStarts++; this.state = 2; events.push('capturer.start'); },
      async release() { events.push('capturer.release'); }
    };
    rec.activeId = id;
    rec.activePath = pcmPath;
    rec.activeBytes = 6;
    rec.fileDescriptor = 44;
    rec.capturer = fakeCapturer;
    rec.writeQueue = new AudioWriteQueue(async (b) => b.byteLength, () => {}, 4096, undefined, 6);

    const activeTruncGate = deferred();
    const activeTruncHit = deferred();
    truncateGate = activeTruncGate;
    truncateHit = activeTruncHit;
    const truncating = rec.truncateTrailingAudio(id, 4);
    await activeTruncHit.promise;

    const stopping = rec.stop();
    await flushMicrotasks();
    activeTruncGate.resolve();

    const [kept, stopped] = await Promise.all([truncating, stopping]);
    assert.equal(kept, 2, 'truncateTrailingAudio must report true truncated size 2, not -1');
    assert.equal(stopped.bytes, 2, 'stop() must report truncated byte count 2, never stale 6');
    assert.equal(files.get(pcmPath), 2, 'file on disk must be 2 bytes');
    assert.equal(capturerStarts, 0, 'capturer must not restart after stop() joined truncation');
    assert.equal(events.some((e) => e.startsWith('open:')), false, 'must not reopen fd after stop() requested');

    // Order B: stop() in flight -> truncateTrailingAudio() called during stop()'s fsync()
    files.set(pcmPath, 6);
    events.length = 0;
    rec.activeId = id;
    rec.activePath = pcmPath;
    rec.activeBytes = 6;
    rec.fileDescriptor = 45;
    rec.capturer = { state: 2, off() {}, async stop() { this.state = 3; }, async release() {} };
    rec.writeQueue = new AudioWriteQueue(async (b) => b.byteLength, () => {}, 4096, undefined, 6);

    const activeFsyncGate = deferred();
    const activeFsyncHit = deferred();
    fsyncGate = activeFsyncGate;
    fsyncHit = activeFsyncHit;
    const stopFirst = rec.stop();
    await activeFsyncHit.promise;

    const truncateAfterStop = rec.truncateTrailingAudio(id, 4);
    await flushMicrotasks();
    assert.equal(events.includes('truncate:2'), false, 'truncate must wait for in-flight stop() to finish fsync/close');

    activeFsyncGate.resolve();
    const [stopRes, truncRes] = await Promise.all([stopFirst, truncateAfterStop]);
    assert.equal(stopRes.bytes, 6);
    assert.equal(truncRes, 2);
    assert.equal(files.get(pcmPath), 2);
    assert.ok(events.indexOf('close:45') < events.indexOf('truncate:2'), 'truncate must run strictly after stop() closes fd');
  } finally {
    hooks.deregister();
    delete globalThis.__w25RaceRec;
  }
});

test('P1 #3: NativeRecording.runTranscription rejects partial transcript when engine completes during final awaited read()', async () => {
  let readGate = null;
  let readHit = null;
  let readCalls = 0;
  let writeAudioCalls = 0;
  let closed = 0;
  let listener = null;
  let sessionId = '';

  const totalBytes = 16000; // 12 * 1280 + 640 = 13 frames

  globalThis.__w25RaceAsr = {
    io: {
      OpenMode: { READ_ONLY: 0 },
      async stat(p) { return { size: p.endsWith('.pcm') ? totalBytes : 0 }; },
      async mkdir() {},
      async open() { return { fd: 11 }; },
      async read(_fd, _buf, opts) {
        readCalls++;
        if (readCalls === 13) {
          readHit.resolve();
          await readGate.promise;
        }
        return opts.length;
      },
      async close() { closed++; }
    },
    speech: {
      async createEngine() {
        return {
          setListener(l) { listener = l; },
          startListening(opts) {
            sessionId = opts.sessionId;
            queueMicrotask(() => listener.onStart(sessionId, ''));
          },
          writeAudio() { writeAudioCalls++; },
          finish() {},
          cancel() {},
          shutdown() {}
        };
      }
    }
  };

  const stubs = {
    './MeetingAudioNetwork': 'export const meetingAudioNetwork = { async initialize() {} };',
    '@kit.AbilityKit': 'export const abilityAccessCtrl = {}; export const common = {}; export const Permissions = {};',
    '@kit.AudioKit': 'export const audio = {};',
    '@kit.CoreSpeechKit': 'export const speechRecognizer = globalThis.__w25RaceAsr.speech; export const textToSpeech = {};',
    '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25RaceAsr.io;',
    '@kit.ArkTS': 'export const util = { generateRandomUUID: () => "asr-session-race" };'
  };

  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25r-asr:' + specifier, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25r-asr:')) return { format: 'module', shortCircuit: true, source: stubs[url.slice('w25r-asr:'.length)] };
      if (url.startsWith('file:') && url.includes('/NativeRecording.ets')) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, ctx);
    }
  });

  const origSetTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (fn, delay, ...args) => origSetTimeout(fn, delay === 20 || delay === 40 ? 0 : delay, ...args);
  try {
    const { NativeRecording } = await import('../entry/src/main/ets/platform/NativeRecording.ets?w25race3');
    const rec = new NativeRecording();
    await rec.initialize({ filesDir: '/app/files' });
    readGate = deferred();
    readHit = deferred();

    const pending = rec.transcribe('00000000-0000-4000-8000-000000000001', 'zh-CN');
    await readHit.promise;

    // Engine emits partial result + premature onComplete while final frame read() is suspended!
    listener.onResult(sessionId, { isFinal: true, result: 'truncated partial' });
    listener.onComplete(sessionId, '');
    readGate.resolve();

    await assert.rejects(() => pending, /knowledge_recording_transcribe_failed/);
    assert.equal(writeAudioCalls, 12, 'must NOT call writeAudio() for final frame after engine completed during read()');
    assert.equal(closed, 1, 'input fd must still close cleanly');
  } finally {
    globalThis.setTimeout = origSetTimeout;
    hooks.deregister();
    delete globalThis.__w25RaceAsr;
  }
});

// ============================================================================
// P1 #4 & P1 #5c: InboxWorkspacePage.ets (non-image switch during read + post-open save check)
// ============================================================================
test('P1 #4 & #5c: InboxWorkspacePage fences non-image read across target switch and rechecks ownership after open() before write()', async () => {
  const src = readEts('components/InboxWorkspacePage.ets');
  const pickMethod = extractMethod(src, '  private async pickConversationAttachment(');
  const saveMailMethod = extractMethod(src, '  private async saveMailAttachment(');
  const saveMediaMethod = extractMethod(src, '  private async saveMessageMedia(');

  const readGate = deferred();
  const readHit = deferred();
  let openGate = null;
  let openHit = null;
  const closedFds = [];
  let writeCalls = 0;

  const fileIo = {
    OpenMode: { READ_ONLY: 0, READ_WRITE: 2 },
    async open() {
      if (openGate) {
        const g = openGate; const h = openHit;
        openGate = null; openHit = null;
        h?.resolve();
        await g.promise;
      }
      return { fd: 61 };
    },
    async stat() { return { size: 4 }; },
    async read(_fd, buf) {
      readHit.resolve();
      await readGate.promise;
      new Uint8Array(buf).set([1, 2, 3, 4]);
      return 4;
    },
    async write() { writeCalls++; return 4; },
    async close(fd) { closedFds.push(fd); }
  };

  const picker = {
    DocumentSelectOptions: class {},
    DocumentSaveOptions: class {},
    DocumentViewPicker: class {
      async select() { return ['file:///docs/contract.pdf']; }
      async save() { return ['file:///downloads/out.bin']; }
    }
  };

  const classSrc = `class Harness {
    active = true; visible = true; pickerBusy = false; mediaBusy = false; error = '';
    model = null; workspace = null;
    uiContext() { return {}; }
    ${pickMethod}
    ${saveMailMethod}
    ${saveMediaMethod}
  }`;
  const js = stripTypeScriptTypes(classSrc, { mode: 'transform' }) + '\nreturn Harness;';
  const Harness = new Function(
    'fileIo', 'picker', 'image', 'MAX_UPLOAD_BYTES', 'MAX_IMAGE_EDGE', 'MAX_IMAGE_PIXELS',
    'PickedInboxFile', 'InboxAttachmentDraft', 'inboxMime', js
  )(
    fileIo, picker, {}, 10 * 1024 * 1024, 4096, 16000000,
    class { name = ''; mime = ''; kind = ''; data = new ArrayBuffer(0); },
    class { constructor(name, mime, kind, data) { Object.assign(this, { name, mime, kind, data }); } },
    (name) => name.endsWith('.pdf') ? 'application/pdf' : 'application/octet-stream'
  );

  // P1 #4: Non-image PDF read while switching conversation A -> B must NOT call setAttachment()
  const h = new Harness();
  const attached = [];
  let selectedKey = 'conv-A';
  h.model = { scope: () => 'hub-a:m', connectionGeneration: () => 1, owns: (g, s) => g === 1 && s === 'hub-a:m' };
  h.workspace = {
    selected: { key: () => selectedKey },
    setAttachment: (att) => attached.push({ target: selectedKey, att }),
    downloadMailAttachment: async () => ({ name: 'att.bin', data: new ArrayBuffer(4) }),
    downloadMessageMedia: async () => ({ name: 'media.bin', data: new ArrayBuffer(4) })
  };

  const picking = h.pickConversationAttachment();
  await readHit.promise;
  selectedKey = 'conv-B';
  readGate.resolve();
  await picking;
  assert.equal(attached.length, 0, 'PDF selected for conv-A must NOT attach to conv-B after read completes');
  assert.deepEqual(closedFds, [61]);
  assert.equal(h.pickerBusy, false);

  // P1 #5c: saveMailAttachment & saveMessageMedia must NOT write after open() when page becomes inactive / target switches
  for (const run of [() => h.saveMailAttachment({}, {}), () => h.saveMessageMedia('m1', 'a.bin', 'application/octet-stream')]) {
    closedFds.length = 0;
    writeCalls = 0;
    h.active = true;
    selectedKey = 'conv-A';
    const activeOpenGate = deferred();
    const activeOpenHit = deferred();
    openGate = activeOpenGate;
    openHit = activeOpenHit;
    const saving = run();
    await activeOpenHit.promise;
    h.active = false;
    activeOpenGate.resolve();
    await saving;
    assert.equal(writeCalls, 0, 'must NOT write after becoming inactive during awaited open()');
    assert.deepEqual(closedFds, [61], 'opened fd must still be closed');
    assert.equal(h.mediaBusy, false);
  }
});

// ============================================================================
// P1 #5a & #5b & #5d: Post-open() valid() checks in RemoteDocumentPage, ArchivePreviewView, HealthReadOnlyHistorySection
// ============================================================================
test('P1 #5a/#5b/#5d: RemoteDocumentPage, ArchivePreviewView, and HealthReadOnlyHistorySection abort before write() when invalidated during open()', async () => {
  // 5a: RemoteDocumentPage.downloadWholeArchive
  {
    const src = readEts('components/RemoteDocumentPage.ets');
    const method = extractMethod(src, '  private async downloadWholeArchive(');
    const openGate = deferred();
    const openHit = deferred();
    let writes = 0;
    const closed = [];
    const fileIo = {
      OpenMode: { READ_WRITE: 2 },
      async open() { openHit.resolve(); await openGate.promise; return { fd: 71 }; },
      async write() { writes++; return 4; },
      async close(fd) { closed.push(fd); }
    };
    const picker = { DocumentSaveOptions: class {}, DocumentViewPicker: class { async save() { return ['file:///out.zip']; } } };
    const js = stripTypeScriptTypes(`class H {
      visible = true; active = true; revision = 1; archiveDownloading = false; archiveDownloadError = '';
      row = { machine: 'm1', path: '/a.zip', title: 'a.zip', key: () => 'k1' };
      model = { demo: false, features: ['file_download'], connectionGeneration: () => 1, scope: () => 's1', owns: () => true, repo: () => this._repo };
      _repo = { transport: { requestBytes: async () => ({ data: new ArrayBuffer(4) }) } };
      getUIContext() { return { getHostContext: () => ({}) }; }
      ${method}
    }`, { mode: 'transform' }) + '\nreturn H;';
    const H = new Function('fileIo', 'picker', 'archiveBaseName', 'loadRemoteDocument', 'segment', js)(
      fileIo, picker, (s) => s, async () => ({ data: new ArrayBuffer(4) }), (s) => s
    );
    const h = new H();
    const p = h.downloadWholeArchive();
    await openHit.promise;
    h.active = false;
    openGate.resolve();
    await p;
    assert.equal(writes, 0, 'RemoteDocumentPage must not write after becoming inactive during open()');
    assert.deepEqual(closed, [71]);
  }

  // 5b: ArchivePreviewView.downloadSingleEntry
  {
    const src = readEts('components/ArchivePreviewView.ets');
    const method = extractMethod(src, '  private async downloadSingleEntry(');
    const openGate = deferred();
    const openHit = deferred();
    let writes = 0;
    let toasts = 0;
    const closed = [];
    const fileIo = {
      OpenMode: { READ_WRITE: 2 },
      async open() { openHit.resolve(); await openGate.promise; return { fd: 72 }; },
      async write() { writes++; return 4; },
      async close(fd) { closed.push(fd); }
    };
    const picker = { DocumentSaveOptions: class {}, DocumentViewPicker: class { async save() { return ['file:///entry.txt']; } } };
    const js = stripTypeScriptTypes(`class H {
      visible = true; active = true; actionBusy = false; actionError = ''; filePath = '/arc.zip';
      selectedEntry = { path: 'a.txt', name: 'a.txt', dir: false }; entryBytes = new ArrayBuffer(4);
      model = { connectionGeneration: () => 1, scope: () => 's1', owns: () => true };
      getUIContext() { return { getHostContext: () => ({}) }; }
      ${method}
    }`, { mode: 'transform' }) + '\nreturn H;';
    const H = new Function('fileIo', 'picker', 'Haptics', 'toastCenter', 'tr', 'extractArchiveErrorDetails', 'mapArchiveError', js)(
      fileIo, picker, { success() { toasts++; } }, { success() { toasts++; } }, (k) => k, () => ({}), () => ({ detailKey: 'err' })
    );
    const h = new H();
    const p = h.downloadSingleEntry({ path: 'a.txt', name: 'a.txt', dir: false });
    await openHit.promise;
    h.active = false;
    openGate.resolve();
    await p;
    assert.equal(writes, 0, 'ArchivePreviewView must not write after becoming inactive during open()');
    assert.deepEqual(closed, [72]);
    assert.equal(toasts, 0);
  }

  // 5d: HealthReadOnlyHistorySection exportCurrent
  {
    const src = readEts('components/health/HealthReadOnlyHistorySection.ets');
    const method = extractMethod(src, '  private async exportCurrent(');
    const openGate = deferred();
    const openHit = deferred();
    let writes = 0;
    let toasts = 0;
    const closed = [];
    const fileIo = {
      OpenMode: { READ_WRITE: 2, CREATE: 1, TRUNC: 4 },
      async open() { openHit.resolve(); await openGate.promise; return { fd: 73 }; },
      async write() { writes++; return 4; },
      async close(fd) { closed.push(fd); }
    };
    const picker = { DocumentSaveOptions: class {}, DocumentViewPicker: class { async save() { return ['file:///health.ndjson']; } } };
    const util = { TextEncoder: class { encodeInto(s) { return new globalThis.TextEncoder().encode(s); } } };
    const js = stripTypeScriptTypes(`class H {
      active = true; saveRevision = 0; savingExport = false;
      model = { demo: false, scope: () => 's1' };
      history = { exporting: false, dataset: 'daily', exportError: '', exportDataset: async () => ({ filename: 'h.ndjson', ndjson: '{}' }) };
      getUIContext() { return { getHostContext: () => ({}) }; }
      showToast() { this._toast(); }
      ${method}
    }`, { mode: 'transform' }) + '\nreturn H;';
    const H = new Function('fileIo', 'picker', 'util', 'Haptics', 'tr', js)(
      fileIo, picker, util, { tap() {}, success() { toasts++; } }, (k) => k
    );
    const h = new H();
    h._toast = () => { toasts++; };
    const p = h.exportCurrent();
    await openHit.promise;
    h.active = false;
    openGate.resolve();
    await p;
    assert.equal(writes, 0, 'HealthReadOnlyHistorySection must not write after becoming inactive during open()');
    assert.deepEqual(closed, [73]);
    assert.equal(toasts, 0);
  }
});

// ============================================================================
// P1 #7: SettingsV2Subpages.ets (SkillsSettingsPage.pickAndPreviewZip owner/profile/manager fence)
// ============================================================================
test('P1 #7: SkillsSettingsPage.pickAndPreviewZip blocks submission when profile, Hub, generation, or manager changes during readArchiveBase64()', async () => {
  const src = readEts('components/SettingsV2Subpages.ets');
  const readFnStart = src.indexOf('async function readArchiveBase64(');
  const readFnEnd = src.indexOf('function skillBucketLabelKey(');
  const readFnSrc = src.slice(readFnStart, readFnEnd);
  const structStart = src.indexOf('export struct SkillsSettingsPage {');
  const structEnd = src.indexOf('  build() {', structStart);
  const skillsBody = src.slice(structStart, structEnd);
  const importOwnerMethod = extractMethod(skillsBody, '  private importOwnerKey(');
  const activeMgrMethod = extractMethod(skillsBody, '  private activeManager(');
  const onModelChangedMethod = extractMethod(skillsBody, '  onModelChanged(');
  const pickMethod = extractMethod(skillsBody, '  private async pickAndPreviewZip(');

  let readGate = null;
  let readHit = null;
  const fileIo = {
    OpenMode: { READ_ONLY: 0 },
    async open() { return { fd: 81 }; },
    async stat() { return { size: 4 }; },
    async read(_fd, buf) {
      readHit.resolve();
      await readGate.promise;
      new Uint8Array(buf).set([80, 75, 3, 4]);
      return 4;
    },
    async close() {}
  };
  const picker = {
    DocumentSelectOptions: class {},
    DocumentViewPicker: class { async select() { return ['file:///tmp/skill.zip']; } }
  };
  const util = { Base64Helper: class { encodeToStringSync(bytes) { return Buffer.from(bytes).toString('base64'); } } };

  const js = stripTypeScriptTypes(`${readFnSrc}\nclass SkillsHarness {
    mounted = true; loadSeq = 0; importSeq = 0; lastImportOwnerKey = '';
    importBusy = false; importError = ''; pickedArchiveName = ''; pendingImportArchiveBase64 = ''; importResult = undefined;
    model = null;
    ensureDefaultMachine() {}
    async loadAll() {}
    ${importOwnerMethod}
    ${activeMgrMethod}
    ${onModelChangedMethod}
    ${pickMethod}
  }`, { mode: 'transform' }) + '\nreturn SkillsHarness;';

  const SkillsHarness = new Function(
    'fileIo', 'picker', 'util', 'MAX_SKILL_IMPORT_ZIP_BYTES', 'tr', 'trError',
    'buildSkillImportPreviewPayload', 'parseSharedSkillImportResult', 'managerHeader', js
  )(
    fileIo, picker, util, 10 * 1024 * 1024, (k) => k, (k) => k,
    (b64) => ({ archive: b64 }), (r) => r, (m) => ({ 'X-Manager': m })
  );

  for (const mutation of ['switch_hub', 'switch_manager', 'bump_generation']) {
    const callsA = [];
    const callsB = [];
    const repoA = { call: async (...args) => { callsA.push(args); return { reference: 'ref-a' }; } };
    const repoB = { call: async (...args) => { callsB.push(args); return { reference: 'ref-b' }; } };
    let genA = 1;
    const modelA = {
      connected: true, demo: false,
      profile: { id: 'p-a', hubId: 'hub-a', manager: 'mgr-a' },
      rosterDefaultId: '',
      scope() { return `${this.profile.id}:${this.profile.manager}`; },
      connectionGeneration: () => genA,
      owns(g, s) { return g === genA && s === this.scope(); },
      repo: () => repoA
    };
    const modelB = {
      connected: true, demo: false,
      profile: { id: 'p-b', hubId: 'hub-b', manager: 'mgr-b' },
      rosterDefaultId: '',
      scope() { return `${this.profile.id}:${this.profile.manager}`; },
      connectionGeneration: () => 1,
      owns: () => true,
      repo: () => repoB
    };

    const h = new SkillsHarness();
    h.model = modelA;
    h.lastImportOwnerKey = h.importOwnerKey();

    readGate = deferred();
    readHit = deferred();
    const pending = h.pickAndPreviewZip();
    await readHit.promise;

    if (mutation === 'switch_hub') {
      h.model = modelB;
      h.onModelChanged();
    } else if (mutation === 'switch_manager') {
      modelA.profile.manager = 'mgr-b';
      h.onModelChanged();
    } else if (mutation === 'bump_generation') {
      genA++;
    }

    readGate.resolve();
    await pending;

    assert.equal(callsA.length, 0, `${mutation}: stale archive must NOT submit to original repo`);
    assert.equal(callsB.length, 0, `${mutation}: stale archive must NOT submit to new repo`);
    assert.equal(h.pendingImportArchiveBase64, '');
    assert.equal(h.importBusy, false);
  }
});

// ============================================================================
// P1 #8: ChatExportSheet.ets (snapshot + post-write dismissal guard + cleanup)
// ============================================================================
test('P1 #8: ChatExportSheet snapshots Markdown before awaits and never presents share sheet after dismissal', async () => {
  const src = readEts('components/ChatExportSheet.ets');
  const copyMethod = extractMethod(src, '  private copyMarkdown(');
  const prepMethod = extractMethod(src, '  private async prepareExportDir(');
  const mdMethod = extractMethod(src, '  private async shareMarkdown(');
  const cardMethod = extractMethod(src, '  private async shareCardImage(');

  let listGate = null;
  let listHit = null;
  let writeGate = null;
  let writeHit = null;
  let writtenBytes = null;
  const unlinked = [];
  const shows = [];
  const copies = [];
  let pixelReleases = 0;
  let packerReleases = 0;

  const fileIo = {
    OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
    async access() { return true; },
    async mkdir() {},
    async listFile() {
      if (listGate) {
        const g = listGate; const h = listHit;
        listGate = null; listHit = null;
        h?.resolve();
        await g.promise;
      }
      return [];
    },
    async stat() { return { mtime: Math.floor(Date.now() / 1000) }; },
    async open() { return { fd: 55 }; },
    async write(_fd, buf) {
      writtenBytes = new Uint8Array(buf.slice(0));
      if (writeGate) {
        const g = writeGate; const h = writeHit;
        writeGate = null; writeHit = null;
        h?.resolve();
        await g.promise;
      }
      return buf.byteLength;
    },
    async close() {},
    async unlink(p) { unlinked.push(p); }
  };

  const js = stripTypeScriptTypes(`class ExportHarness {
    mounted = true; sharing = false;
    model = { target: () => this._target, scope: () => 's1', connectionGeneration: () => 1, owns: () => true };
    _target = 'chat-A';
    chatTitle = 'Chat A';
    exported = { markdown: '# Snapshot A' };
    cardModel = { messages: [{ speaker: 'me', text: 'hi' }] };
    getUIContext() {
      return {
        getHostContext: () => ({ cacheDir: '/cache' }),
        getComponentSnapshot: () => ({ get: async () => ({ async release() { this._rel(); } }) })
      };
    }
    ${copyMethod}
    ${prepMethod}
    ${mdMethod}
    ${cardMethod}
  }`, { mode: 'transform' }) + '\nreturn ExportHarness;';

  const ExportHarness = new Function(
    'fileIo', 'fileUri', 'util', 'image', 'pasteboard', 'systemShare',
    'uniformTypeDescriptor', 'Haptics', 'toastCenter', 'tr', js
  )(
    fileIo,
    { getUriFromPath: (p) => 'file://' + p },
    { generateRandomUUID: () => 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', TextEncoder: class { encodeInto(s) { return new globalThis.TextEncoder().encode(s); } } },
    { createImagePacker: () => ({ async packToData() { return new Uint8Array([137, 80, 78, 71]).buffer; }, async release() { packerReleases++; } }) },
    { getSystemPasteboard: () => ({ setDataSync(d) { copies.push(d); } }), MIMETYPE_TEXT_PLAIN: 'text/plain', createData: (_m, t) => t },
    { SharedData: class { constructor(r) { this.r = r; } }, ShareController: class { constructor(d) { this.d = d; } async show() { shows.push(this.d.r); } } },
    { UniformDataType: { PLAIN_TEXT: 'txt', PNG: 'png' } },
    { success() {}, error() {} },
    { success() {}, error() {}, show() {} },
    (k) => k
  );

  // Case A: Live exported.markdown mutates during prepareExportDir -> must still write original snapshot!
  {
    const h = new ExportHarness();
    const g = deferred(); const hit = deferred();
    listGate = g; listHit = hit;
    const p = h.shareMarkdown();
    await hit.promise;
    h.exported = { markdown: '# Mutated B' };
    h.chatTitle = 'Chat B';
    g.resolve();
    await p;
    assert.equal(new TextDecoder().decode(writtenBytes), '# Snapshot A', 'must write snapshotted Markdown, not mutated live state');
    assert.equal(shows.length, 1);
    assert.equal(shows[0].title, 'Chat A');
  }

  // Case B: Sheet dismissed during fileIo.write in shareMarkdown -> must NOT present share sheet, must unlink temp file
  {
    shows.length = 0; unlinked.length = 0; copies.length = 0;
    const h = new ExportHarness();
    const g = deferred(); const hit = deferred();
    writeGate = g; writeHit = hit;
    const p = h.shareMarkdown();
    await hit.promise;
    h.mounted = false;
    g.resolve();
    await p;
    assert.equal(shows.length, 0, 'shareMarkdown must NOT present share sheet after dismissal');
    assert.equal(unlinked.length, 1, 'temp .md file must be unlinked when dismissed before show()');
    assert.equal(copies.length, 0, 'clipboard fallback must NOT fire after dismissal');
  }

  // Case C: Sheet dismissed during fileIo.write in shareCardImage -> must NOT present share sheet, must unlink temp PNG
  {
    shows.length = 0; unlinked.length = 0; copies.length = 0; packerReleases = 0; pixelReleases = 0;
    const h = new ExportHarness();
    h.getUIContext = () => ({
      getHostContext: () => ({ cacheDir: '/cache' }),
      getComponentSnapshot: () => ({ get: async () => ({ async release() { pixelReleases++; } }) })
    });
    const g = deferred(); const hit = deferred();
    writeGate = g; writeHit = hit;
    const p = h.shareCardImage();
    await hit.promise;
    h.mounted = false;
    g.resolve();
    await p;
    assert.equal(shows.length, 0, 'shareCardImage must NOT present share sheet after dismissal');
    assert.equal(unlinked.length, 1, 'temp .png file must be unlinked when dismissed before show()');
    assert.equal(packerReleases, 1);
    assert.equal(pixelReleases, 1);
  }
});

// ============================================================================
// P2 #9: MarkdownRenderQueue.render concurrent disk miss deduplication
// ============================================================================
test('P2 #9: MarkdownRenderQueue rechecks memory cache and failure cache after async disk miss', async () => {
  let secondReadGate = null;
  let secondReadHit = null;
  let readTextCount = 0;

  globalThis.__w25RaceMd = {
    io: {
      OpenMode: { READ_ONLY: 0, CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
      async stat() { return { size: 0 }; },
      async mkdir() {},
      async readText() {
        readTextCount++;
        if (readTextCount === 2 && secondReadGate) {
          const g = secondReadGate; const h = secondReadHit;
          secondReadGate = null; secondReadHit = null;
          h?.resolve();
          await g.promise;
        }
        throw Object.assign(new Error('ENOENT'), { code: 13900002 });
      },
      async open(_p, mode) {
        if (mode === 0) throw Object.assign(new Error('ENOENT'), { code: 13900002 });
        return { fd: 33 };
      },
      async read() { return 0; },
      async write(_fd, buf) { return typeof buf === 'string' ? buf.length : buf.byteLength; },
      async close() {}
    }
  };

  const stubs = {
    '@kit.AbilityKit': 'export const common = {};',
    '@kit.ArkTS': 'export const util = { Base64Helper: class { encodeToStringSync(b) { return Buffer.from(b).toString("base64"); } decodeSync(s) { return new Uint8Array(Buffer.from(s, "base64")); } } };',
    '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25RaceMd.io;',
    '@kit.ImageKit': 'export const image = {};',
    './NativeEnvironment': 'export const nativeEnvironment = { activePaneCount: 1 };',
    './NativeMemoryOptimizer': 'export const nativeMemoryOptimizer = { addTrimListener() {} };'
  };

  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25r-md:' + specifier, shortCircuit: true };
      }
      if (ctx.parentURL?.includes('/MarkdownRenderQueue.ets') && (specifier === '../core/MarkdownRenderCache' || specifier === '../core/RuntimeMemoryBudget')) {
        return { url: new URL(specifier + '.ts', ctx.parentURL).href, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25r-md:')) return { format: 'module', shortCircuit: true, source: stubs[url.slice('w25r-md:'.length)] };
      if (url.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(url).pathname)) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, ctx);
    }
  });

  try {
    const { MarkdownRenderQueue } = await import('../entry/src/main/ets/platform/MarkdownRenderQueue.ets?w25race9');

    // Case A: Intervening memory-cache hit prevents second executor invocation
    {
      readTextCount = 0;
      let execCalls = 0;
      const q = new MarkdownRenderQueue();
      q.registerExecutor(async (spec) => {
        execCalls++;
        return { key: spec.key, kind: spec.kind, widthVp: 120, heightVp: 80, pngBytes: new Uint8Array([1, 2, 3, 4]).buffer };
      });

      const g = deferred(); const hit = deferred();
      secondReadGate = g; secondReadHit = hit;
      const ctx = { cacheDir: '/cache' };
      const p1 = q.render('mermaid', 'graph TD; A-->B', false, 14, ctx);
      const p2 = q.render('mermaid', 'graph TD; A-->B', false, 14, ctx);

      const res1 = await p1;
      await hit.promise;
      g.resolve();
      const res2 = await p2;

      assert.equal(execCalls, 1, 'second concurrent disk miss must reuse intervening memory cache without re-running executor');
      assert.equal(res2.key, res1.key);
      assert.equal(res2.pngBase64, res1.pngBase64);
    }

    // Case B: Intervening failure-cache hit prevents second executor invocation
    {
      readTextCount = 0;
      let execCalls = 0;
      const q = new MarkdownRenderQueue();
      q.registerExecutor(async () => {
        execCalls++;
        throw new Error('mermaid_syntax_error');
      });

      const g = deferred(); const hit = deferred();
      secondReadGate = g; secondReadHit = hit;
      const ctx = { cacheDir: '/cache' };
      const p1 = q.render('mermaid', 'bad syntax', false, 14, ctx);
      const p2 = q.render('mermaid', 'bad syntax', false, 14, ctx);

      await assert.rejects(() => p1, /mermaid_syntax_error/);
      await hit.promise;
      g.resolve();
      await assert.rejects(() => p2, /mermaid_syntax_error/);

      assert.equal(execCalls, 1, 'second concurrent disk miss must reuse intervening failure cache without re-running executor');
    }
  } finally {
    hooks.deregister();
    delete globalThis.__w25RaceMd;
  }
});
