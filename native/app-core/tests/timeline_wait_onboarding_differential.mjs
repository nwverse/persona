// Opt-in reader differential. Only the requests cross into the Go test overlays; no fixture answers.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { json } from 'node:stream/consumers';

const root = realpathSync(new URL('../../../', import.meta.url));
const input = await json(process.stdin);
const dir = mkdtempSync(join(realpathSync(tmpdir()), 'timeline-wait-setup-'));
try {
  const packages = [['views', 'timeline_highlights'], ['todo/projection', 'todo_wait'], ['onboarding', 'onboarding']];
  const overlay = join(dir, 'overlay.json');
  const Replace = Object.fromEntries(packages.map(([pkg, name]) => [
    join(root, `server/internal/assistant/${pkg}/native_${name}_test.go`),
    join(root, `native/app-core/tests/${name}_go_test.go`),
  ]));
  writeFileSync(overlay, JSON.stringify({ Replace }));
  for (const key of ['timeline', 'waits', 'traces']) writeFileSync(join(dir, key + '.json'), JSON.stringify(input[key]));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNative(Timeline|Wait|Setup)Replay$',
    ...packages.map(([pkg]) => './internal/assistant/' + pkg)], {
    cwd: root, env: { ...process.env, PERSONA_PROJECTION_DIR: dir }, stdio: ['ignore', 2, 2], timeout: 600000,
  });
  const results = key => JSON.parse(readFileSync(join(dir, key + '-results.json'), 'utf8'));
  const timeline = results('timeline');
  const waits = results('wait');
  const traces = results('setup');
  assert.equal(timeline.length, input.timeline.length);
  assert.equal(waits.length, input.waits.length);
  assert.equal(traces.length, input.traces.length);
  const { normalizeHighlightOrigin, classifyItemsTimelineHighlights, applyStarSeqOverlay } =
    await import('../../../harmony/entry/src/main/ets/core/TimelineHighlights.ts');
  const { rowSummary, detailLines } = await import('../../../harmony/entry/src/main/ets/core/TodoWaitText.ts');
  const harmony = [];
  for (const [i, row] of input.timeline.entries()) {
    // Only the origin spelling differs at the display boundary. Compare every mark and identity unchanged.
    const display = pos => pos.origin ? { ...pos, origin: normalizeHighlightOrigin(pos.origin) } : pos;
    timeline[i].inputs = timeline[i].inputs.map(display);
    const read = row.items ? classifyItemsTimelineHighlights(row.items, row.pending_tool_use_ids, row.starred_item_ids)
      : applyStarSeqOverlay(row.inputs, row.stars);
    harmony.push({ inputs: read.map(display) });
  }
  // HarmonyOS renders a manager-projected wait, never computes the filing. Exercise both readers
  // independently on Rust output and Go output. JSON equality is checked again by the Rust caller.
  for (const [i, expected] of waits.entries()) {
    const now = Date.parse(input.waits[i].now);
    const actual = input.nativeWaits[i];
    assert.deepEqual(actual, expected, `wait ${i}`);
    if (expected === null) continue;
    for (const locale of ['en', 'zh-Hans', 'ja']) {
      for (const read of [rowSummary, detailLines]) {
        assert.deepEqual(read(actual, now, undefined, locale), read(expected, now, undefined, locale),
          `HarmonyOS ${locale}: ${read.name} ${i}`);
      }
    }
  }
  process.stdout.write(JSON.stringify({ timeline, harmony, waits, traces }));
} finally {
  rmSync(dir, { recursive: true, force: true });
}
