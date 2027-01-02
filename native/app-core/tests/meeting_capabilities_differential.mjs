// Opt-in comparison with the real Go readers, using test overlays instead of server or extension changes.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const read = file => JSON.parse(readFileSync(file, 'utf8'));
const cases = name => read(join(root, 'spec/fixtures', name, 'cases.json')).cases;

function reference(dir, name, input, module, pkg, method) {
  const overlay = join(dir, `${name}-overlay.json`);
  const source = join(root, `native/app-core/tests/${name}_go_test.go`);
  writeFileSync(join(dir, `${name}.json`), JSON.stringify(input), { mode: 0o600 });
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, module, pkg, `native_${name}_test.go`)]: source,
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', module, 'test',
    '-count=1', `-overlay=${overlay}`, '-run', `^${method}$`, `./${pkg}`], {
    cwd: root, stdio: 'inherit', env: { ...process.env, PERSONA_REPLAY_DIR: dir },
  });
  return read(join(dir, `${name}.out`));
}

function* echoes() {
  for (const row of cases('meeting-echo')) yield row.input;
  const texts = [
    '', ' ', '…！？', '好', '好的', '今天开会', '今天，开会！', '这是ＡＢＣ１２３', '这是abc 123', '第４版', '第4版',
    'ｶﾞｯﾂ', 'ガッツ', 'ﾃｽﾄ', 'テスト', '会議ﾒﾓ', '会議メモ', 'Café', 'CAFÉ', 'cafe', 'café①', 'Café1',
    'Σ', 'σ', 'ς', 'İ', 'i', 'ﬁ', 'FI', 'ẞ', 'ss', '𐐀', '𐐨', '1️⃣', '١', '1', 'Ⅳ', 'iv', 'ᛮ', '🎙️',
    'á', 'a׈́', 'a', 'ạ́', 'a' + '̖'.repeat(30) + '́',
    '\u{323b0}', '\u{11de0}', '₝', '\u{16ff4}', 'Friday', 'Fri, May', 'Fr. Kay', 'aba', 'ababababcd',
    'abcdeeeee', 'abcd', 'abcdefefef', 'hello世界', 'HELLO，世界！',
  ];
  for (const text of texts) for (const spoken of texts) {
    const line = { start: 2, end: 1, text };
    const span = { start: 2.5, end: 4, text: spoken };
    const outside = { start: 2.5000000000000004, end: 4, text };
    yield { line, spans: [span] };
    yield { line, spans: [outside, span] };
    yield { line, spans: [span, outside] };
  }
  // Probe every direction, zero-length intervals, overflow in length and adjacent doubles around 0.5.
  const times = [-Number.MAX_VALUE, -1, -Number.MIN_VALUE, 0, Number.MIN_VALUE, 0.49999999999999994,
    0.5, 0.5000000000000001, 1, 1.5, 2, Number.MAX_VALUE];
  for (const start of times) for (const end of times) {
    const line = { start, end, text: 'Friday' };
    for (const a of times) for (const b of times) {
      const span = { start: a, end: b };
      yield { line, spans: [span] };
      yield { line, spans: [{ ...span, text: '' }] };
      yield { line, spans: [{ ...span, text: 'Fri, May' }] };
    }
  }
  const alphabet = 'abcdefghijklmnopqrstuvwxyz';
  for (let total = 1; total < alphabet.length; ++total) for (let found = 0; found <= total; ++found) {
    const line = { start: 0, end: 1, text: alphabet.slice(0, total + 1) };
    const span = { start: 0, end: 1, text: alphabet.slice(0, found + 1) };
    yield { line, spans: [span] };
    yield { line, spans: [span, { ...span, text: line.text.slice(found) }] };
  }
}

test('native replays match echo.IsEcho, capturelive.problemOf and capabilitymatrix.Build', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'meeting-replay-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const echo = [...echoes()];
  const problems = cases('meeting-transcription-problems');
  const codes = problems.filter(row => 'extension_code' in row).map(row => row.extension_code);
  assert.equal(codes.length, 7);
  codes.push('', 'no_interim', 'Upstream_busy', 'upstream_busy ', 'new\0code', 'future');
  const expected = reference(dir, 'meeting', { echo, codes }, 'extensions/recording',
    'internal/recording/capturelive', 'TestNativeMeetingReference');
  assert.equal(expected.Echo.length, echo.length);
  assert.equal(expected.Problems.length, codes.length);
  const fields = ['model_configured', 'launcher_installed', 'hub_online', 'push_enabled', 'channel_connected', 'work_queued'];
  const snapshots = Array.from({ length: 64 }, (_, mask) =>
    Object.fromEntries(fields.map((key, i) => [key, Boolean(mask & (1 << i))])));
  const matrices = reference(dir, 'capabilities', snapshots, 'server', 'internal/assistant/capabilitymatrix',
    'TestNativeCapabilitiesReference');
  assert.equal(matrices.length, 64);
  const host = startCore();
  t.after(() => host.kill());
  for (const [i, input] of echo.entries()) {
    assert.deepEqual(await host.projection('meeting_echo', input), { echo: expected.Echo[i] }, `echo ${i}: ${JSON.stringify(input)}`);
  }
  console.log(`echo.IsEcho: ${echo.length} matched (${expected.Echo.filter(Boolean).length} positive)`);
  const kinds = new Map(problems.map(row => [row.problem, row.kind]));
  for (const [i, extension_code] of codes.entries()) {
    const problem = expected.Problems[i];
    assert.deepEqual(await host.projection('meeting_transcription_problems', { extension_code }),
      { problem, kind: kinds.get(problem) }, `job ${i}`);
  }
  for (const { name, problem, kind } of problems) {
    assert.deepEqual(await host.projection('meeting_transcription_problems', { problem }), { problem, kind }, name);
  }
  console.log(`capturelive.problemOf: ${codes.length} matched; display kinds: ${problems.length} matched`);
  for (const [i, input] of snapshots.entries()) {
    assert.deepEqual(await host.projection('capability_matrix', input), matrices[i], `snapshot ${i}`);
  }
  console.log('capabilitymatrix.Build: 64/64 matched');
  await host.end();
});
