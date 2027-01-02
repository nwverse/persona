// Opt-in offline comparison. Load the Web sources themselves, including their relative
// imports, without transpiling a copy, rewriting fixtures or starting a dev server.
import assert from 'node:assert/strict';
import { globSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { dirname, join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { assertTierResult, tierCases } from './screen_tiers_cases.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const sources = globSync('web/src/modules/*/tiers/policy.ts', { cwd: root });
assert.equal(sources.length, 1);
const web = pathToFileURL(dirname(join(root, sources[0])) + '/');
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.startsWith(web.href) && ['./capture-plan', './ladder', './signals'].includes(specifier)) {
      return next(specifier + '.ts', context);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.startsWith(web.href) || !url.endsWith('.ts')) return next(url, context);
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
  },
});
const { makeLadder } = await import(new URL('ladder.ts', web));
const { ReceiverSignals } = await import(new URL('signals.ts', web));
const { TierPolicy } = await import(new URL('policy.ts', web));
hooks.deregister();

function measure({ steps }) {
  const receiver = new ReceiverSignals();
  const takes = [];
  for (const step of steps) {
    if (step.frame) {
      const f = step.frame;
      receiver.frame(f.capture, f.arrival, f.firstByte, f.bytes, f.refinement, f.keyframe, f.fps);
    } else if (step.decoded) receiver.decoded(step.decoded.ms, step.decoded.at);
    else if (step.shown) receiver.shown(step.shown.replaced, step.shown.at);
    else if (step.pathChanged) receiver.pathChanged();
    else takes.push(receiver.take(step.take.now));
  }
  return takes;
}

const change = c => c && { ...c.tier, index: c.index, reason: c.reason, targetKbps: c.targetKbps };
function decide({ init, steps }) {
  const policy = new TierPolicy(init);
  const start = change(policy.last);
  const changes = [];
  for (const step of steps) {
    if (step.helper) policy.helper(step.helper);
    else if (step.tick) changes.push(change(policy.tick(step.tick.signals, step.tick.now)));
    else if (step.path) changes.push(change(policy.path(step.path.to, step.path.now)));
    else if (step.setBias) changes.push(change(policy.setBias(step.setBias.bias, step.setBias.now)));
    else {
      const b = step.setBudget;
      changes.push(change(policy.setBudget(b.capKbps, b.maxFps, b.maxScale ?? null, b.now)));
    }
  }
  return { start, changes };
}

let seed = 53105;
function random(n) {
  seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
  return Math.floor(seed / 2 ** 32 * n);
}
const pick = values => values[random(values.length)];
const bias = () => pick(['auto', 'sharper', 'smoother']);
const maxFps = () => pick([-1, 0, 1, 14, 15, 16, 24, 29, 30, 31, 59, 60, 90, random(72)]);
const cap = () => pick([-1, 0, 1, 199, 200, 201, 1500, 12000, 49999, 50000, 50001, random(25000)]);
const scale = () => pick([null, null, 0, 0.25, 0.999999998, 0.999999999, 1, 1.25, 1.5, 2, 4, random(2000) / 1000]);
function display() {
  const points = pick([[0, 0], [1, 1], [825, 250], [1512, 982], [907, 1401], [random(4200), random(3000)]]);
  const ratio = pick([1, 1.5, 2, 3]);
  const pixels = pick([points, points.map(n => Math.round(n * ratio)), [random(8193), random(6145)]]);
  return { points, pixels, maxSize: pick([-1, 0, 1, 99, 720, 2556, 2869, random(8192)]) };
}

function ladder() {
  return { ...display(), bias: bias(), capKbps: cap(), maxFps: maxFps(), codec: pick(['hevc', 'h264', 'HEVC', 'H264']) };
}

function receiverTimeline(i) {
  const steps = [];
  let at = 20_000_000;
  // The first two traces distinguish the browser's rules from the device's independently of the fixtures.
  if (i === 0) {
    for (const [delta, span, keyframe] of [[0, 300000, true], [50000, 0, true], [83333, 0, false], [83334, 0, false]]) {
      steps.push({ frame: { arrival: at + delta, capture: at, firstByte: at + delta - span, bytes: 32000,
        refinement: false, keyframe, fps: 60 } }, { take: { now: at + delta } });
    }
  } else if (i === 1) {
    for (let n = 0; n < 300; n++) steps.push({ frame: { arrival: at, capture: at, firstByte: at - 5000,
      bytes: 32000 + n, refinement: true, keyframe: false, fps: 30 } });
    steps.push({ pathChanged: {} }, { take: { now: at } }, { take: { now: at } });
  } else {
    for (let n = 0; n < 48; n++) {
      at += pick([-1, 0, 0, 5000, 16666, 16667, 25000, 50000, 100000, 200000, random(90001)]);
      const draw = random(20);
      if (draw === 0) steps.push({ pathChanged: {} });
      else if (draw < 3) steps.push({ decoded: { at, ms: random(8000) / 137 } });
      else if (draw < 5) steps.push({ shown: { at, replaced: random(3) === 0 } });
      else if (draw < 8) steps.push({ take: { now: at } });
      else steps.push({ frame: {
        arrival: at, capture: at - pick([-4000, 0, 33333, 33334, 50000, 50001, 150000, random(750000)]),
        firstByte: pick([null, at + 1, at, at - 4999, at - 5000, at - random(180000)]),
        bytes: pick([0, 1, 31999, 32000, 32001, random(400000)]), fps: maxFps(),
        refinement: random(8) === 0, keyframe: random(4) === 0,
      } });
    }
    for (const delta of [0, 250000, 500000, 500001, 750000, 750001, 1000000, 2000000, 2000001]) {
      steps.push({ take: { now: at + delta } });
    }
  }
  return { steps };
}

function route() {
  const rtt = () => pick([null, 0, 29.999999999999996, 30, 30.000000000000004, random(1000) / 17]);
  return { kind: pick(['lan', 'ipv6', 'tailscale', 'relay']), via: pick(['wired', 'wifi', 'cellular', 'other']),
    srttMs: rtt(), minRttMs: rtt() };
}
function budget() {
  return { maxFps: maxFps(), maxScale: scale(), capKbps: cap() };
}
function sample(calm) {
  const queue = () => pick([null, 0, 49.99999999999999, 50, 50.01, 150, 150.01, 400, 400.01, random(900)]);
  return {
    frames: pick([0, 1, 30]), queueP50Ms: calm ? 0 : queue(), queueP95Ms: calm ? 1 : queue(),
    queueLastMs: calm ? 0 : queue(), queueRising: random(4) === 0, queueFalling: random(4) === 0,
    deliveredKbps: pick([null, 0, 249.99, 250, 251, 1000, random(10000) / 3]),
    burstKbps: Array.from({ length: random(5) }, () => pick([299.99, 300, 300.01, 40000, random(50000) / 3])),
    lateShare: null, decodeP95Ms: calm ? 0 : pick([null, 25, 25.01, 50, 50.01, 125]),
    replacedShare: calm ? null : pick([null, 0, 1 / 3, 0.33333333333333337, 1]),
  };
}
function policyTimeline(i) {
  let now = 0;
  const init = { display: display(), bias: bias(), ...budget(), link: random(5) ? route() : null,
    remembered: pick([null, null, -1, 0, 1, 2, 3, 4, 7]), now };
  if (i % 2 === 0) Object.assign(init, { display: { points: [1512, 982], pixels: [3024, 1964], maxSize: 2868 },
    maxScale: null, maxFps: 60, capKbps: 12000 });
  const steps = [];
  for (let n = 0; n < 64; n++) {
    const draw = random(24);
    if (draw < 4) {
      steps.push({ helper: { kbps: pick([0, 100, 200, 12000, random(15000)]),
        targetKbps: pick([null, 200, 230, 5000, random(18000)]), skipped: pick([null, 0, 1, 5]) } });
      continue;
    }
    now += pick([0, 0.24999999999999997, 0.25, 0.25, 1, 1.25, 2, 3, 8, 10, 15, 16, 60, 120]);
    if (draw === 4) steps.push({ path: { to: route(), now } });
    else if (draw === 5) {
      const b = budget();
      // The production Web adapter normalizes an omitted maxScale to null.
      if (n % 4 === 0) delete b.maxScale;
      steps.push({ setBudget: { ...b, now } });
    } else if (draw === 6) steps.push({ setBias: { bias: bias(), now } });
    else steps.push({ tick: { signals: sample(n % 12 < 6), now } });
  }
  return { init, steps };
}

test('tier replays vs the actual Web readers (seed 53105)', async t => {
  const core = startCore();
  t.after(() => core.kill());
  const reasons = new Set();
  for (const [kind, fixtures, reference, generate, count] of [
    ['ladder', 13, makeLadder, ladder, 4096],
    ['signals', 14, measure, receiverTimeline, 2048],
    ['policy', 29, decide, policyTimeline, 2048],
  ]) {
    const project = input => core.projection(`screen_tier_${kind}`, input);
    for (const { input, expected, name } of tierCases(kind, fixtures)) {
      const webResult = reference(input);
      assertTierResult(webResult, expected, name);
      assert.deepEqual(await project(input), webResult, name);
    }
    let results = 0;
    for (let i = 0; i < count; i++) {
      const input = generate(i);
      const want = reference(input);
      const got = await project(input);
      assert.deepEqual(got, want, `${kind} sample ${i}`);
      if (kind === 'policy') {
        for (const c of [got.start, ...got.changes]) if (c) reasons.add(c.reason);
        results += 1 + got.changes.length;
      } else results += got.length;
    }
    console.log(`${kind}: ${fixtures} fixtures + ${count} generated requests (${results} generated results), exact Web match`);
  }
  assert.deepEqual([...reasons].sort(), ['choice', 'link_slowed', 'link_steady', 'network_changed', 'phone_behind', 'phone_warm', 'start']);
  await core.end();
});
