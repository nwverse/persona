// Opt-in live parity test. All readers receive only synthesized inputs, not the golden cases
// or one another's answers. Two test overlays call unexported hub and writer adapters in place.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const tests = join(root, 'native/app-core/tests');
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');
const seed = 0x53026;
let state = seed;
function roll(n) {
  state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
  return Math.floor((state / 2 ** 32) * n);
}
const pick = (...values) => values[roll(values.length)];
const many = (n, fn) => Array.from({ length: n }, (_, i) => fn(i));
const languages = ['en', 'zh-Hans', 'ja'];
const number = () => pick(0, 0.125, 1.5, 59.75, 60, 3600, 86399, 86400, roll(400000) / 4);
const odd = () => pick(null, -1, true, false, '0', '  ', {}, [], 0.25, 0, 2);

function speakerInput(i) {
  const n = 3 + roll(7);
  const ids = many(n, j => `s${j + 1}`);
  const roots = ids.slice(0, 2 + roll(n - 1));
  const owner = pick('', ...roots);
  const stats = Object.fromEntries(ids.map(id => [id, [pick(0, 10, 19.999999998, 19.9999999995, 20, 60, roll(100)), roll(15)]]));
  const people = ids.map((id, j) => roots.includes(id)
    ? { id, ...(roll(3) ? { name: `Name ${j}` } : {}), ...(owner === id ? { me: true } : {}) }
    : { id, merged_into: pick(...roots) });
  for (const p of people) {
    if (!p.merged_into && people.filter(q => (q.merged_into ?? q.id) === p.id)
      .reduce((sum, q) => sum + stats[q.id][0], 0) + 1e-9 < 20) p.minor = true;
  }
  const id = () => pick(...ids, 's100');
  if (i < 3000) {
    const claim = () => ({ speaker: pick(undefined, id(), id()), speaker_unsure: !!roll(2) });
    return { kind: 'display', input: { people, position: { ...claim(), who: pick(undefined, '  Name 0 ', 'Name 1', 'X', '🌱'),
      also: many(roll(9), claim) } } };
  }
  const operation = () => pick(
    { op: 'name', id: pick(...roots), name: pick('Name 0', ' Name 1 ', '  ', 'B', 'é'), me: !roll(3) },
    { op: 'merge', from: pick(...roots), into: id() }, { op: 'unmerge', id: id() },
    { op: 'name', id: id(), name: 'Name 0' }, { op: 'merge', from: id(), into: id() });
  const boundary = [[], [{ op: 'future' }], [{ op: 'name', id: 's0', name: 'A' }],
    ...['  ', '🌱'.repeat(100), '🌱'.repeat(101), 'D\r', '\nB', '　🌱 '].map(name => [{ op: 'name', id: 's1', name }]),
    [{ op: 'clear' }], [{ op: 'name', id: 's1', name: 'X' }, { op: 'clear' }],
    [{ op: 'merge', from: 's1', into: 's2' }, { op: 'unmerge', id: 's1' }]];
  const ops = i % 5 === 0 ? boundary[roll(boundary.length)] : many(1 + roll(3), operation);
  return { kind: 'edit', input: { next: n + 1, people, stats, edits: { name: 1 + roll(100), unmerge: 1 }, ops } };
}

function document(i) {
  const language = languages[i % 3];
  const line = () => ({ text: pick('Café *92%* 92% 🌱', 'x #42 -5% @A', 'A * B', '時刻 12:30', '结果 ** 2'),
    at: number(), photo: pick(undefined, 1, 2), strong: pick([], ['Café', '92%', '92%'], ['not here', '#42', '@A'],
      ['a', '', 'A', 'B'], ['*', '2'], ['12:30'], ['-5%', '#42'], ['x', ' #42']) });
  const position = () => ({ stance: pick('first *', ' next ', '投票', '一部'), at: number(), who: pick('A*', 'B', undefined) });
  const decisions = many(roll(4), () => ({ text: 'Do *', at: number() }));
  const debate = () => ({ question: 'A * B?', topic: pick(undefined, 'A', false), status: pick('open', 'settled', 'settled', 'later', 4),
    positions: [position(), { stance: '' }, position(), pick(null, position())], at: number(),
    outcome: { text: pick('Result*', '  ', 'Done'), at: number(), decision: pick(-1, 0, 1, decisions.length, 0.5, true) } });
  const m = { title: 'Review *', language, when: '2026-05-20 23:59', start: pick('2026-05-20T23:59:59.75+08:00',
      '2026-05-20T00:00:00+08:00', '2026-05-20T10:42:00+08:00'),
    where: pick('Home *', undefined), attendees: pick([], ['A*', 'B']), partial: !!roll(2),
    points: [{ text: 'First *', at: number(), who: 'A*', photo: 2 }], decisions,
    actions: many(roll(3), () => ({ what: 'Review*', who: pick('Team *', undefined), by: pick('Fri*', undefined),
      due_date: '2026-05-21', at: number(), photo: pick(undefined, 3) })),
    open: many(roll(3), () => ({ text: 'Next *', at: number() })), debates: pick(null, {}, [], [debate()],
      [null, { question: ' ' }, debate(), debate()], [debate(), debate(), debate()]) };
  if (i % 2) {
    const groups = 1 + roll(3);
    m.overview = { headline: pick('First *', undefined), conclusions: many(roll(4), line),
      groups: many(groups, g => ({ title: groups === 1 ? '' : `Group *${g}`, topics: many(1 + roll(2), () => ({
        title: 'Topic*', icon: pick('risk', 'design', 'quality', 'Metrics', 'future'),
        bullets: many(1 + roll(3), () => ({ ...line(), decision: !!roll(2), who: pick('Team *', undefined) })),
      })) })) };
  }
  return m;
}

// The mock predates shared materials. Keep its original corpus intact, then drive a separate
// matrix through the real Go wire/renderer and the two clients that retain material citations.
function materialDocument(i) {
  const m = document(i);
  const flags = Math.floor(i / 6);
  m.partial = !!(flags & 1);
  m.materials_truncated = !!(flags & 2);
  const title = pick('Spec [x]*', 'A \\[v2] **', '共有[資料] 📎', ' x* ', '[a] [b]');
  const url = 'https://example.com/a[b]*?doc=1&lang=en';
  const refs = [
    { n: 4, kind: 'image', title: 'Shot *', has_image: true },
    { n: 2, kind: 'doc', title, url, sharer: 'Team *', unreadable_reason: 'Hidden [x]*' },
    { n: 6, kind: 'link', url }, { n: 9, kind: 'file' },
  ];
  if (flags & 4) refs.push({ n: 2, title: 'New [title]*' }, { n: 2, url });
  if (flags & 8) refs.reverse();
  m.references = flags & 16 ? [] : refs;
  const ids = [2, 4, 6, 9, 42];
  m.points = [{ text: 'Point *', at: number(), photo: 3, artifact: 2 }];
  m.decisions = [{ text: 'Decide *', at: number(), artifact: pick(...ids) }];
  m.actions = [{ what: 'Follow up *', by: 'Soon*', who: 'B*', at: number(), artifact: 6 }];
  m.open = [{ text: 'Question', at: number(), photo: 1, artifact: 4 }];
  if (m.overview) {
    m.overview.conclusions = [{ text: 'Summary *', at: number(), artifact: 2, photo: 3 }];
    for (const group of m.overview.groups) for (const topic of group.topics) {
      topic.icon = pick('release', 'design', 'general');
      for (const [j, bullet] of topic.bullets.entries()) bullet.artifact = j === 0 ? 2 : pick(...ids);
    }
  }
  return m;
}

// The mock has no speaker timeline. Compare the Web view of the original rows with the
// writer's separately decoded claims, including IDs and supporter lines only the client keeps.
function attributedDocuments() {
  const docs = [];
  const card = { groups: [{ title: '', topics: [{ title: 'T', bullets: [{ text: 'Plan', at: 1 }] }] }] };
  const holders = [{}, { speaker: 's1' }, { speaker: 's2', speaker_unsure: true }, { speaker: 's01', speaker_unsure: true },
    { speaker: 's1234567890' }, { speaker: 's123456789', speaker_unsure: true }];
  const supporters = [undefined, [null, { at: -1 }, { at: 0 }], [{ at: 2, speaker: 's3', speaker_unsure: true }],
    [{ at: 4, speaker: 's4' }, { at: 5, speaker: 's4', speaker_unsure: false }],
    [{ speaker: 's4' }], [{ speaker: 's4', speaker_unsure: true }],
    [{ at: 1 }, { at: 2, speaker: 's01' }, { at: 3, speaker: 's4' }],
    [{ speaker: 's1' }, { at: 2, speaker: 's1234567890' }, { at: 0, speaker: 's3' }]];
  for (const language of languages) for (const overview of [undefined, card]) {
    for (const starred of [false, true]) for (const holder of holders) for (const also of supporters) {
      const suffix = starred ? '*' : '';
      docs.push({ title: `Review${suffix}`, language, when: 'Now', start: '2026-01-01T00:00:00Z', overview,
        points: [{ text: `P${suffix}`, who: `Team${suffix}`, at: 0 }],
        debates: [{ question: `Q${suffix}`, status: starred ? 'settled' : 'open', at: 1, positions: [
          { stance: `A${suffix}`, at: 1, who: `Fallback${suffix}`, ...holder, also }, { stance: `B${suffix}`, at: 2 },
        ] }] });
    }
  }
  return docs;
}

function malformed(i) {
  const m = document(i);
  const line = () => ({ text: pick('A é *🌱* 2', '  ', odd()), strong: pick([odd(), 'é', 'A', '*', '2'], odd()),
    at: odd(), photo: odd(), decision: odd(), who: pick(42, null, 'A') });
  const t = { title: pick('T', ' ', odd()), bullets: [line(), false, line(), null], icon: pick('schedule', 2, 'future') };
  m.overview = { headline: odd(), conclusions: [null, line()], groups: [false, { topics: null }, { title: 7,
    topics: [null, t, { title: 'T', bullets: [line(), { text: 'A', at: -1 }] }] }] };
  m.debates = [null, false, { question: 'Q', status: pick('settled', 'open', 'future', null), topic: odd(), at: odd(),
    extra: true, positions: [{ stance: 'A', at: odd(), who: odd() }, null, { stance: pick('B', ' ', 4), at: odd() }],
    outcome: { text: pick('  ', 'Done', false), at: odd(), decision: odd(), future: 1 } }];
  return m;
}

function oracle(dir, module, pkg, file, run) {
  const overlay = join(dir, `${file}.json`);
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, module, pkg, 'native_meeting_test.go')]: join(tests, `${file}_go_test.go`),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', module, 'test',
    '-count=1', `-overlay=${overlay}`, `-run=^${run}$`, './' + pkg], { cwd: root, stdio: 'inherit', timeout: 600000,
    env: { ...process.env, PERSONA_MEETING_TEST_DIR: dir } });
}

// Wire optionals are omitted on Go/Web, explicit null in the client fixture. Unknown status
// is retained for forward compatibility on the hub and has no display word on either client.
function debates(rows = []) {
  return rows.map(d => ({ question: d.question, topic: d.topic ?? null, at: d.at ?? null,
    status: ['open', 'settled'].includes(d.status) ? d.status : null,
    positions: d.positions.map(p => ({ stance: p.stance, who: p.who ?? null, at: p.at ?? null })),
    outcome: d.outcome ? { text: d.outcome.text, at: d.outcome.at ?? null, decision: d.outcome.decision ?? null } : null }));
}

// The display coalesces neighboring runs of the same weight. First compare the raw Web
// and mock spans to each other; independently compare the complete, uncoalesced Markdown.
function runs(parts) {
  const out = [];
  for (const p of parts) {
    if (out.at(-1)?.bold === p.bold) out.at(-1).text += p.text;
    else out.push({ ...p });
  }
  return out;
}

function cardView(card, segments) {
  if (!card) return null;
  const cited = row => ({ segments: segments(row), at: row.at ?? null, photo: row.photo ?? null,
    ...(row.artifact === undefined ? {} : { artifact: row.artifact }) });
  return { headline: card.headline ?? null, conclusions: card.conclusions.map(cited),
    groups: card.groups.map(g => ({ title: g.title, topics: g.topics.map(t => ({ title: t.title, icon: t.icon,
      bullets: t.bullets.map(b => ({ ...cited(b), decision: b.decision, who: b.who ?? null })) })) })) };
}

test('seeded live meeting differential', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'meeting-replay-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const speakers = many(7000, speakerInput);
  const docs = many(2400, document);
  const invalid = many(2000, malformed);
  const materials = many(6 * 32 * 8, materialDocument);
  const attributed = attributedDocuments();
  const put = (name, input) => writeFileSync(join(dir, name), JSON.stringify(input));
  const read = name => JSON.parse(readFileSync(join(dir, name), 'utf8'));
  put('speakers.json', speakers);
  put('documents.json', docs);
  put('materials.json', materials.concat(attributed));
  put('malformed.json', invalid);
  oracle(dir, 'server', 'internal/recordingspeakers/recordingspeakersadapt', 'meeting_inputs', 'TestNativeMeetingInputs');
  oracle(dir, 'extensions/recording', 'internal/recording/summarywriter', 'meeting_markdown', 'TestNativeMeetingMarkdown');
  execFileSync('python3', ['-I', join(tests, 'meeting_mock.py'), dir], { stdio: 'inherit' });
  const go = read('speaker-results.json');
  const wire = read('decoded.json');
  const rendered = read('rendered.json');
  const mock = read('mock.json');
  assert.equal(go.length, speakers.length);
  assert.equal(wire.length, docs.length + materials.length + attributed.length);
  assert.equal(rendered.length, wire.length);
  assert.equal(mock.length, docs.length + invalid.length);
  const vite = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
  t.after(() => vite.close());
  const load = file => vite.ssrLoadModule(`/src/modules/recording/${file}.ts`);
  const { resolvePositionDisplays, applySpeakerEdit } = await load('speakers');
  const { minutesOverview, boldParts } = await load('minutes-overview');
  const { minutesDebates } = await load('minutes-debates');
  const ark = await vite.ssrLoadModule(`/@fs/${join(root, 'harmony/entry/src/main/ets/core/RecordingArtifacts.ts')}`);
  const host = startCore();
  t.after(() => host.kill());
  let restored = 0;
  let refusals = 0;
  for (const [i, request] of speakers.entries()) {
    const { kind, input } = request;
    const got = await host.projection('speakers_names', request);
    // Go's edit wire omits the empty name for a clear-name inverse. The fixture spells it out.
    for (const op of go[i].undo ?? []) if (op.op === 'name') op.name ??= '';
    assert.deepEqual(got, go[i], `hub ${kind} ${i}`);
    if (kind === 'display') {
      assert.deepEqual(got.displays, resolvePositionDisplays(input.people, input.position), `Web display ${i}`);
      continue;
    }
    const result = applySpeakerEdit(input, input.stats, input.ops);
    if (!result.ok) {
      refusals++;
      assert.deepEqual(got, { error: result.error, error_code: result.error_code }, `Web refusal ${i}`);
    } else {
      const { people, edits } = result.roster;
      const undone = result.undo.length ? applySpeakerEdit(result.roster, input.stats, result.undo) : null;
      if (undone) {
        assert.equal(undone.ok, true);
        assert.deepEqual(undone.roster.people, input.people, `Web undo ${i}`);
        restored++;
      }
      assert.deepEqual(got, { people, edits, undo: result.undo, verify_undo_roundtrip: !!undone }, `Web edit ${i}`);
    }
  }
  t.diagnostic(`seed ${seed}: ${speakers.length} Go + Web speaker requests (3000 displays, 4000 edits; ${restored} inverses, ${refusals} refusals)`);
  for (const [i, minutes] of docs.concat(invalid).entries()) {
    const card = await host.projection('minutes_overview', { minutes });
    const disputes = await host.projection('minutes_debates', { minutes });
    const webCard = cardView(minutesOverview(minutes.overview), row => boldParts(row.text, row.strong));
    assert.deepEqual(webCard, mock[i].overview, `Web raw spans ${i}`);
    assert.deepEqual(card.overview, cardView(webCard, row => runs(row.segments)), `display runs ${i}`);
    assert.equal(card.layout, webCard ? 'overview' : 'legacy');
    assert.deepEqual(disputes.debates, debates(minutesDebates(minutes.debates, minutes.decisions.length)), `Web debates ${i}`);
    assert.deepEqual(disputes.debates, mock[i].debates, `mock debates ${i}`);
    assert.equal(card.markdown, disputes.markdown, `shared layout ${i}`);
    if (i < docs.length) {
      assert.deepEqual(disputes.debates, debates(wire[i].debates), `Go wire ${i}`);
      assert.equal(card.markdown, mock[i].markdown, `mock Markdown ${i}`);
      assert.equal(card.markdown, rendered[i], `Go Markdown ${i}`);
    } else {
      assert.equal(card.markdown, null, `invalid citation ${i}`);
    }
  }
  const checkCitations = async (minutes, label) => {
    const card = await host.projection('minutes_overview', { minutes });
    const webView = cardView(minutesOverview(minutes.overview), row => runs(boldParts(row.text, row.strong)));
    const arkView = ark.parseRecordingMinutesCitations(minutes);
    assert.equal(arkView.materialsTruncated, minutes.materials_truncated === true, `ArkTS truncation ${label}`);
    assert.deepEqual(card.overview, webView, `Web material citations ${label}`);
    assert.deepEqual(card.overview, cardView(arkView.overview,
      row => runs(ark.splitMinutesBoldParts(row.text, row.strong))), `ArkTS material citations ${label}`);
    return card;
  };
  const combinations = new Set();
  let combined = 0;
  for (const [i, minutes] of materials.entries()) {
    const card = await checkCitations(minutes, i);
    const disputes = await host.projection('minutes_debates', { minutes });
    const expected = rendered[docs.length + i];
    assert.equal(card.markdown, expected, `Go material Markdown ${i}`);
    assert.equal(disputes.markdown, expected, `Go material Markdown with debates ${i}`);
    if (minutes.references.length && minutes.materials_truncated) {
      assert.ok(expected.includes('[M2]'), `missing Go reference ${i}`);
      combinations.add(`${minutes.language}/${card.layout}`);
      combined++;
    }
  }
  assert.equal(combinations.size, 6);
  assert.equal(combined, materials.length / 4);
  const ids = [undefined, null, 0, -1, 0.25, 1, 2.0, 3.5, 42, 2 ** 32, true, false, '2', [], {}];
  for (const [i, artifact] of ids.entries()) {
    const line = { text: 'A', at: 1, photo: 3, artifact };
    const minutes = { overview: { conclusions: [line], groups: [{ topics: [{ title: 'T', bullets: [line] }] }] } };
    await checkCitations(minutes, `boundary ${i}`);
  }
  const combinationsWithSpeakers = new Set();
  let withheld = 0;
  for (const [i, minutes] of attributed.entries()) {
    const card = await host.projection('minutes_overview', { minutes });
    const view = await host.projection('minutes_debates', { minutes });
    const [debate] = minutesDebates(minutes.debates);
    assert.deepEqual(view.debates[0].positions, debate.positions.map(p => ({ who: null, ...p })), `Web attribution ${i}`);
    assert.equal(card.layout, minutes.overview ? 'overview' : 'legacy');
    const index = docs.length + materials.length + i;
    const claims = wire[index].debates[0].positions.flatMap(p => [p, ...(p.also ?? [])]);
    const needsRoster = claims.some(p => p.speaker && !p.speaker_unsure);
    combinationsWithSpeakers.add(`${minutes.language}/${card.layout}/${needsRoster}`);
    if (needsRoster) withheld++;
    const expected = needsRoster ? null : rendered[index];
    assert.equal(view.markdown, expected, `Go attribution ${i}`);
    assert.equal(card.markdown, expected, `shared attribution ${i}`);
  }
  assert.equal(combinationsWithSpeakers.size, 12);
  assert.equal(withheld, 216);
  t.diagnostic(`${attributed.length} Web position and Go speaker-label checks (${withheld} exports withheld in both layouts)`);
  await host.end();
  t.diagnostic(`${docs.length} trilingual documents (Go wire, Go renderer and mock Markdown); ${invalid.length} malformed documents; ${mock.length * 2} Web + mock minutes views`);
  t.diagnostic(`${materials.length} additional Go material documents (${combined} with citations, references and truncation; all six language/layout pairs); ${materials.length * 2} exact Markdown comparisons; ${ids.length} additional Web + ArkTS boundaries`);
});
