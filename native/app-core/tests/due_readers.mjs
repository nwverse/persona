// Only raw source rows and client inputs, never the fixture answers or Rust results.
import assert from 'node:assert/strict';
import { json } from 'node:stream/consumers';
import { computeDueGroups, projectDueBuckets, projectPersonalDueSections, projectFallbackDueBuckets,
  computeDueBoundaryWaitMs, PERSONAL_TODOS_DUE_KEYS } from '../../../harmony/entry/src/main/ets/core/TodoDueBuckets.ts';

const { due, join, fallback, wait } = await json(process.stdin);
const use = zone => { process.env.TZ = zone === 'Local' ? 'UTC' : zone; };
const result = {
  due_calendar: due.map(({ items, now, zone }) => {
    use(zone);
    const calendar = computeDueGroups(items, Date.parse(now), zone);
    if (zone === 'Local') {
      assert.equal(calendar.zone, Intl.DateTimeFormat().resolvedOptions().timeZone);
      calendar.zone = ''; // A machine-local calendar has no public owner zone.
    }
    return calendar;
  }),
  due_join: join.map(({ groups, items, narrowed }) => {
    const rows = groups.map(g => ({ key: g.key, totalCount: g.total_count, visibleCount: g.visible_count, todoIds: g.todo_ids }));
    const projection = projectDueBuckets(rows, PERSONAL_TODOS_DUE_KEYS, items, narrowed);
    const sections = projectPersonalDueSections(rows, items, narrowed);
    assert.deepEqual(sections.map(s => [s.key, s.titleKey, s.count, s.items.map(i => i.id)]),
      projection.buckets.map(b => [b.key, b.titleKey, b.displayCount, b.ids]));
    return projection;
  }),
  due_fallback: fallback.map(({ items, now_ms, tomorrow_ms, zone }) => {
    use(zone);
    const now = new Date(now_ms);
    assert.equal(new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1).getTime(), tomorrow_ms);
    return projectFallbackDueBuckets(items, now_ms);
  }),
  due_wait: wait.map(({ boundary_ms, now_ms, tried }) =>
    computeDueBoundaryWaitMs(boundary_ms === null ? undefined : new Date(boundary_ms).toISOString(), now_ms, tried) ?? null),
};
process.stdout.write(JSON.stringify(result));
