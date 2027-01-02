// Send now names the queue on screen (spec/fixtures/queue-send-now): what the strip draws, offers and hands over, and
// the request made with it. Runs the real extractComposerQueue, canSendQueueNow and runConversationQueueSendNow.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const { canSendQueueNow, extractComposerQueue } = await import('../entry/src/main/ets/core/ComposerQueue.ts');

const read = rel => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
const source = read('components/ConversationControllers.ets');
const start = source.indexOf('export async function runConversationQueueSendNow(');
assert.ok(start >= 0, 'missing runConversationQueueSendNow in ConversationControllers.ets');
const body = source.slice(start + 'export '.length, source.indexOf('\n}', start) + 2);
const { cases } = JSON.parse(readFileSync(new URL('../../spec/fixtures/queue-send-now/cases.json', import.meta.url), 'utf8'));

class HttpFailure extends Error {
  constructor(status, code) { super(code); this.status = status; this.code = code; }
}

function client(answer = () => ({})) {
  const requests = [], toasts = [];
  let busy = '', refreshes = 0;
  const owner = {
    error: '',
    connectionGeneration: () => 1,
    scope: () => 'hub',
    target: () => 'm1/s1',
    repo: () => ({
      async call(path, method, payload, _op, _admit, _ack, _done, emptyRequest) {
        // As HubRepository.call: nothing to say is no body at all.
        requests.push({ path, method, body: emptyRequest && !Object.keys(payload).length ? null : JSON.parse(JSON.stringify(payload)) });
        return answer(requests.length);
      },
    }),
    reportError(error) { this.error = error.code || error.message; },
    async refresh() { refreshes++; },
  };
  const env = {
    HttpFailure,
    Wire: { payload: (keys, values) => Object.fromEntries(keys.map((key, i) => [key, values[i]])) },
    tr: key => key,
    toastCenter: { error(message) { toasts.push(message); } },
  };
  const run = new Function(...Object.keys(env), stripTypeScriptTypes(body) + '\nreturn runConversationQueueSendNow;')(...Object.values(env));
  return {
    press: revision => run(owner, { machine: 'm1', session: 's1' }, revision, 'm1/s1', () => busy, v => { busy = v; }, () => true),
    requests, toasts,
    get refreshes() { return refreshes; },
  };
}

// HarmonyOS reads full rows only (sessions with summary=0), so a summary never reaches the strip.
const replayed = cases.filter(item => item.input.rows.every(row => row.waiting === undefined));
assert.ok(replayed.length >= 5);

for (const item of replayed) {
  test(`queue-send-now/${item.name}`, async () => {
    const queue = extractComposerQueue(item.input.rows.at(-1));
    assert.deepEqual(queue.items.map(entry => entry.text), item.expected.shows);
    assert.equal(canSendQueueNow(queue), item.expected.offered);
    if (!item.expected.offered) return;
    const c = client();
    await c.press(queue.revision);
    assert.deepEqual(c.requests, [{ path: '/api/v1/sessions/m1/s1/queue/send-now', method: 'POST', body: item.expected.request }]);
  });
}

test('a queue replaced after the press is refused once, said and read again, never sent again', async () => {
  const c = client(() => { throw new HttpFailure(409, 'send_now_unrecognized'); });
  await c.press('rev-a');
  assert.deepEqual(c.requests.map(request => request.body), [{ expected_queue_revision: 'rev-a' }]);
  assert.deepEqual(c.toasts, ['send_now_unrecognized']);
  assert.equal(c.refreshes, 1);
});

test('pressing again while the first press is under way asks once', async () => {
  let finish;
  const c = client(() => new Promise(resolve => { finish = resolve; }));
  const first = c.press('rev-a');
  await c.press('rev-a');
  assert.equal(c.requests.length, 1);
  finish({});
  await first;
});

test('the strip hands over the revision of the queue it draws', () => {
  // ArkUI does not run here, so the wiring between the tap and the request is read from the source.
  assert.match(read('components/ComposerTopStrip.ets'), /this\.onSendNow\(this\.queue\.revision\);/);
  assert.match(read('components/Conversation.ets'), /onSendNow: \(revision: string\) => \{ void this\.sendQueuedNow\(revision\); \}/);
  assert.match(read('components/Conversation.ets'), /runConversationQueueSendNow\(owner, row, revision, this\.dock\.queueSendNowKey\(owner, row\),/);
});
