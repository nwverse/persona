import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && specifier.startsWith('./') && !/\.[a-z]+$/i.test(specifier)) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  formatXiaoYiError,
  hasSensitiveXiaoYiText,
  planXiaoYiVoiceCapture,
  selectXiaoYiMeetingTarget,
  summarizeXiaoYiNextMeetings,
  summarizeXiaoYiSwarmStatus
} = await import('../entry/src/main/ets/core/XiaoYiActions.ts');
const {
  XIAOYI_INTENT_CATALOG,
  buildSafeSuggestionSeeds
} = await import('../entry/src/main/ets/core/XiaoYiIntentCatalog.ts');
const {
  A2ATaskState,
  XiaoYiA2AEngine,
  classifyA2AIntent
} = await import('../entry/src/main/ets/core/XiaoYiA2AEngine.ts');

const MAIN_DIR = resolve(new URL('../entry/src/main', import.meta.url).pathname);

function makeSink() {
  const statuses = [];
  const artifacts = [];
  return {
    statuses,
    artifacts,
    updateStatus(taskId, state, messageText) {
      statuses.push({ taskId, state, messageText });
    },
    addArtifact(taskId, artifact) {
      artifacts.push({ taskId, ...artifact });
    }
  };
}

function makeBaseBridge(overrides = {}) {
  const calls = [];
  return {
    calls,
    async askPersona() { throw new Error('unexpected askPersona'); },
    async checkStatus() {
      return { workingCount: 1, pendingCount: 0, unreadPersonalCount: 0, headline: 'ok', detail: '', spokenText: 'ok' };
    },
    async isRecordingAllowed() { return true; },
    async addTodo(title, notes) {
      calls.push({ op: 'addTodo', title, notes });
      return { id: 'todo-9', title, deepLinkUri: 'persona://open?dest=todos' };
    },
    async logWater() { throw new Error('unexpected logWater'); },
    async searchKnowledge() { return []; },
    async sendAgentTask() { throw new Error('unexpected sendAgentTask'); },
    async interruptSession() {},
    async getContextConversation() { return undefined; },
    async setContextConversation() {},
    formatError(err) { return err.message || 'xiaoyi_failed'; },
    ...overrides
  };
}

test('Wave 74: summarizeXiaoYiNextMeetings enforces lock-screen redaction, duplicate-ID privacy & recording refusal', () => {
  const now = 1_700_000_000_000;
  const meetings = [
    { id: 'past', bookingId: '', title: 'Old', provider: 'Zoom', startMs: now - 7_200_000, endMs: now - 3_600_000, status: 'ended', autoJoinEnabled: false, canJoin: false, canSkip: false, isPrivate: false },
    { id: 'bad-start', bookingId: '', title: 'ZeroStart', provider: 'Zoom', startMs: 0, endMs: now + 1_800_000, status: 'live', autoJoinEnabled: false, canJoin: true, canSkip: false, isPrivate: false },
    { id: 'm-1', bookingId: 'bk-1', title: 'Design Review', provider: 'https://zoom.us/j/123', startMs: now + 600_000, endMs: now + 3_600_000, status: 'upcoming', autoJoinEnabled: true, canJoin: true, canSkip: true, isPrivate: false }
  ];

  // Unlocked + public + allowed
  const unlocked = summarizeXiaoYiNextMeetings(meetings, now, false, true, 'en', 'hub-1', 'mgr-1');
  assert.equal(unlocked.totalCount, 1);
  assert.equal(unlocked.upcomingCount, 1);
  assert.equal(unlocked.redacted, false);
  assert.equal(unlocked.nextMeeting?.title, 'Design Review');
  assert.equal(unlocked.nextMeeting?.provider, 'Zoom');
  assert.match(unlocked.spokenText, /Design Review/);
  assert.doesNotMatch(unlocked.spokenText, /\/j\/123/);
  assert.equal(unlocked.deepLinkUri, 'persona://open?dest=recording&profile=hub-1&manager=mgr-1');

  // Provider URL containing a query credential fails closed completely
  const pwdProvider = summarizeXiaoYiNextMeetings([
    { id: 'm-pwd', bookingId: 'bk-p', title: 'Design Review', provider: 'https://zoom.us/j/123?pwd=hide', startMs: now + 600_000, endMs: now + 3_600_000, status: 'upcoming', autoJoinEnabled: true, canJoin: true, canSkip: true, isPrivate: false }
  ], now, false, true, 'en');
  assert.equal(pwdProvider.redacted, true);
  assert.doesNotMatch(pwdProvider.spokenText, /Design Review|Zoom|pwd=hide/);

  // Locked device hides title & provider completely
  const locked = summarizeXiaoYiNextMeetings(meetings, now, true, true, 'zh-Hans', 'hub-1', 'mgr-1');
  assert.equal(locked.redacted, true);
  assert.equal(locked.nextMeeting?.title, '');
  assert.equal(locked.nextMeeting?.provider, '');
  assert.equal(locked.nextMeeting?.bookingId, '');
  assert.doesNotMatch(locked.spokenText, /Design Review|Zoom/);

  // Recording module disabled surfaces refusal notice
  const recOff = summarizeXiaoYiNextMeetings(meetings, now, false, false, 'en');
  assert.equal(recOff.recordingAllowed, false);
  assert.match(recOff.spokenText, /Meeting recording is off/);

  // Credential in title or conflicting duplicate ID fails closed in both orders
  const secretM = [{ id: 'm-sec', bookingId: 'b', title: 'password=" secretValue99"', provider: 'Teams', startMs: now + 300_000, endMs: now + 1_800_000, status: 'upcoming', autoJoinEnabled: false, canJoin: true, canSkip: true, isPrivate: false }];
  const secSum = summarizeXiaoYiNextMeetings(secretM, now, false, true, 'en');
  assert.equal(secSum.redacted, true);
  assert.doesNotMatch(secSum.spokenText, /secretValue99|Teams/);
  assert.equal(hasSensitiveXiaoYiText('token=",abc123"'), true);

  const pubDup = { id: 'dup', bookingId: 'b1', title: 'BoardSecret', provider: 'Feishu', startMs: now + 300_000, endMs: now + 1_800_000, status: 'upcoming', autoJoinEnabled: false, canJoin: true, canSkip: true, isPrivate: false };
  const privDup = { id: ' dup ', bookingId: 'b2', title: 'BoardSecret', provider: 'Feishu', startMs: now + 600_000, endMs: 0, status: 'upcoming', autoJoinEnabled: false, canJoin: true, canSkip: true, isPrivate: true };
  for (const order of [[pubDup, privDup], [privDup, pubDup]]) {
    const dupSum = summarizeXiaoYiNextMeetings(order, now, false, true, 'en');
    assert.equal(dupSum.redacted, true);
    assert.equal(dupSum.nextMeeting?.title, '');
    assert.doesNotMatch(dupSum.spokenText, /BoardSecret|Feishu/);
  }
});

test('Wave 74: selectXiaoYiMeetingTarget rejects ambiguous, invalid, and unskippable targets', () => {
  const now = 1_700_000_000_000;
  const list = [
    { id: 'ev-1', bookingId: 'bk-1', title: 'Product Sync', provider: 'Zoom', startMs: now + 300_000, endMs: now + 1_800_000, status: 'upcoming', autoJoinEnabled: true, canJoin: true, canSkip: true, isPrivate: false },
    { id: 'ev-2', bookingId: '', title: 'Product Demo', provider: 'Feishu', startMs: now + 600_000, endMs: now + 2_400_000, status: 'upcoming', autoJoinEnabled: false, canJoin: true, canSkip: false, isPrivate: false }
  ];

  assert.equal(selectXiaoYiMeetingTarget(list, 'cancel', '', now).errorCode, 'xiaoyi_invalid_meeting_action');
  assert.equal(selectXiaoYiMeetingTarget(list, 'join', 'Product', now).errorCode, 'xiaoyi_meeting_ambiguous');
  assert.equal(selectXiaoYiMeetingTarget(list, 'skip', 'ev-2', now).errorCode, 'xiaoyi_meeting_not_skippable');
  assert.equal(selectXiaoYiMeetingTarget(list, 'join', 'missing', now).errorCode, 'xiaoyi_meeting_not_found');
  assert.equal(selectXiaoYiMeetingTarget(list, 'skip', 'bk-1', now).ok, true);
  assert.equal(selectXiaoYiMeetingTarget(list, 'join', '', now).meeting?.id, 'ev-1');
  assert.equal(formatXiaoYiError('xiaoyi_meeting_ambiguous').key, 'xiaoyi_meeting_ambiguous');
});

test('Wave 74: summarizeXiaoYiSwarmStatus fences single-swarm links & redacts while locked', () => {
  const one = [{ machine: 'mac-1', session: 's-1', swarmId: 'sw-1', title: 'Core Build', active: true, workingCount: 2, waitingCount: 1, totalCount: 3, doneThreads: 1, totalThreads: 4 }];
  const unlockedOne = summarizeXiaoYiSwarmStatus(one, false, 'en', 'hub-1', 'mgr-1');
  assert.equal(unlockedOne.activeCount, 1);
  assert.equal(unlockedOne.progressPercent, 25);
  assert.equal(unlockedOne.deepLinkUri, 'persona://open?dest=session&profile=hub-1&manager=mgr-1&machine=mac-1&session=s-1');

  const lockedOne = summarizeXiaoYiSwarmStatus(one, true, 'en', 'hub-1', 'mgr-1');
  assert.equal(lockedOne.redacted, true);
  assert.equal(lockedOne.primaryTitle, '');
  assert.equal(lockedOne.deepLinkUri, 'persona://open?dest=agents&profile=hub-1&manager=mgr-1');

  const multi = [
    ...one,
    { machine: 'mac-2', session: 's-2', swarmId: 'sw-2', title: 'QA Fleet', active: true, workingCount: 1, waitingCount: 0, totalCount: 2, doneThreads: 0, totalThreads: 0 }
  ];
  const multiSum = summarizeXiaoYiSwarmStatus(multi, false, 'zh-Hans', 'hub-1', 'mgr-1');
  assert.equal(multiSum.activeCount, 2);
  assert.equal(multiSum.workingCount, 3);
  assert.equal(multiSum.totalWorkers, 5);
  assert.equal(multiSum.deepLinkUri, 'persona://open?dest=agents&profile=hub-1&manager=mgr-1');

  const zeroSum = summarizeXiaoYiSwarmStatus([{ machine: 'm', session: 's', swarmId: 'z', title: 'Z', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 0 }], false, 'en');
  assert.equal(zeroSum.progressPercent, 0);
});

test('Wave 74: planXiaoYiVoiceCapture never auto-sends drafts & gates locked secrets', () => {
  assert.equal(planXiaoYiVoiceCapture('   ', 'todo').errorCode, 'xiaoyi_empty_capture');
  const todo = planXiaoYiVoiceCapture('Review PR 36041', 'todo', 'check CI', false, 'hub-1', 'mgr-1');
  assert.equal(todo.ok, true);
  assert.equal(todo.target, 'todo');
  assert.equal(todo.autoSend, false);
  assert.equal(todo.deepLinkUri, 'persona://open?dest=todos&profile=hub-1&manager=mgr-1');

  const draft = planXiaoYiVoiceCapture('Follow up on release notes', 'draft', '', false, 'hub-1', 'mgr-1');
  assert.equal(draft.ok, true);
  assert.equal(draft.target, 'draft');
  assert.equal(draft.autoSend, false);
  assert.match(draft.deepLinkUri, /^persona:\/\/open\?dest=share&/);
  assert.match(draft.deepLinkUri, /release%20notes/);

  const lockedSecret = planXiaoYiVoiceCapture('api_key=supersecret123', 'draft', '', true);
  assert.equal(lockedSecret.ok, false);
  assert.equal(lockedSecret.errorCode, 'xiaoyi_unlock_required');
  assert.equal(lockedSecret.draftText, '');
});

test('Wave 74: A2A classification & execution across EN/ZH/JA including ambiguity & refusals', async () => {
  assert.equal(classifyA2AIntent('Next meeting').kind, 'next_meeting');
  assert.equal(classifyA2AIntent('下一场会议').kind, 'next_meeting');
  assert.equal(classifyA2AIntent('次の会議').kind, 'next_meeting');
  assert.equal(classifyA2AIntent('skip meeting Design Sync').meetingAction, 'skip');
  assert.equal(classifyA2AIntent('加入会议 Product Sync').meetingAction, 'join');
  assert.equal(classifyA2AIntent('swarm status').kind, 'swarm_status');
  assert.equal(classifyA2AIntent('查看 Swarm 状态').kind, 'swarm_status');
  assert.equal(classifyA2AIntent('voice note as draft: ship tomorrow').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('速记草稿：明天发版').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('语音速记：买牛奶').captureTarget, 'todo');
  // Existing classifications stay untouched
  assert.equal(classifyA2AIntent('add to-do: buy coffee').kind, 'add_todo');
  assert.equal(classifyA2AIntent('start meeting recording').kind, 'start_recording');
  assert.equal(classifyA2AIntent('check status').kind, 'status');

  // Ambiguous meeting returns INPUT_REQUIRED
  const ambigEngine = new XiaoYiA2AEngine(makeBaseBridge({
    async manageMeetingJoin() { throw new Error('xiaoyi_meeting_ambiguous'); }
  }));
  const s1 = makeSink();
  await ambigEngine.handleMethod('Execute', { taskId: 't-1', contextId: 'c-1', userInput: 'join meeting Sync', parts: [], locale: 'en' }, s1);
  assert.equal(s1.statuses.at(-1).state, A2ATaskState.INPUT_REQUIRED);

  // Recording module off rejects meeting join
  const offEngine = new XiaoYiA2AEngine(makeBaseBridge({
    async isRecordingAllowed() { return false; },
    async manageMeetingJoin() { throw new Error('should not be called'); }
  }));
  const s2 = makeSink();
  await offEngine.handleMethod('Execute', { taskId: 't-2', contextId: 'c-2', userInput: 'join meeting Sync', parts: [], locale: 'en' }, s2);
  assert.equal(s2.statuses.at(-1).state, A2ATaskState.REJECTED);
  assert.match(s2.statuses.at(-1).messageText, /Meeting recording is off/);

  // Locked error rejects meeting skip cleanly
  const lockEngine = new XiaoYiA2AEngine(makeBaseBridge({
    async manageMeetingJoin() { throw new Error('xiaoyi_unlock_required'); }
  }));
  const s3 = makeSink();
  await lockEngine.handleMethod('Execute', { taskId: 't-3', contextId: 'c-3', userInput: 'skip meeting Sync', parts: [], locale: 'en' }, s3);
  assert.equal(s3.statuses.at(-1).state, A2ATaskState.REJECTED);

  // Voice capture draft NEVER auto-sends
  const draftEngine = new XiaoYiA2AEngine(makeBaseBridge());
  const s4 = makeSink();
  await draftEngine.handleMethod('Execute', { taskId: 't-4', contextId: 'c-4', userInput: 'save draft: check release', parts: [], locale: 'en' }, s4);
  assert.equal(s4.statuses.at(-1).state, A2ATaskState.COMPLETED);
  assert.equal(s4.artifacts[0].metadata.autoSend, false);
  assert.match(s4.artifacts[0].metadata.deepLinkUri, /dest=share/);

  // Swarm status emits cardType swarm
  const swarmEngine = new XiaoYiA2AEngine(makeBaseBridge({
    async checkSwarmStatus() {
      return summarizeXiaoYiSwarmStatus([{ machine: 'm', session: 's', swarmId: 'sw', title: 'Build', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 1, totalThreads: 2 }], false, 'en');
    }
  }));
  const s5 = makeSink();
  await swarmEngine.handleMethod('Execute', { taskId: 't-5', contextId: 'c-5', userInput: 'swarm status', parts: [], locale: 'en' }, s5);
  assert.equal(s5.statuses.at(-1).state, A2ATaskState.COMPLETED);
  assert.equal(s5.artifacts[0].metadata.cardType, 'swarm');
});

test('Wave 74: 16-intent catalog, backward-compat suggestions, HeadlessHubService guards & 4-locale i18n parity', () => {
  assert.equal(XIAOYI_INTENT_CATALOG.length, 16);
  const byName = new Map(XIAOYI_INTENT_CATALOG.map((d) => [d.intentName, d]));
  assert.equal(byName.get('CheckNextMeeting')?.requiresUnlock, false);
  assert.equal(byName.get('ManageMeetingJoin')?.requiresUnlock, true);
  assert.equal(byName.get('CheckSwarmStatus')?.requiresUnlock, false);
  assert.equal(byName.get('QuickVoiceCapture')?.requiresUnlock, false);

  // Backward-compatible 2-arg call vs 4-arg call
  assert.deepEqual(buildSafeSuggestionSeeds(0, 0).map((s) => s.intentName), ['AskPersona', 'AddPersonaTodo']);
  assert.deepEqual(
    buildSafeSuggestionSeeds(0, 0, 1, 2).map((s) => s.intentName),
    ['CheckNextMeeting', 'CheckSwarmStatus', 'AskPersona', 'AddPersonaTodo']
  );

  // Fail-closed ordering in HeadlessHubService.manageMeetingJoin
  const hubSrc = readFileSync(resolve(MAIN_DIR, 'ets/xiaoyi/HeadlessHubService.ets'), 'utf8');
  const mStart = hubSrc.indexOf('async manageMeetingJoin(');
  const mBody = hubSrc.slice(mStart, mStart + 900);
  const lockIdx = mBody.indexOf("throw new HeadlessHubFailure('xiaoyi_unlock_required')");
  const recIdx = mBody.indexOf('this.assertRecordingModuleAllowed(');
  const connIdx = mBody.indexOf('this.openConnection(');
  assert.ok(lockIdx > 0 && recIdx > lockIdx && connIdx > recIdx, 'manageMeetingJoin must check lock -> recording module -> openConnection');

  // 4-locale i18n parity for new xy2_meeting_*, xy2_swarm_*, xy2_capture_* keys
  const required = [
    'xy2_meeting_joined_receipt',
    'xy2_meeting_skipped_receipt',
    'xy2_meeting_not_found',
    'xy2_meeting_ambiguous',
    'xy2_meeting_not_skippable',
    'xy2_meeting_not_joinable',
    'xy2_swarm_label',
    'xy2_capture_todo_receipt',
    'xy2_capture_draft_receipt'
  ];
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const p = resolve(MAIN_DIR, `resources/${loc}/element/xiaoyi2_lockscreen.json`);
    assert.ok(existsSync(p));
    const json = JSON.parse(readFileSync(p, 'utf8'));
    const map = new Map(json.string.map((e) => [e.name, e.value]));
    for (const k of required) {
      assert.ok(map.get(k)?.trim(), `${loc} missing ${k}`);
    }
  }
});
