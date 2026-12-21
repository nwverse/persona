import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { AutoEarlierFillBudget, DirectionReadingCoordinator, DirectionReadingMemory } from '../entry/src/main/ets/core/ConversationReading.ts';

const read = path => readFileSync(new URL('../entry/src/main/ets/' + path, import.meta.url), 'utf8');
const host = read('components/Conversation.ets');
const list = read('components/ConversationTranscriptList.ets');
const reader = read('models/ConversationTranscriptReading.ets');
const tokens = read('design/Tokens.ets');
const token = name => Number(tokens.match(new RegExp(`static readonly ${name}: number = ([\\d.]+);`))[1]);
const Tokens = { page: token('page'), gap: token('gap') };

test('Conversation delegates one virtual list, retaining the governed controls and their slots', () => {
  assert.ok(host.trimEnd().split('\n').length < 5500);
  assert.equal(host.match(/ConversationTranscriptList\(\{/g)?.length, 1);
  assert.doesNotMatch(host, /Repeat\(this\.lines\)|\.id\('chat\.transcript'\)/);
  assert.match(list, /@ComponentV2\s+export struct ConversationTranscriptList/);
  assert.match(list, /List\(\{ scroller: this\.reading\.scroller \}\)/);
  assert.doesNotMatch(list, /\b(?:Button|MenuItem)\s*\(|\.onClick\(|\.bindMenu\(/);
  for (const slot of ['notice', 'welcome', 'history', 'latest']) {
    const owner = slot === 'latest' ? 'readingContent' : 'transcriptList';
    assert.ok(host.includes(`${slot}: (): void => this.${owner}('${slot}')`));
    assert.ok(list.includes(`@BuilderParam ${slot}: () => void;`));
    assert.ok(list.includes(`this.${slot}()`));
  }
  for (const id of ['chat.history.more', 'chat.engine.earlier_more', 'chat.latest']) assert.ok(host.includes(`.id('${id}')`));
  assert.match(host, /\.accessibilityText\(tr\('latest'\)\).*\.id\('chat\.latest'\)/);
  assert.match(list, /\.id\('chat\.transcript'\)/);
  assert.match(list, /ChatEdgeScrubOverlay\(\{/);
  assert.match(list, /Repeat\(this\.lines\)[\s\S]*\.templateId\(\(line: ConversationLine\): string => this\.lineTemplateId\(line\)\)\s*\.key\(\(line: ConversationLine\): string => line\.id\)/);
  const templates = [...list.matchAll(/\.template\('([^']+)'([\s\S]*?)\{ cachedCount: (\d+) \}/g)];
  assert.deepEqual(templates.map(([, id, , count]) => [id, Number(count)]), [
    ['message', 8], ['message_user', 6], ['message_work', 6], ['message_event', 3], ['message_engine_switch', 2],
    ['continuation', 4], ['process_reply', 4], ['plan', 2], ['next_step', 2], ['recap', 2], ['card', 4], ['decision', 2], ['model_change', 2]
  ]);
  for (const row of [list.slice(list.indexOf('Repeat(this.lines)'), templates[0].index), ...templates.map(match => match[2])]) {
    assert.match(row, /\.id\('chat\.line\.' \+ entry\.item\.id\)/);
  }
  assert.match(list, /\.cachedCount\(this\.model\.listCachedCount\('transcript', this\.environment\.activePaneCount\)\)/);
  assert.match(list, /RepeatMemOptStrategy\.ENABLE_AUTO_CACHE_OPTIMIZATION/);
  assert.match(list, /\.onScrollIndex\(.*this\.reading\.visibleRangeChanged\(start, end\)/);
  assert.match(list, /\.onReachEnd\(.*this\.reading\.reachedLatest\(\)/);
  assert.match(list, /\.onDidScroll\(.*this\.reading\.sampleDragAnchor\(\)/);
  assert.equal(host.match(/this\.controlsHeight = height;\s*this\.reading\.dockHeightChanged\(\)/g)?.length, 2);
  assert.match(list, /\.onAreaChange\(.*this\.reading\.transcriptViewportChanged\(Number\(area.height\)\)/);
});

// Run the full reader, including its field initializers and post-frame guards, with a fake native List.
const ScrollSource = { DRAG: 'drag', SCROLLER: 'scroller' };
const Reader = new Function('FrameCallback', 'Scroller', 'ScrollSource', 'Edge', 'Tokens', 'AutoEarlierFillBudget',
  'DirectionReadingCoordinator', 'DirectionReadingMemory', stripTypeScriptTypes(reader.replace(/^import .*$/gm, '')
    .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn ConversationTranscriptReading;')(
  class {}, class {}, ScrollSource, { Bottom: 'bottom' }, Tokens, AutoEarlierFillBudget, DirectionReadingCoordinator, DirectionReadingMemory);
const queueSend = read('components/ConversationControllers.ets').match(/async function runConversationQueueSendNow\([\s\S]*?^\}/m)[0];
const sendMethods = ['sendCurrent', 'sendAnchor', 'sendDraft', 'sendQueuedNow'].map(name =>
  host.match(new RegExp(`^  private (?:async )?${name}\\(.*?(?=\\n  private )`, 'ms'))[0]);
const Composer = new Function(stripTypeScriptTypes(`${queueSend}\nclass Composer {\n${sendMethods.join('\n')}\n}`) + '\nreturn Composer;')();
const latestVisible = new Function('return ' + host.match(/if \((this\.jumpAvailable \|\| this\.unseenLatest .*?)\) \{/)[1]);

function fixture(kind = 'session', diameter = 54) {
  const frames = [], scrolls = [];
  let atNativeEnd = false;
  const model = {
    selected: { kind, machine: 'computer', session: 'chat' }, connected: true, draft: 'Message',
    canSend: () => true, isChat: () => false, connectionGeneration: () => 1, scope: () => 'scope', target: () => 'chat',
    owns: () => true, holdHistoryRendering: () => () => {}, refresh: async () => {}
  };
  const lines = [{ readingId: 'earlier' }, { readingId: 'task' }];
  const reading = new Reader({
    model: () => model, lines: () => lines, active: () => true, mounted: () => true, environment: () => ({ fontScale: 1 }),
    takeReturnAnchor: () => undefined, resetReadingUI() {},
    searchHitId: () => '', decisionTool: () => undefined, readingHeader: () => undefined, fieldFocused: () => false,
    photoOpen: () => false, showWelcome: () => false, latestDiameter: () => diameter, availableWidth: () => 390,
    assistantDockVisible: () => true, getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) })
  });
  reading.readingRestoring = false;
  Object.assign(reading.scroller, {
    scrollEdge(edge) { scrolls.push(edge); atNativeEnd = true; }, isAtEnd: () => atNativeEnd,
    getItemRect: () => ({ y: 0, height: 90 })
  });
  const composer = Object.assign(new Composer(), {
    reading, model, active: true, mounted: true, admission: () => true, attachments: { attachments: [] },
    tryHandleSlashSubmit: () => false, queueSendNowKey: () => 'chat'
  });
  return { reading, composer, model, scrolls, visible: () => latestVisible.call(reading),
    flush() { for (const frame of frames.splice(0)) frame.onFrame(0); },
    resize(height) {
      atNativeEnd = false;
      reading.dockHeightChanged();
      reading.transcriptViewportChanged(height);
      reading.visibleRangeChanged(reading.readingPrefix(), reading.readingPrefix());
    }
  };
}

for (const kind of ['session', 'conversation']) test(`${kind}: pinned reader follows queue growth despite lagging native offsets`, () => {
  const f = fixture(kind);
  for (const height of [590, 510, 350, 590]) {
    f.scrolls.length = 0;
    f.resize(height);
    assert.equal(f.visible(), false);
    f.flush();
    assert.equal(f.scrolls.at(-1), 'bottom');
    assert.equal(f.visible(), false);
  }
  f.reading.dockHeightChanged();
  f.scrolls.length = 0;
  f.reading.readingEpoch++;
  f.flush();
  assert.deepEqual(f.scrolls, []);
});

for (const action of ['sendDraft', 'sendQueuedNow']) test(`${action} pins before awaiting transport; a later history gesture wins`, async () => {
  const f = fixture();
  const { promise, resolve } = Promise.withResolvers();
  f.model.send = (_current, _text, staged) => { staged(); return promise; };
  f.model.repo = () => ({ call: () => promise });
  Object.assign(f.reading, { atEnd: false, jumpAvailable: true, unseenLatest: true, readingRestoring: true });
  const sending = f.composer[action]();
  assert.deepEqual(f.scrolls, ['bottom']);
  assert.equal(f.visible(), false);
  assert.equal(f.reading.readingRestoring, false);
  f.resize(440);
  f.reading.userScroll(-50, ScrollSource.DRAG);
  f.reading.finishScroll();
  f.flush();
  resolve(true);
  await sending;
  f.resize(325);
  f.flush();
  assert.deepEqual(f.scrolls, ['bottom']);
  assert.equal(f.reading.atEnd, false);
  assert.equal(f.visible(), true);
});

test('local staging never overrides motion or navigation during attachment preparation', async () => {
  for (const change of ['drag', 'navigation', 'failure']) {
    const f = fixture();
    const gate = Promise.withResolvers();
    f.reading.atEnd = false;
    f.composer.attachments = { attachments: [{ kind: 'image' }], prepareSend: () => gate.promise };
    f.model.prepareMessageText = text => text;
    f.model.sendPrepared = async (_prepared, _draft, _context, _current, staged) => { staged(); return true; };
    const sending = f.composer.sendDraft();
    if (change === 'drag') f.reading.userScroll(-55, ScrollSource.DRAG);
    if (change === 'navigation') f.reading.readingEpoch++;
    if (change === 'failure') gate.reject(new Error('preparation failed'));
    else gate.resolve({});
    await sending;
    f.flush();
    assert.equal(f.visible(), true);
    assert.deepEqual(f.scrolls, []);
  }
});

test('offline sends follow only after successful staging for the same viewport', async () => {
  for (const scenario of ['staged', 'failed', 'drag']) {
    const f = fixture();
    f.reading.atEnd = false;
    f.composer.canOfflineStageTextDraft = () => true;
    Object.assign(f.model, { connected: false, offlineQueueOptIn: true, queueOfflineMessage: async () => scenario !== 'failed' });
    const sending = f.composer.sendDraft();
    assert.deepEqual(f.scrolls, []);
    if (scenario === 'drag') f.reading.userScroll(-12, ScrollSource.DRAG);
    await sending;
    assert.equal(f.visible(), scenario !== 'staged');
    assert.equal(f.scrolls.length, scenario === 'staged' ? 1 : 0);
  }
});

test('a late saved position cannot override a new send or a deliberate drag into history', async () => {
  for (const send of [true, false]) {
    const f = fixture('conversation');
    const { promise, resolve } = Promise.withResolvers();
    f.model.selected.data = () => ({});
    Object.assign(f.model, {
      profile: {}, transcriptHistory: () => 'history', captureView: () => ({ valid: () => true, read: () => promise }),
      send: async (_current, _text, staged) => { staged(); return true; }
    });
    f.reading.syncReading();
    assert.equal(f.reading.readingRestoring, true);
    if (send) await f.composer.sendDraft();
    else f.reading.userScroll(-40, ScrollSource.DRAG);
    resolve(JSON.stringify({ id: 'earlier', offset: -12, atEnd: !send }));
    await promise;
    f.resize(400);
    f.flush();
    assert.equal(f.reading.readingRestoring, false);
    assert.equal(f.visible(), !send);
    assert.equal(f.scrolls.length > 0, send);
  }
});

test('a handled slash command, blocked draft or duplicate queue request leaves history alone', async () => {
  const f = fixture();
  f.reading.atEnd = false;
  f.composer.tryHandleSlashSubmit = () => true;
  await f.composer.sendDraft();
  f.model.canSend = () => false;
  f.composer.tryHandleSlashSubmit = () => false;
  await f.composer.sendDraft();
  f.composer.queueSendNowTarget = 'chat';
  await f.composer.sendQueuedNow();
  f.resize(330);
  f.flush();
  assert.deepEqual(f.scrolls, []);
  assert.equal(f.visible(), true);
});

test('the trailing progress row clears the scaled latest button, above the entire sibling dock exactly once', () => {
  assert.match(host, /Column\(\) \{ this\.readingSection\(\) \}\.width\('100%'\)\.layoutWeight\(1\)\.clip\(true\)[\s\S]*?else Column\(\) \{ this\.interactionContent\(\) \}/);
  assert.equal(host.match(/bottom: this\.reading\.latestBottom/g)?.length, 2);
  assert.match(list, /\.contentEndOffset\(this\.reading\.transcriptEndInset\(\)\)/);
  for (const kind of ['session', 'conversation']) for (const diameter of [54, 66.7]) {
    const f = fixture(kind, diameter);
    for (const queue of [0, 48, 160]) {
      const dockTop = 820 - 80 /* composer */ - 44 /* task */ - queue;
      f.resize(dockTop);
      const fabBottom = f.reading.transcriptHeight - f.reading.latestBottom;
      const fabTop = fabBottom - diameter;
      const progressBottom = f.reading.transcriptHeight - f.reading.transcriptEndInset();
      assert.equal(dockTop - fabBottom, Tokens.page);
      assert.ok(Math.abs(fabTop - progressBottom - Tokens.gap) < 0.001);
    }
  }
});
