import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { canSendQueueNow, extractComposerQueue, hasVisibleComposerQueue } from '../entry/src/main/ets/core/ComposerQueue.ts';
import { composerReadingSize, restingComposerSize } from '../entry/src/main/ets/core/ComposerSize.ts';

const read = path => readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');
const host = read('components/Conversation');
const surfaces = read('components/ConversationDecisionDock');
const model = read('models/ConversationDecisionDockModel');
const reader = read('models/ConversationTranscriptReading');
const list = read('components/ConversationTranscriptList');
const strip = read('components/ComposerTopStrip');

test('one persistent dock model serves two single-root surfaces, with host-bound slots and live inputs', () => {
  assert.ok(host.trimEnd().split('\n').length < 3500);
  assert.equal(host.split('new ConversationDecisionDockModel({').length, 2);
  assert.match(host, /@Local private dock: ConversationDecisionDockModel/);
  assert.match(model, /@ObservedV2\s+export class ConversationDecisionDockModel/);
  assert.doesNotMatch(host.slice(host.indexOf('struct TranscriptNavigation')), /this\.dock\./);
  assert.match(host, /messages: \(\): ConversationMessages => this\.messages/);
  const contract = model.match(/interface DockHost \{([^}]+)\}/)[1];
  for (const line of contract.trim().split('\n')) assert.match(line.trim(), /^\w+: \([^)]*\) => .+;$/);
  for (const field of ['fieldFocused', 'draftEditorOpen', 'modeMenuOpen']) {
    assert.ok(model.includes(`@Trace ${field}:`));
    assert.ok(host.includes(`'dock.${field}'`));
  }
  for (const [name, builder] of [['ConversationDecisionDock', 'decisionDock'], ['ConversationInteractionDock', 'interactionPane']]) {
    assert.equal(host.split(`${name}({`).length, 2);
    const adapter = host.split(`@Builder ${builder}() {`)[1].split('\n  }')[0];
    assert.ok(adapter.includes(`${name}({`));
    const body = surfaces.split(`@ComponentV2\nexport struct ${name} {`)[1].split('\n}')[0];
    const root = body.split('  build() {\n')[1];
    assert.match(root, /^    Column\(\{ space: Tokens\.gap \}\) \{\n      (?:if|this\.)/);
    assert.equal(root.match(/^    [A-Za-z]/gm)?.length, 1);
    assert.match(root, /\.constraintSize\(\{ maxWidth: Tokens\.readingMax/);
  }
  for (const [slot, owner] of Object.entries({ history: 'branchReadOnlyComposer', editor: 'composer', tasks: 'taskDock',
    fallback: 'blockingContent', controls: 'interactionContent' })) {
    assert.ok(host.includes(`@LocalBuilder ${owner}()`));
    assert.ok(host.includes(`${slot}: this.${owner}`));
    assert.ok(surfaces.includes(`@BuilderParam ${slot}: () => void;`));
    assert.equal(surfaces.split(`this.${slot}()`).length, 2);
  }
  assert.equal(host.match(/if \(this\.pendingHost !== 'none'\) this\.decisionDock\(\)/g)?.length, 2);
  assert.match(surfaces, /if \(this\.pendingHost === 'agent'\) \{\s*AgentPendingCards\([\s\S]*shownSide: this\.shownSide/);
  assert.match(surfaces, /if \(this\.dock\.viewingHistory\)[\s\S]*this\.history\(\)[\s\S]*else if \(this\.dock\.composerAvailable\(\)\)[\s\S]*this\.editor\(\)/);
  assert.doesNotMatch(host, /AgentPendingCards\(|private agentCardsRoom\(|private nativeDraftLines\(/);
  assert.doesNotMatch(surfaces + model, /\b(?:Button|MenuItem)\(|\.onClick\(|\.(?:bindSheet|bindContextMenu|bindMenu|bindPopup|bindSelectionMenu|showAlertDialog|id)\(/);
  assert.doesNotMatch(model, /@(?:Builder|Component)|\bstruct\b|from ['"][^'"]*(?:components|pages|modules|features)\//);
});

test('all Conversation id expressions, including both fallback anchors, stay in the host', () => {
  const ids = [...host.matchAll(/\.id\((.+?)\)(?=\s*(?:\.|$))/gm)].map(m => m[1]);
  assert.deepEqual(ids, [
    'this.attachmentNodeId', 'this.messageMenuItemID(action)', "'chat.turn.process.' + entry.item.processReply!.itemId",
    "'chat.sentTime.' + message.id", "'chat.attachmentTime.' + message.id", "'chat.pick.'+(entry.item.message!.itemId || entry.item.message!.id)",
    "'chat.history.more'", "'chat.engine.earlier_more'", "'chat.inline_edit.updating'", "'chat.inline_edit.send_failed.error'",
    "'chat.inline_edit.send_failed.cancel'", "'chat.inline_edit.retry_send'", "'chat.inline_edit.send_failed'",
    "'chat.starred.badge.' + (entry.item.message!.itemId || entry.item.message!.id)", "'chat.aside.send_to_main.' + entry.item.message!.id",
    "'chat.unread.separator'", 'this.questionNodeId', "page ? 'chat.editor.keyboard' : 'chat.keyboard'", "'chat.editor.collapse'",
    "'chat.editor.input'", "'chat.editor.send'", "'chat.editor'", 'this.pageSheetNodeId', "'chat.composer.identity'", "'chat.expand'",
    "'chat.slash.' + cmd.name.slice(1)", "'chat.slash.overlay'", "'chat.composer.drop_chip.remove.' + String(index)",
    "'chat.composer.drop_chip.' + String(index)", "'chat.composer.drop_chips'", "'chat.composer.drop_hint'", "'chat.input'",
    "'chat.composer.hold_catcher'", 'this.editorAnchorId', "'chat.send'", "'chat.composer'", "'chat.more.fallback'", "'chat.more.fallback'",
    "'chat.takeover'", "'chat.continue'", "'chat.side.split_pane'", "'chat.latest'", "'chat.diagnostics.screen'", "'chat.turn.prev'", "'chat.turn.next'"
  ]);
  assert.match(host, /\.bindSheet\(this\.questions\.shown, this\.questionContent\(\)/);
  assert.match(host, /\.bindSheet\(\$\$this\.dock\.draftEditorOpen,this\.draftPage\(\)/);
  assert.match(host, /\.bindPopup\(this\.chooser\.shown && this\.chooser\.session\?\.preserveInput === true/);
  assert.match(read('components/AgentPendingCards'), /\.id\('chat\.pending\.card\.' \+ request\.id\)/);
  const form = read('components/InteractionDecisionForm');
  assert.match(form, /\.id\('interaction\.action\.' \+ value\)/);
  assert.match(form, /\.id\('interaction\.question\.' \+ field\.key/);
});

test('the queue remains inside the measured composer, outside the transcript and latest FAB clearance', () => {
  assert.match(host, /@Builder composerContent\(\) \{\s*Column\([^\n]*\{\s*if \(hasVisibleComposerQueue\(this\.dock\.composerQueueState\)\) \{\s*ComposerTopStrip\(/);
  assert.match(host, /onSendNow: \(\) => \{ void this\.sendQueuedNow\(\); \}/);
  assert.match(host, /this\.queueSendNowTarget = v;\s*if \(v\) this\.reading\.jumpToLatest\(\)/);
  for (const id of ['strip', 'send_now', 'toggle', 'list', 'move_up.', 'move_down.', 'edit.', 'delete.']) {
    assert.ok(strip.includes(`.id('composer.queue.${id}'`));
  }
  assert.match(host, /Column\(\) \{ this\.readingSection\(\) \}\.width\('100%'\)\.layoutWeight\(1\)\.clip\(true\)[\s\S]*else Column\(\) \{ this\.interactionPane\(\) \}/);
  assert.equal(host.match(/bottom: this\.reading\.latestBottom/g)?.length, 2);
  assert.match(list, /\.contentEndOffset\(this\.reading\.transcriptEndInset\(\)\)/);
  assert.match(reader, /return Math\.max\(this\.dockInset\(\), this\.latestBottom \+ this\.latestDiameter \+ Tokens\.gap\)/);
});

// Exercise the full observed model with replaceable host inputs, not copied formulas.
const Tokens = new Function('return (' + stripTypeScriptTypes(read('design/Tokens').replace('export class', 'class')) + ')')();
const deps = { Tokens, composerReadingSize, restingComposerSize, extractComposerQueue, composerQueueRow: owner => owner.selected,
  MentionMenuModel: class {}, clipboardOfferWatcher: {}, ConversationFrame: class { constructor(action) { this.run = action; } } };
const Dock = new Function(...Object.keys(deps), stripTypeScriptTypes(model.replace(/^import .*$/gm, '')
  .replace(/@(?:Trace|ObservedV2|Computed)\s+|^export /gm, '')) + '\nreturn ConversationDecisionDockModel;')(...Object.values(deps));

function fixture() {
  const heights = [], frames = [], focus = [];
  const owner = { selected: { id: 'one', kind: 'session', machine: 'local' }, connected: true, offlineQueueOptIn: false, pendingDecisions: [],
    draft: '', scope: () => 'scope', connectionGeneration: () => 1, target: () => owner.selected.id,
    canCompose: () => true, canSend: () => true, decisionBlocksMessage: () => false, canStop: () => false,
    stopPending: () => false, hasSendableContext: () => false };
  const environment = { keyboardHeightPx: 0, fontScale: 1 };
  const messages = { model: owner, active: true, mounted: true, viewingHistory: false, environment,
    reading: { dockHeightChanged: () => heights.push(dock.controlsHeight) } };
  const attachments = { attachments: [], busy: false };
  const ui = { postFrameCallback: frame => frames.push(frame), getFocusController: () => ({ requestFocus: id => focus.push(id) }) };
  const dock = new Dock({ messages: () => messages, attachments: () => attachments, admission: () => true,
    inlineField: () => ({ stopEditing() {} }), pageField: () => ({ setTextSelection() {} }), getUIContext: () => ui });
  return { dock, owner, messages, attachments, heights, environment, frames, focus };
}

test('decision measurement switches fold ratios once and ordinary queue changes notify the reader once per resize', () => {
  const { dock, owner, heights, environment } = fixture();
  owner.selected.kind = 'conversation';
  owner.decision = { id: 'approval', kind: 'approval' };
  dock.availableHeight = 800;
  assert.equal(dock.ordinarySplitRatio(), 1);
  for (const height of [0, NaN, -1, Infinity]) dock.measureDecision(height);
  assert.equal(dock.measuredDecision, '');
  dock.measureDecision(200);
  assert.equal(dock.ordinarySplitRatio(), 3);
  dock.measureDecision(201);
  owner.decision = { id: 'answer', kind: 'question' };
  assert.equal(dock.maxControlsHeight(), 728);
  dock.measureDecision(200);
  assert.equal(dock.measuredDecision, 'answer');
  owner.decision = undefined;
  dock.measureDecision(300);
  assert.equal(dock.measureControls(300), true);
  assert.equal(dock.measureControls(300.5), false);
  assert.equal(dock.measureControls(80), true);
  assert.deepEqual(heights, [200, 300, 80]);
  environment.keyboardHeightPx = 400;
  assert.equal(dock.maxControlsHeight(), 800);
});

test('steering, readiness and draft ownership track the live session, not a captured sheet owner', () => {
  const { dock, owner, messages, attachments, frames, focus } = fixture();
  owner.selected.readData = () => ({ queued: ['next'], capabilities: { send: true, queue_send_now: true } });
  assert.equal(canSendQueueNow(dock.composerQueueState), true);
  const key = dock.queueSendNowKey();
  owner.draft = 'Continue';
  owner.decision = { id: 'question', kind: 'question' };
  assert.equal(dock.primaryEnabled(), true);
  attachments.hasPreparing = () => true;
  assert.equal(dock.primaryEnabled(), false);
  attachments.hasPreparing = () => false;
  dock.expandDraftEditor();
  dock.focusDraftPage();
  assert.equal(dock.draftEditorCurrent(), true);
  owner.selected = { ...owner.selected, id: 'two', readData: () => ({}) };
  assert.notEqual(dock.queueSendNowKey(), key);
  assert.equal(hasVisibleComposerQueue(dock.composerQueueState), false);
  frames.shift().run();
  assert.deepEqual(focus, []);
  dock.draftEditorContextChanged();
  assert.equal(dock.draftEditorOpen, false);
  messages.viewingHistory = true;
  assert.equal(dock.composerAvailable(), false);
  messages.viewingHistory = false;
  owner.decisionBlocksMessage = () => true;
  assert.equal(dock.composerAvailable(), false);
  messages.active = false;
  assert.equal(dock.sendCurrent(), false);
});


test('growing a queue follows only a pinned reader and leaves one stable FAB lane', () => {
  const methods = ['dockHeightChanged', 'transcriptEndInset'].map(name =>
    reader.match(new RegExp(`^  ${name}\\(\\)[\\s\\S]*?^  }`, 'm'))[0]);
  const Reading = new Function('Tokens', 'return ' + stripTypeScriptTypes(`class Reading { ${methods.join('\n')} }`))(Tokens);
  const { dock, messages } = fixture();
  const follows = [];
  const reading = Object.assign(new Reading(), { lines: [{}], active: true, atEnd: true, readingRestoring: false,
    latestBottom: Tokens.page, dockInset: () => 44, showWelcome: () => false,
    followReading: () => follows.push(dock.controlsHeight) });
  messages.reading = reading;
  for (const diameter of [54, 66.7]) {
    reading.latestDiameter = diameter;
    for (const [height, pinned] of [[128, true], [240, false], [80, true]]) {
      reading.atEnd = pinned;
      dock.measureControls(height);
      const viewport = 800 - dock.controlsHeight;
      const progressBottom = viewport - reading.transcriptEndInset();
      const fabTop = viewport - reading.latestBottom - diameter;
      assert.ok(Math.abs(fabTop - progressBottom - Tokens.gap) < 0.001);
    }
  }
  assert.deepEqual(follows, [128, 80, 128, 80]);
  reading.readingRestoring = true;
  dock.measureControls(200);
  assert.equal(follows.length, 4);
});
