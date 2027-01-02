// Opt-in comparison with the node's wire helpers, Go's resolution fixture reader
// and the actual browser parser/encoder. No transport, UI or running server.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { globSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, relative } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const read = file => JSON.parse(readFileSync(file, 'utf8'));
const hex = data => Buffer.from(data).toString('hex');
const bytes = hex => Buffer.from(hex, 'hex');
function unique(pattern) {
  const files = globSync(pattern, { cwd: root });
  assert.equal(files.length, 1, pattern);
  return join(root, files[0]);
}

function goReference(frames, dir) {
  const pkg = dirname(unique('server/internal/modules/*/screenlink/wire.go'));
  const overlay = join(dir, 'overlay.json');
  const tests = join(root, 'native/app-core/tests');
  writeFileSync(join(dir, 'link.json'), JSON.stringify(frames), { mode: 0o600 });
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(pkg, 'native_link_test.go')]: join(tests, 'screen_link_go_test.go'),
    [join(root, 'server/internal/proto/native_policy_test.go')]: join(tests, 'approval_policy_go_test.go'),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', `-overlay=${overlay}`, '-run',
    '^Test(NativeLinkReference|NativeApprovalReference|ResolutionFixtures|TheWireMatchesTheSharedCases|CloseConfirmationWire)$',
    './internal/proto', `./${relative(join(root, 'server'), pkg)}`], {
    cwd: root, stdio: 'inherit', timeout: 600000, env: { ...process.env, PERSONA_FRAME_TRACE: dir },
  });
  return { links: read(join(dir, 'reference.json')), policies: read(join(dir, 'approval.json')) };
}

// Reproducible, safe-integer inputs for both JS and Go's float64 fixture adapter.
let seed = 53038;
function random(n) {
  seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
  return Math.floor(seed / 2 ** 32 * n);
}
const pick = values => values[random(values.length)];
const payload = n => Uint8Array.from({ length: n }, () => random(256));
const small = () => pick([0, 1, 255, 65535, 2 ** 32 - 1, random(2 ** 32)]);
const large = () => pick([0, 1, 2 ** 32 - 1, 2 ** 32, 2 ** 48 + random(65536), Number.MAX_SAFE_INTEGER]);
const fraction = () => (1 + random(1000)) / 781;

async function checkApproval(host, policies) {
  const source = new Map(['ios_current', 'unified'].flatMap(name =>
    read(join(root, `spec/fixtures/approval/${name}.json`)).cases.map(row => [row.name, row])));
  assert.equal(policies.length, 80);
  assert.equal(source.size, 80);
  const seen = new Set();
  // The Go source validates a finite table, not a live platform evaluator.
  // Exhaust it first, then vary member order, escapes, whitespace and lock state.
  for (let i = 0; i < 4096; i++) {
    const row = policies[i] ?? pick(policies);
    const { profile, entry, kind, locked } = row.input;
    const members = Object.entries({ profile, entry, kind, locked });
    for (let k = members.length - 1; k > 0; --k) {
      const j = random(k + 1);
      [members[k], members[j]] = [members[j], members[k]];
    }
    const input = JSON.stringify(Object.fromEntries(members), null, random(4)).replaceAll('_', i % 2 ? '\\u005f' : '_');
    const actual = await host.projectionJSON(`{"kind":"approval_policy","input":${input}}`);
    const fromGo = row.expected.actions.map(({ id, mode, authentication, requires_unlock, available_now }) =>
      ({ id, ...(mode ? { mode } : {}), authentication, requires_unlock, available_now }));
    const fields = actual.actions.map(({ id, mode, authentication, requires_unlock, available_now }) =>
      ({ id, ...(mode ? { mode } : {}), authentication, requires_unlock, available_now }));
    assert.deepEqual(fields, fromGo, row.name);
    assert.deepEqual(actual, source.get(row.name).expected, row.name);
    seen.add(row.name);
  }
  assert.equal(seen.size, source.size);
  console.log('approval: 80 unique Go cells, 4096 requests, all fields match');
}

function linkFrames() {
  function integer(n, size) {
    const b = Buffer.alloc(size);
    if (size === 8) b.writeBigUInt64BE(BigInt(n)); else b.writeUInt32BE(n);
    return b;
  }
  const entry = ch => Buffer.concat([Buffer.of(ch), integer(large(), 8)]);
  const wire = (type, ...parts) => {
    const body = Buffer.concat([Buffer.of(type), ...parts]);
    return hex(Buffer.concat([integer(body.length, 4), body]));
  };
  const frames = ['00000000', '00100001', '000000', '0000000906ff', wire(3, Buffer.of(123)), wire(4, Buffer.of(123))];
  for (const type of [8, 9]) frames.push(wire(type, entry(0)), wire(type, entry(2), entry(2)), wire(type, Buffer.of(1)));
  for (const type of [1, 2, 10, 11, 14]) {
    for (let n = 0; n < 9; n++) frames.push(wire(type, payload(n)));
  }
  for (const [type, size] of [[6, 8], [7, 16]]) {
    for (let n = 0; n < size; n++) frames.push(wire(type, payload(n)));
  }
  frames.push(wire(8, ...Array.from({ length: 255 }, (_, n) => entry(255 - n))));
  for (let i = 0; i < 4096; i++) {
    const ch = 1 + random(255);
    const type = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 14, 15 + random(241)][i % 13];
    switch (type) {
      case 1: frames.push(wire(type, entry(ch), payload(random(256)))); break;
      case 2: case 10: case 11: case 14: frames.push(wire(type, entry(ch))); break;
      case 3: {
        const paths = { version: 1, token: `t${i}`, cert: pick(['', 'cert', undefined]),
          port: pick([0, 65535, undefined]), udp: random(2), candidates: random(2) ? [] :
            [{ kind: 'lan', addr: 'example', prefix: pick([0, 24, undefined]) }], future: 1 };
        frames.push(wire(type, Buffer.from(JSON.stringify(paths)))); break;
      }
      case 4: frames.push(wire(type, Buffer.from(JSON.stringify({ token: `t${i}` })))); break;
      case 5: frames.push(wire(type)); break;
      case 6: frames.push(wire(type, integer(large(), 8))); break;
      case 7: frames.push(wire(type, integer(large(), 8), integer(small(), 4), integer(small(), 4))); break;
      case 8: case 9: frames.push(wire(type, ...Array.from({ length: random(9) }, (_, n) => entry(1 + (ch + n) % 255)))); break;
      default: frames.push(wire(type, payload(random(32))));
    }
  }
  return frames;
}

async function checkLinks(host, frames, reference) {
  const project = input => host.projection('screen_link', input);
  assert.equal(reference.length, frames.length);
  let rejected = 0;
  for (const [i, { decoded, encoded }] of reference.entries()) {
    const frame_hex = frames[i];
    if (!decoded) {
      await assert.rejects(project({ frame_hex }), /screen_link:/);
      rejected++;
      continue;
    }
    assert.deepEqual(await project({ frame_hex }), decoded, `link ${i}`);
    const message = decoded.type === 'unknown' ? { ...decoded, body_hex: frame_hex.slice(10) } : decoded;
    const output = await project({ encode: message });
    if (['paths', 'attach'].includes(decoded.type)) {
      assert.equal(output.frame_hex.slice(8, 10), encoded.slice(8, 10));
      assert.deepEqual(JSON.parse(bytes(output.frame_hex.slice(10))), JSON.parse(bytes(encoded.slice(10))));
      assert.deepEqual(await project(output), decoded);
    } else {
      assert.equal(output.frame_hex, encoded, `link encoding ${i}`);
    }
  }
  assert.equal(rejected, 81);
  console.log(`link: ${reference.length} Go comparisons, including ${rejected} refusals`);
}

function videoMessage(i) {
  const optional = value => random(2) ? value : undefined;
  const path = { kind: 'relay', via: 'wifi', min_rtt_ms: optional(fraction()) };
  const size = { width: random(4000), height: random(3000) };
  const band = { min_kbps: random(2000), max_kbps: 2000 + random(8000), fps: random(121), scale: optional(fraction()) };
  const codecs = ['h264', 'hevc'];
  switch (i % 13) {
    case 0: return { type: 'hello', version: 1, display: random(8), codec: pick(codecs), ...size,
      features: optional(['tiers']), rect: optional([-1, 0, size.width, size.height]), pixels: optional([4, 2]) };
    case 1: return { type: 'format', parameter_sets: Array.from({ length: random(6) }, () => payload(random(100))) };
    case 2: return { type: 'frame', number: small(), capture_micros: large(), flags: random(256), sample: payload(random(500)) };
    case 3: return { type: 'heartbeat', last: small() };
    case 4: return { type: 'paused', reason: pick(['locked', 'idle', 'busy', '📷']) };
    case 5: return { type: 'resumed' };
    case 6: return { type: 'timing', fps: band.fps, kbps: small(), capture_ms: optional(fraction()),
      encode_ms: fraction(), blocked_ms: optional(0), network_ms: optional(fraction()), pending: random(3), skipped: small() };
    case 7: return { type: 'encoding', ...size, ...band };
    case 8: return { type: 'start', max_size: small(), codecs, ...band, display: optional(1) };
    case 9: return { type: 'report', last_frame: small(), capture_micros: large(), arrival_micros: large(),
      bytes_since_last: small(), flags: random(256) };
    case 10: return { type: 'keyframe' };
    case 11: return { type: 'update', ...band, path: optional(path), paused: optional(false), codecs: optional(codecs) };
    default: return { type: 'unknown', code: 20 + random(236), body: payload(random(80)) };
  }
}

async function checkVideo(host) {
  const web = await import(pathToFileURL(unique('web/src/modules/*/video-wire.ts')));
  const project = input => host.projection('screen_video', input);
  function decode(wire) {
    const parser = new web.VideoParser();
    const at = random(wire.length);
    const raw = [...parser.push(wire.subarray(0, at)), ...parser.push(wire.subarray(at))];
    assert.equal(raw.length, 1);
    assert.equal(parser.pendingBytes, 0);
    const { type, body } = raw[0];
    const m = web.decode(type, body);
    switch (m.type) {
      case 'frame': return { type: m.type, number: m.number, capture_micros: m.capture_micros,
        flags: m.flags, sample_hex: hex(m.sample) };
      case 'format': return { type: m.type, parameter_sets_hex: m.parameter_sets.map(hex) };
      case 'unknown': return { type: m.type, code: m.code, body_hex: hex(m.body) };
      default: return m;
    }
  }
  const count = 5200;
  for (let i = 0; i < count; i++) {
    const wire = web.encode(videoMessage(i));
    const expected = decode(wire);
    assert.deepEqual(await project({ frame_hex: hex(wire) }), expected, `video ${i}`);
    const result = await project({ encode: expected });
    if (['format', 'frame', 'report', 'keyframe', 'resumed', 'unknown'].includes(expected.type)) {
      assert.equal(result.frame_hex, hex(wire), `video encoding ${i}`);
    }
    assert.deepEqual(decode(bytes(result.frame_hex)), expected, `video round trip ${i}`);
  }
  let refusals = 0;
  for (const input of ['00000000', '00400001', 'ffffffff', '00000002017b', '00000003015b5d', '000000020201',
    '0000000402010001', '000000020300', '0000000111']) {
    assert.throws(() => decode(bytes(input)), web.VideoWireError);
    await assert.rejects(project({ frame_hex: input }), /screen_video:/);
    refusals++;
  }
  // A streaming parser buffers a partial message; a single-frame replay refuses it.
  for (let i = 0; i < 256; i++) {
    const wire = web.encode(videoMessage(i));
    const part = wire.subarray(0, random(wire.length));
    const parser = new web.VideoParser();
    assert.deepEqual(parser.push(part), []);
    assert.equal(parser.pendingBytes, part.length);
    await assert.rejects(project({ frame_hex: hex(part) }), /screen_video:/);
    refusals++;
  }
  console.log(`video: ${count} Web comparisons, ${refusals} errors or incomplete frames`);
}

test('native approval and frame replay against real readers (seed 53038)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'frame-reference-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const frames = linkFrames();
  const { links, policies } = goReference(frames, dir);
  const host = startCore();
  t.after(() => host.kill());
  await checkApproval(host, policies);
  await checkLinks(host, frames, links);
  await checkVideo(host);
  await host.end();
});
