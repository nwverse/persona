import assert from 'node:assert/strict';
import { test } from 'node:test';
import { hostScreenTierLadder, hostScreenVideo, hostSessionInfo } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { native, registerCoreProjections, registerNativeCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const core = '../../entry/src/main/ets/core/';
const { clearCoreProjectionCaches } = await import(core + 'CoreProjections.ts');
const { readSessionDetail } = await import(core + 'AssistantSearch.ts');
const { projectedArchiveMatch, bindSessionInfoCore } = await import(core + 'SessionInfoProjection.ts');
const { projectedTierLadder, bindScreenTierLadderCore } = await import(core + 'ScreenTierLadderProjection.ts');
const { projectedControlFrame, projectedVideoBody, projectedReport, bindScreenVideoCore } = await import(core + 'ScreenVideoProjection.ts');
const p = await import(core + 'ScreenVideoProtocol.ts');
const hooks = { coreProjectScreenTierLadder: hostScreenTierLadder, coreProjectScreenVideo: hostScreenVideo,
  coreProjectSessionInfo: hostSessionInfo };
const ladder = [1512, 982, 3024, 1964, 2560, 'auto', 12000, 60];
const query = { machine: 'm', session: 's', manager: 'owner', exact: true, includeArchived: true, title: 'private-title' };
const row = { machine_id: 'm', session_id: 's', manager: 'owner', archived: true, assistant: false, deleted: false,
  title: 'private-row', capabilities: { send: true } };
const page = { sessions: [row], remove: [], has_more: false, revision: 'r', total: 1 };
const update = { fps: 15, max_kbps: 1500 };
const start = { max_size: 1440, fps: 30, max_kbps: 4000, codecs: ['hevc', 'h264'] };
const report = { lastFrame: 0xffffffff, captureMicros: Number.MAX_SAFE_INTEGER, arrivalMicros: 1234567890123,
  bytesSinceLast: 0xffffffff, flags: 255 };
const drain = () => new Promise(resolve => setImmediate(resolve));
const fail = () => assert.fail('unexpected fallback');
const detail = (source = page, q = query) => readSessionDetail(q, () => true, async () => source);
function reset() {
  for (const name of Object.keys(hooks)) delete native[name];
  resetNativeCoreProjections();
}
function bind(run) {
  bindScreenTierLadderCore(raw => run(hostScreenTierLadder, raw));
  bindScreenVideoCore(raw => run(hostScreenVideo, raw));
  bindSessionInfoCore(raw => run(hostSessionInfo, raw));
}
const read = () => [p.buildScreenVideoTierLadder(...ladder), p.encodeUpdateMessage(update)];
const probes = fallback => [projectedTierLadder(...ladder, fallback), projectedControlFrame('update', update, fallback),
  projectedArchiveMatch('m', 's', row, fallback)];

test('registered concurrent entries warm actual readers, never publishing or reusing the last row object', async t => {
  reset(); t.after(reset);
  const local = read(), tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', task => { tasks.push(task); return execute(task); });
  for (const [name, hook] of Object.entries(hooks)) native[name] = raw => { calls.push(name); return hook(raw); };
  assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(hooks).sort());
  for (let i = 0; i < 8; i++) assert.deepEqual(read(), local);
  assert.equal(calls.length, 0);
  assert.equal(await detail(), row);
  await drain();
  assert.deepEqual(tasks.map(x => x.fn.name), ['projectScreenTierLadder', 'projectScreenVideo', 'projectSessionInfo']);
  for (const task of tasks) assert.ok(task.args.length === 1 && typeof task.args[0] === 'string' && !task.args[0].includes('private-'));
  assert.equal(JSON.parse(tasks[2].args[0]).operation, 'detail');
  assert.deepEqual(probes(fail), [...local, true]);
  const [tiers, frame] = read(); tiers.pop(); frame.fill(0);
  assert.deepEqual(read(), local);
  const next = { ...row, title: 'updated', capabilities: { send: false } };
  assert.equal(await detail({ ...page, sessions: [next] }), next);
  assert.equal(calls.length, 3);
  for (const clear of [clearCoreProjectionCaches, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const before = tasks.length;
    clear(); assert.deepEqual(read(), local); assert.equal(await detail(), row); await drain();
    assert.equal(tasks.length, before + 3);
    assert.deepEqual(probes(fail), [...local, true]);
  }
});

test('tiers keep every field of distinct affordable steps, including ties and the last floor', async t => {
  reset(); t.after(reset);
  const inputs = [ladder, [0, 0, 1979, 1081, 769, 'sharper', 12, 61], [1024, 768, 2048, 1536, 0, 'smoother', 0, -1],
    [1, 1, 1, 1, 3, 'auto', 199, 59], [2201, 1397, 5000, 3013, 1367, 'sharper', 50001, 48]];
  const local = inputs.map(args => p.buildScreenVideoTierLadder(...args));
  let calls = 0;
  bindScreenTierLadderCore(async raw => { calls++; return hostScreenTierLadder(raw); });
  for (const [i, args] of inputs.entries()) {
    assert.deepEqual(p.buildScreenVideoTierLadder(...args), local[i]); await drain();
    assert.deepEqual(projectedTierLadder(...args, fail), local[i]);
  }
  assert.equal(calls, inputs.length);
  for (const [at, value] of [[0, 0], [1, -1], [2, 2 ** 31], [3, NaN], [4, 1.25], [5, 'hevc'], [6, Infinity], [7, -0]]) {
    const args = ladder.with(at, value);
    let count = 0;
    assert.equal(projectedTierLadder(...args, () => ++count), 1); await drain();
  }
  assert.equal(calls, inputs.length);
});

test('strict control and report encoders admit only the original length, type, byte order and body', async t => {
  reset(); t.after(reset);
  const path = { kind: 'wifi', via: 'relay', min_rtt_ms: 3.125 };
  const messages = [['start', start], ['start', { ...start, path, scale: 1.5 }], ['update', update],
    ['update', { ...update, display: 0, paused: false, path, codecs: ['h264'], min_kbps: 0 }]];
  const encode = (kind, msg) => kind === 'start' ? p.encodeStartMessage(msg) : p.encodeUpdateMessage(msg);
  const original = messages.map(([kind, msg]) => encode(kind, msg));
  const local = p.encodeReceiverReport(report);
  const outside = [() => p.encodeStartMessage({ ...start, display: 1 }), () => p.encodeStartMessage({ ...start, codecs: ['\ud800'] }),
    () => p.encodeUpdateMessage({ fps: 1.1 }), () => p.encodeUpdateMessage({ scale: Infinity }),
    ...Object.entries({ lastFrame: -1, captureMicros: 2 ** 53, arrivalMicros: NaN, bytesSinceLast: 2 ** 32, flags: 256 })
      .map(([key, value]) => () => p.encodeReceiverReport({ ...report, [key]: value }))];
  const legacy = outside.map(f => f());
  let count = 0;
  bindScreenVideoCore(async raw => { count++; return hostScreenVideo(raw); });
  for (const [i, [kind, msg]] of messages.entries()) {
    assert.deepEqual(encode(kind, msg), original[i]); await drain();
    const ordered = JSON.parse(new TextDecoder().decode(original[i].subarray(5)));
    assert.deepEqual(projectedControlFrame(kind, ordered, fail), original[i]);
    assert.deepEqual(encode(kind, msg), original[i]);
  }
  assert.deepEqual(p.encodeUpdateMessage({ fps: 15, kbps: 1500 }), original[2]);
  assert.deepEqual(p.encodeReceiverReport(report), local); await drain();
  assert.deepEqual(projectedReport(report, fail), local);
  for (const [i, f] of outside.entries()) { assert.deepEqual(f(), legacy[i]); await drain(); }
  assert.equal(count, messages.length + 1);
  assert.throws(() => p.encodeStartMessage({ ...start, codecs: ['x'.repeat(p.SCREEN_VIDEO_MAX_MESSAGE_BYTES)] }),
    err => err instanceof p.ScreenVideoWireError && err.code === 'message_too_long');
});

test('binary decoding owns the exact input view and returns new bytes; stream traffic does not queue replays', async t => {
  reset(); t.after(reset);
  const frame = { number: 5, flags: 3, captureMicros: 2 ** 50, sample: Uint8Array.of(0, 255, 8) };
  const bodies = [p.encodeFormatMessage({ parameterSets: [Uint8Array.of(1, 0, 255), Uint8Array.of(4)] }),
    p.encodeFrameMessage(frame), p.encodeReceiverReport(report)];
  const local = bodies.map(raw => p.decodeScreenVideoMessage(raw[4], raw.subarray(5)));
  let calls = 0;
  bindScreenVideoCore(async raw => { calls++; return hostScreenVideo(raw); });
  for (const [i, raw] of bodies.entries()) {
    const type = raw[4], buf = raw.slice(), body = buf.subarray(5);
    const result = p.decodeScreenVideoMessage(type, body);
    assert.deepEqual(result, local[i]);
    buf.fill(99); await drain();
    const hit = projectedVideoBody(type, raw.subarray(5), type === 3, p.frameScreenVideoMessage, fail);
    assert.deepEqual(hit, local[i]);
    hit.frame?.sample.fill(16); hit.format?.parameterSets[0].fill(12);
    assert.deepEqual(p.decodeScreenVideoMessage(type, raw.subarray(5)), local[i]);
  }
  assert.equal(calls, 3);
  const changed = bodies[1].slice(); changed[changed.length - 1]++;
  assert.notDeepEqual(p.decodeScreenVideoMessage(3, changed.subarray(5)), local[1]); await drain();
  assert.equal(calls, 4);
  for (let i = 6; i < 70; i++) {
    const sample = p.encodeFrameMessage({ ...frame, number: i });
    assert.equal(p.decodeScreenVideoMessage(3, sample.subarray(5)).frame.number, i);
    assert.equal(p.encodeReceiverReport({ ...report, lastFrame: i }).length, 30);
    await drain();
  }
  assert.equal(calls, 5);
});

test('malformed, trailing, oversized, unsafe and non-binary messages preserve TS results and exceptions', async t => {
  reset(); t.after(reset);
  const large = new Uint8Array(p.SCREEN_VIDEO_MAX_MESSAGE_BYTES);
  const unsafe = new Uint8Array(13); unsafe[4] = 255;
  const inputs = [[2, Uint8Array.of(0, 5)], [17, new Uint8Array(26)], [3, unsafe], [3, large],
    [99, Uint8Array.of(4)], [4, new TextEncoder().encode('{"last":3.5}')], [6, Uint8Array.of(2)]];
  const local = inputs.map(args => p.decodeScreenVideoMessage(...args));
  let calls = 0;
  bindScreenVideoCore(async () => { calls++; return ''; });
  for (const [i, args] of inputs.entries()) {
    assert.deepEqual(p.decodeScreenVideoMessage(...args), local[i]); await drain();
  }
  for (const type of [2, 3, 17]) {
    assert.throws(() => p.decodeScreenVideoMessage(type, Uint8Array.of(1)), p.ScreenVideoWireError);
  }
  assert.equal(calls, 0);
});

test('archive decisions never replace paging, manager, placeholder, legacy aliases or unlisted permission rules', async t => {
  reset(); t.after(reset);
  const calls = [];
  bindSessionInfoCore(async raw => { calls.push(raw); return hostSessionInfo(raw); });
  for (const [data, found] of [[row, true], [{ ...row, deleted: true }, false], [{ ...row, session_id: 'x' }, false],
    [{ ...row, machine_id: 'x', deleted: true }, false]]) {
    const source = { ...page, sessions: [data] };
    assert.equal(await detail(source), found ? data : undefined); await drain();
    assert.equal(projectedArchiveMatch('m', 's', data, fail), found);
    assert.equal(await detail(source, { ...query, exact: false }), found ? data : undefined);
  }
  assert.equal(calls.length, 4);
  for (const change of [{ manager: 'other' }, { waiting: false }, { waiting: true }]) {
    assert.equal(await detail({ ...page, sessions: [{ ...row, ...change }] }), undefined);
  }
  for (const change of [{ assistant: true }, { archived: false, status: 'offline' }, { status: 'deleted' },
    { machine_id: null, machine: 'm' }, { session_id: undefined, id: 's' }]) {
    const local = { ...row, ...change };
    assert.equal(await detail({ ...page, sessions: [local] }), local); await drain();
  }
  for (const change of [{ total: 2 }, { has_more: true }, { revision: '' }, { remove: ['x'] }]) {
    assert.equal(await detail({ ...page, ...change }), undefined);
  }
  assert.equal(await readSessionDetail(query, () => false, fail), undefined);
  const error = { status: 404, rawBody: '{"code":"session_hidden"}' };
  let fetches = 0;
  await assert.rejects(readSessionDetail(query, () => true, async () => { fetches++; throw error; }), e => e === error);
  assert.equal(fetches, 1);
  assert.equal(calls.length, 4);
});

test('malformed binary results, stale sample echoes and partial tier ladders never warm the cache', async t => {
  reset(); t.after(reset);
  const frame = p.encodeFrameMessage({ number: 12, captureMicros: 10, flags: 1, sample: Uint8Array.of(8) });
  const cases = [frame, p.encodeFormatMessage({ parameterSets: [Uint8Array.of(4, 2)] }), p.encodeReceiverReport(report)];
  const replacements = [['"08"', '"09"'], ['"0402"', '"0403"'], ['"flags":255', '"flags":0']];
  const expected = p.buildScreenVideoTierLadder(...ladder);
  let called = 0;
  bindScreenTierLadderCore(async input => hostScreenTierLadder(input).replace(/,\{[^{}]+\}\]$/, ']'));
  assert.deepEqual(p.buildScreenVideoTierLadder(...ladder), expected); await drain();
  projectedTierLadder(...ladder, () => { called++; return expected; });
  for (const [i, input] of cases.entries()) {
    const type = input[4], body = input.subarray(5);
    bindScreenVideoCore(async raw => hostScreenVideo(raw).replace(...replacements[i]));
    const first = p.decodeScreenVideoMessage(type, body); await drain();
    const next = projectedVideoBody(type, body, type === 3, p.frameScreenVideoMessage, () => { called++; return first; });
    assert.deepEqual(next, first);
  }
  assert.equal(called, 4);
});

test('bad responses, task failures, clear and rebind cannot supply even a well-shaped stale answer', async t => {
  reset(); t.after(reset);
  const local = read();
  for (const corrupt of [() => '', () => '{', () => { throw Error(); }, () => 'x'.repeat(65537),
    raw => raw.replace('"fps":60', '"fps":59').replace('"frame_hex":"0', '"frame_hex":"1').replace('"session_id":"s"', '"session_id":"t"'),
    raw => raw.replace('{', '{"extra":0,'), raw => raw.replace('{', '{"outcome":"deleted",')]) {
    bind(async (fn, raw) => corrupt(fn(raw)));
    assert.deepEqual(read(), local); assert.equal(await detail(), row); await drain();
    let fallbacks = 0;
    const values = [...local, true];
    assert.deepEqual(probes(() => values[fallbacks++]), values);
    assert.equal(fallbacks, 3); await drain();
  }
  for (const invalidate of [clearCoreProjectionCaches, () => bind(async () => '')]) {
    const pending = [];
    bind((fn, raw) => new Promise(resolve => pending.push(() => resolve(fn(raw)))));
    assert.deepEqual(read(), local); assert.equal(await detail(), row); assert.equal(pending.length, 3);
    invalidate(); pending.forEach(f => f()); await drain();
    let fallbacks = 0;
    const values = [...local, true];
    assert.deepEqual(probes(() => values[fallbacks++]), values);
    assert.equal(fallbacks, 3);
  }
  reset();
  for (const key of Object.keys(hooks)) Object.defineProperty(native, key, { configurable: true, get() { throw Error(); } });
  assert.deepEqual(registerNativeCoreProjections(), []);
  assert.deepEqual(read(), local); assert.equal(await detail(), row);
});
