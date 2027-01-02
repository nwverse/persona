// Opt-in, offline production-source comparison. Only inputs cross the Rust
// boundary; fixture names and independently obtained answers stay in this test.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { compileFunction } from 'node:vm';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { policyFingerprint } from '../../../integrations/opencode/lib/supervision.js';
import { swiftReviews } from './task_review_swift.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const read = path => readFileSync(join(root, path), 'utf8');
const fixture = path => JSON.parse(read(`spec/fixtures/${path}.json`));
const links = fixture('task-repositories/link-validation');
const contract = fixture('task-repositories/contract');
const questions = fixture('question-review/review').cases;
const rotation = fixture('runtime-policy-rotation/cases').cases;

function goReference(dir, corpus) {
  const pkg = 'internal/node/runtimeextras';
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'input.json'), JSON.stringify(corpus));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server', pkg, 'native_task_review_test.go')]: join(import.meta.dirname, 'task_review_go_test.go'),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNativeTaskReview$', `./${pkg}`], {
    cwd: root, env: { ...process.env, GOPROXY: 'off', PERSONA_TASK_REVIEW_DIR: dir }, timeout: 600000, stdio: ['ignore', 2, 2],
  });
  return JSON.parse(readFileSync(join(dir, 'output.json'), 'utf8'));
}

function repositoryCases() {
  const rows = [];
  const add = (operation, input) => rows.push({ operation, input });
  for (const { provider, repository_url, links } of fixture('task-repositories/link-validation')) {
    add('links', { provider, repository_url, links });
  }
  const remotes = fixture('repository-remotes');
  for (const { provider, prefix = '', url } of [...remotes.valid, ...remotes.invalid]) add('identity', { provider, repository_url: prefix + url });
  for (const query of ['%FF=1', 'q=%FF', '%FFtoken=x', '%ZZ=x', '%FF=1&%74oken=x', 'to%E2%84%AAen=x', 'signature=x']) {
    add('identity', { provider: 'github', repository_url: `https://github.com/example/web?${query}` });
  }
  for (const file of ['%FF', 'a%FFb', 'a\u00a0b', '%FE/../x', '%ED%AA%80', '%2E%2E', 'x%2F..', 'a%20b']) {
    add('identity', { provider: 'github', repository_url: `https://github.com/example/web/blob/main/${file}` });
  }
  const alternative = remotes.valid.find(row => row.url.startsWith('ssh.github.com:443/'));
  add('identity', { provider: 'reference', repository_url: alternative.prefix + alternative.url });
  for (const provider of ['git', 'reference', 'ext:example/source', 'node:example']) {
    add('identity', { provider, repository_url: 'https://forge.example.com/Team/Product' });
  }
  for (const repository_url of ['https://github.com/example/web/pull/1', 'https://gitlab.com/team/sub/-/tree/main',
    'https://code.example.com/Single', 'https://code.example.com/Group/Sub/Project.git', 'ssh://git@code.example.com:2222/Example/Web.git']) {
    add('identity', { provider: 'reference', repository_url });
  }
  const numbers = ['1', '7', '9007199254740993', '18446744073709551616', '9'.repeat(20), '1'.repeat(21), '0', '01', '-1', '+2', '', '1.0', '3e5', '２'];
  const roots = [
    ['github', 'github.com', 'example/web', 'issues', 'pull'],
    ['github', 'forge.example.com:8443', 'example/tools', 'issues', 'pull'],
    ['gitlab', 'gitlab.com', 'team/sub/app', '-/issues', '-/merge_requests'],
    ['gitlab', 'forge.example.com:8443', 'team/sub/group/api', '-/issues', '-/merge_requests'],
    ['git', 'code.example.com', 'team/sub/repo', 'issues', 'pulls', 'pull-requests', 'pull', 'merge_requests'],
  ];
  for (const [provider, host, path, ...segments] of roots) {
    const repository_url = `https://${host}/${path}`;
    const batch = (...links) => add('links', { provider, repository_url, links });
    for (const kind of ['issue', 'pull_request', 'other']) for (const number of numbers) {
      for (const title of ['', '  source  ', 'a\nb', 'é'.repeat(512), 'é'.repeat(513)]) batch({ kind, number, title });
    }
    for (const segment of segments) {
      const kind = segment.endsWith('issues') ? 'issue' : 'pull_request';
      const canonical = `${repository_url}/${segment}/7`;
      const saved = [{ kind, number: '7', canonical_url: canonical, title: 'Saved title' }];
      for (const edit of [{ kind, number: '7' }, { kind, number: '8' }, { url: canonical }, { url: canonical, title: 'New' }]) {
        add('links', { provider, repository_url, links: [edit], saved });
      }
      for (const scheme of ['http', 'HTTPS', 'HtTp', 'file', 'ssh']) {
        for (const authority of [host, host.toUpperCase(), `www.${host}`, `${host}:443`, 'other.example.com', `user@${host}`]) {
          for (const base of [path, path.toUpperCase(), path + '-other', 'other/repo']) {
            for (const number of numbers) batch({ url: `${scheme}://${authority}/${base}/${segment}/${number}` });
          }
        }
      }
      for (const suffix of ['', '/', '/files', '?', '?a=b', '#', '#note', '%37', '%20', '\n', '..']) batch({ url: canonical + suffix });
      for (const prefix of ['.', '..', '%2e', '%2E%2E', '%2f..', 'x\\..', 'x/..']) {
        batch({ url: `https://${host}/${prefix}/${path}/${segment}/7` });
      }
      for (const role of ['', 'delivery', 'reference', 'future']) {
        batch({ url: canonical, role });
        batch({ url: canonical, role }, { kind, number: '7' });
        batch({ url: canonical, role }, { url: canonical.replace(path, path.toUpperCase()) });
      }
    }
    for (const n of [0, 1, 49, 50, 51]) batch(...Array.from({ length: n }, (_, i) => ({ kind: 'issue', number: String(i + 1) })));
  }
  for (const provider of ['ext:example/source', 'node:example']) {
    const repository_url = 'https://forge.example.com/Team/Product';
    const saved = [{ kind: 'pull_request', number: '7', canonical_url: `${repository_url}/reviews/7`, title: 'Saved' }];
    for (const suffix of ['reviews/7', 'issues/9', 'review/7/', 'x/7', 'a/../7', 'q?x', 'share#note', 'x%2Fy', '', 'x'.repeat(513)]) {
      const url = `${repository_url}/${suffix}`;
      for (const edits of [[{ url }], [{ url }, { url }], [{ url }, { kind: 'pull_request', number: '7' }]]) {
        add('links', { provider, repository_url, links: edits, saved });
      }
    }
    for (const number of numbers) add('links', { provider, repository_url, links: [{ kind: 'pull_request', number }], saved });
  }
  for (const [provider, path, segment] of [['github', 'team/app', 'pull'], ['gitlab', 'team/sub/app', '-/merge_requests'],
    ['git', 'team/app', 'pulls'], ['node:example', 'Team/App', 'reviews'], ['ext:example/source', 'Team/App', 'reviews']]) {
    const repository_url = `https://forge.example.com/${path}`;
    const canonical_url = `${repository_url}/${segment}/7`;
    const key = { kind: 'pull_request', number: '7' };
    const stored = { ...key, canonical_url };
    const addEdit = (edit, saved = []) => add('links', { provider, repository_url, links: [edit], saved });
    for (const url of ['', '   ', canonical_url, canonical_url.replaceAll('/', '\\'), canonical_url.replace('/7', '/%FF')]) {
      addEdit({ ...key, url }, [stored]);
      addEdit({ url }, [stored]);
    }
    addEdit({ url: canonical_url.replace('com/', 'com\\') });
    for (const role of ['reference', 'future']) {
      for (const title of ['', '  ', 'ok', '  padded  ', 'a\nb', 'é'.repeat(513)]) addEdit({ ...stored, title, role });
    }
    for (const title of ['', '   ', ' saved ', 'a\nb', 'é'.repeat(513), 'Saved']) {
      const saved = [{ ...stored, title }];
      for (const edit of [key, { url: canonical_url }, { kind: 'issue', number: '9' }]) {
        for (const replacement of [undefined, '', '  ', ' new ', 'invalid\nline']) addEdit({ ...edit, title: replacement }, saved);
      }
    }
    const wrongSource = { ...stored, canonical_url: canonical_url.replace(path, 'other/repo') };
    addEdit(key, [wrongSource]);
    addEdit(key, [{ ...wrongSource, title: 'broken\ntitle' }]);
    addEdit({ ...key, title: 'replacement' }, [{ ...wrongSource, title: 'broken\ntitle' }]);
    addEdit(key, [stored, { ...stored, canonical_url: '', title: 'wrong' }]);
  }
  const aliases = [...contract.aliases.valid, ...contract.aliases.invalid, 'x'.repeat(64), 'x'.repeat(65), 'a..b', 'AUX_1'];
  for (const base of ['com', 'lPt', 'CON', 'pRN', 'Nul', 'aux', 'device']) {
    for (const n of ['', ...Array.from({ length: 11 }, (_, i) => i), '²']) {
      for (const suffix of ['', '.', '.txt', '.tar.gz', ' ', '_', '/x']) aliases.push(base + n + suffix);
    }
  }
  for (const alias of aliases) {
    add('alias', { alias });
    for (const count of [-1, 0, 1, 2, 20]) for (const layout of ['root', 'container', 'future']) add('layout', { alias, count, layout });
  }
  for (const ref of contract.refs) add('ref', ref);
  for (const kind of ['branch', 'tag', 'ref', 'commit', 'default', '', 'unknown']) {
    for (const part of ['', '.', '..', '.hidden', 'x.lock', 'two words', '@', '@{x', '-start', 'a.', 'x~', 'x^', 'x:', 'x?', '*', '[',
      '\\', '\u0000', '\u0085', 'x', 'x'.repeat(1024), 'x'.repeat(1025), 'é'.repeat(512), 'é'.repeat(513), 'A'.repeat(40), 'A'.repeat(64)]) {
      for (const prefix of ['', 'refs/', 'refs/heads/', 'feature/']) add('ref', { kind, value: prefix + part });
    }
  }
  const { catalog, selected, input, snapshot_revision } = contract;
  const snapshot = { catalog, selected, input, snapshot_revision, manager: 'assistant', todo_id: 'todo_example' };
  add('snapshot', snapshot);
  for (let bits = 0; bits < 512; ++bits) {
    const s = structuredClone(snapshot);
    s.snapshot_revision = bits;
    if (bits & 1) s.catalog.repositories.reverse();
    if (bits & 2) s.catalog.revision++;
    if (bits & 4) s.input[0].links = [];
    if (bits & 8) s.input[0].requested_ref = contract.refs[bits % contract.refs.length];
    if (bits & 16) s.input[0].directory_alias = 'local';
    if (bits & 32) s.input.reverse();
    if (bits & 64) s.selected.reverse();
    if (bits & 128) s.selected.pop();
    if (bits & 256) s.todo_id = `id<>&\u2028\u2029${'x'.repeat(bits % 64)}`;
    add('snapshot', s);
  }
  for (const selected of [[], ['missing'], ['repo_api', 'repo_api']]) add('snapshot', { ...snapshot, selected });
  for (const edit of [{ repo_id: 'repo_api' }, { repo_id: 'other' }, { directory_alias: 'API' }, { requested_ref: { kind: 'branch', value: '.' } },
    { links: [{ url: 'https://github.com/example/other/issues/7' }] }, { links: [{ kind: 'issue', number: '7' }] }]) {
    add('snapshot', { ...snapshot, input: [{ ...input[0], ...edit }, input[1]] });
  }
  return rows;
}

// A captured draft and a manager write are distinct operations. Web trims the
// URL, omits invalid titles and can keep a custom URL pending before resolution.
async function checkWeb(t, core, rows) {
  const web = join(root, 'web');
  const { createServer } = createRequire(join(web, 'package.json'))('vite');
  const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
  t.after(() => server.close());
  const api = await server.ssrLoadModule('/src/lib/task-repositories.ts');
  const { parseRepository } = await server.ssrLoadModule('/src/lib/repository-identity.ts');
  let checked = 0;
  for (const { operation, input } of rows) {
    if (operation === 'snapshot') continue; // The manager alone calculates this digest.
    const { repository_url, provider, links, saved } = input;
    const check = async op => core.projection('task_repositories', { operation: op, input });
    if (operation === 'alias') assert.equal(await check(operation), api.validRepositoryAlias(input.alias));
    if (operation === 'layout') assert.equal(await check('draft_layout'), api.repositoryRelativePath(input.layout, input.alias, input.count) ?? null);
    if (operation === 'ref') assert.equal((await check(operation)) !== null, api.validRequestedRef(input));
    if (operation === 'identity') assert.deepEqual(await check('draft_identity'), parseRepository(repository_url, provider) ?? null, JSON.stringify(input));
    if (operation === 'links') {
      // Generic and extension roots are supplied by the catalogue, not parseRepository.
      const origin = new URL(repository_url).origin;
      const identity = provider === 'git' || api.isCustomProvider(provider)
        ? { provider, instance_url: origin, path: repository_url.slice(origin.length + 1), canonical_url: repository_url }
        : parseRepository(repository_url, provider);
      assert.ok(api.validRepositoryIdentity(identity));
      const [{ links: clean }] = api.cleanRepositoryDraft([{ repo_id: 'repo', links }]);
      const views = links.map(link => api.repositoryLinkView(identity, link, saved));
      const draft = [{ repo_id: 'repo', links }];
      const ids = new Map([['repo', identity]]);
      const snapshots = [{ repo_id: 'repo', links: saved ?? [] }];
      const valid = views.every(Boolean) && api.validRepositoryDraft(draft, ids, snapshots);
      const result = await check('draft');
      assert.equal(result.valid, valid, JSON.stringify(input));
      if (valid) {
        const expected = views.map((v, i) => v.pending ? { pending: true, url: v.url }
          : { kind: v.kind, number: v.number, canonical_url: v.url, ...(v.title ? { title: v.title } : {}),
            ...(clean[i].role === 'reference' ? { role: clean[i].role } : {}) });
        assert.deepEqual(result.links, expected, JSON.stringify(input));
      } else {
        assert.equal(Object.hasOwn(result, 'links'), false);
        if (views.every(Boolean) && api.repositoryDuplicateLink(draft, ids, snapshots)) assert.equal(result.error, 'duplicate_link');
      }
    }
    ++checked;
  }
  return checked;
}

function reviewCases() {
  const inputs = [...questions, ...fixture('answer/questions').cases].map(r => r.input);
  const labels = ['Z (Recommended)', 'A', 'Other'];
  for (let n = 1; n <= 4; ++n) {
    const prompts = Array.from({ length: n }, (_, i) => ({ question: `Pick ${i}`, multi_select: true, options: labels.map(label => ({ label })) }));
    for (let mask = 0; mask < 1 << n; ++mask) for (const mode of ['typed', 'picked', 'both']) {
      const other = {}, picks = {};
      for (const [i, q] of prompts.entries()) {
        const answered = Boolean(mask & (1 << i));
        other[q.question] = answered && mode !== 'picked' ? ` \n 🌿 ${i} \t` : ' \t\r\n';
        picks[q.question] = answered && mode !== 'typed' ? ['A', 'Z (Recommended)'] : [];
      }
      for (let page = 0; page < n; ++page) for (const action of ['advance', 'submit', 'review_back', 'confirm_review', 'pick_option']) {
        for (const steps_enabled of [true, false]) for (const sending of [true, false]) for (const reviewing of [true, false]) {
          // Only a fully answered stepped form can actually reach the review.
          if (reviewing && (!steps_enabled || n === 1 || mask !== (1 << n) - 1)) continue;
          inputs.push({ profile: 'ios_current', steps_enabled, interaction: { id: 'example', kind: 'question', questions: prompts },
            operation: { page, action, sending, reviewing, picks, other, option_index: 1 } });
        }
      }
    }
  }
  for (const page of [0, 1]) for (const sending of [false, true]) for (const steps_enabled of [false, true]) {
    const input = structuredClone(questions[0].input);
    input.steps_enabled = steps_enabled;
    Object.assign(input.operation, { page, sending, action: 'pick_option', option_index: 0 });
    inputs.push(input);
    if (page === 0) {
      const single = structuredClone(input);
      single.interaction.questions.pop();
      inputs.push(single);
    }
  }
  return inputs;
}

function rotationCases() {
  const input = (running, sending, rotates, carries_policy) => ({ running, sending, assistant: true, carries_policy,
    caps: { supervision_policy_rotates: rotates } });
  const rows = rotation.map(({ running, sending }) => input(running, sending, true, true));
  const parts = ['', 'A', 'B', 'A\n', 'A\n\n', 'A\n\n\n', 'A\r\n', '\n', '  ', '🎨\u0000é'];
  const layers = parts.flatMap(policy => parts.map(style => ({ policy, style })));
  for (const running of layers) for (const sending of layers) {
    for (const rotates of [false, true]) for (const carries of [false, true]) rows.push(input(running, sending, rotates, carries));
  }
  return rows;
}

// Only the closed-over channel and existing fingerprint reader are supplied.
// The companion test suite separately exercises actual native-session changes.
function companionRotation() {
  const source = read('integrations/opencode/lib/companion.js');
  const implementation = source.match(/^  function rotationNeeded\(s, text\) \{[\s\S]*?^  \}/m)[0];
  const factory = compileFunction(`${implementation}\nreturn rotationNeeded`, ['supervisionReady', 'policyFingerprint']);
  const byChannel = [factory({ channel: 'append' }, policyFingerprint), factory({ channel: 'rotate' }, policyFingerprint)];
  return (input, layers) => byChannel[Number(input.caps.supervision_policy_rotates)](
    { assistant: input.assistant, snapshot: policyFingerprint(layers.running_text) }, input.carries_policy ? layers.sending_text : undefined);
}

test('native task, review and rotation results against Go, Web, Swift and OpenCode', { timeout: 900000 }, async t => {
  const dir = mkdtempSync(join(tmpdir(), 'task-review-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const repositories = repositoryCases(), reviews = reviewCases(), rotations = rotationCases();
  assert.deepEqual([links.length, questions.length, rotation.length], [15, 8, 9]);
  const swift = swiftReviews(root, dir, reviews);
  assert.equal(swift.length, reviews.length);
  const go = goReference(dir, { repositories, rotations,
    reviews: reviews.map(({ interaction }, i) => ({ interaction, resolution: swift[i].resolution })) });
  const core = startCore();
  t.after(() => core.kill());
  assert.equal(go.repositories.length, repositories.length);
  assert.equal(go.resolutions.length, reviews.length);
  assert.equal(go.rotations.length, rotations.length);
  for (const [i, request] of repositories.entries()) {
    const got = await core.projection('task_repositories', request);
    assert.deepEqual(got, go.repositories[i], `Go repositories ${i}: ${JSON.stringify(request)}`);
    if (i < links.length) {
      const { valid, expected, error } = links[i];
      assert.deepEqual(got, valid ? { valid, links: expected } : { valid, error });
    }
  }
  t.diagnostic(`Go repositories: ${repositories.length}, including ${repositories.filter(r => r.operation === 'snapshot').length} snapshots`);
  const webCount = await checkWeb(t, core, repositories);
  t.diagnostic(`Web identity, draft, aliases, layouts and refs: ${webCount}`);
  for (const [i, input] of reviews.entries()) {
    const got = await core.projection('question_review', input);
    const { page, picks, other } = input.operation;
    assert.deepEqual({ allowed: got.allowed, reviewing: got.reviewing, resolution: got.resolution,
      page: got.next_page ?? page, picks: got.picks ?? picks, other: got.other ?? other }, swift[i], `Swift click ${i}: ${JSON.stringify(input)}`);
    assert.deepEqual(got.resolution, go.resolutions[i]);
    if (i < questions.length) assert.deepEqual(got, questions[i].expected);
  }
  t.diagnostic(`Swift clicks and Go wire checks: ${reviews.length}`);
  const needed = companionRotation();
  for (const [i, input] of rotations.entries()) {
    const got = await core.projection('runtime_policy_rotation', input);
    assert.deepEqual(got, go.rotations[i], `Go layer and rotation ${i}`);
    assert.equal(got.rotates, needed(input, go.rotations[i]), `OpenCode rotation ${i}`);
    if (i < rotation.length) {
      const { running_text, sending_text, rotates } = rotation[i];
      assert.deepEqual(got, { running_text, sending_text, rotates });
    }
    const other = { ...input, assistant: false };
    const ordinary = await core.projection('runtime_policy_rotation', other);
    assert.deepEqual(ordinary, { ...go.rotations[i], rotates: needed(other, go.rotations[i]) }, `OpenCode ordinary ${i}`);
  }
  t.diagnostic(`Go joins and rotation: ${rotations.length}; OpenCode including ordinary sessions: ${2 * rotations.length}`);
  await core.end();
});
