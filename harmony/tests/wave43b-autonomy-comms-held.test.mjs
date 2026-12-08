import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = path.resolve(HERE, '..');
const REPO_ROOT = path.resolve(HARMONY_ROOT, '..');
const ETS_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'ets');

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && specifier.startsWith('.')) {
      const target = specifier.endsWith('.ts') ? specifier : specifier + '.ts';
      return { url: new URL(target, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ts') && url.startsWith('file://') && url.includes('/entry/src/main/ets/')) {
      const src = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src, { mode: 'strip' }) };
    }
    return next(url, context);
  }
});

const agentComm = await import(new URL('../entry/src/main/ets/core/AgentCommunication.ts', import.meta.url).href);
const autonomyAudit = await import(new URL('../entry/src/main/ets/core/AutonomyAudit.ts', import.meta.url).href);
const heldMessage = await import(new URL('../entry/src/main/ets/core/HeldMessage.ts', import.meta.url).href);

function readEts(rel) {
  return readFileSync(path.join(ETS_ROOT, rel), 'utf8');
}

function stripComments(src) {
  return src.replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
}

test('AgentCommunication: default-off switch parsing, headers, polling & path encoding', () => {
  assert.equal(agentComm.AGENT_COMM_MESSAGE_MAX_CHARS, 4000);
  assert.equal(agentComm.AGENT_COMM_POLL_INTERVAL_MS, 1500);
  assert.equal(agentComm.AGENT_COMM_POLL_TIMEOUT_MS, 60000);

  // Built-in switch strictly defaults off unless boolean true.
  assert.deepEqual(agentComm.parseOutboundMessagesResponse(undefined), {
    identity: 'bot',
    privacy: '',
    agentCommunication: false,
    approvalId: ''
  });
  assert.equal(agentComm.parseOutboundMessagesResponse({ agent_communication: 'true' }).agentCommunication, false);
  assert.equal(agentComm.parseOutboundMessagesResponse({ agent_communication: null }).agentCommunication, false);
  assert.deepEqual(
    agentComm.parseOutboundMessagesResponse({
      identity: 'user',
      privacy: 'rules_and_model',
      agent_communication: true,
      approval_id: 'ap_1'
    }),
    {
      identity: 'user',
      privacy: 'rules_and_model',
      agentCommunication: true,
      approvalId: 'ap_1'
    }
  );

  assert.equal(agentComm.outboundMessagesPath(), '/api/v1/assistant/outbound-messages');
  assert.equal(agentComm.outboundMessagesPath(' ap/1 '), '/api/v1/assistant/outbound-messages?approval=ap%2F1');
  assert.equal(agentComm.agentCommunicationGrantsPath(), '/api/v1/assistant/standing-authorizations');
  assert.equal(
    agentComm.revokeAgentCommunicationGrantPath('sa/123'),
    '/api/v1/assistant/standing-authorizations/sa%2F123'
  );
  assert.equal(agentComm.agentCommunicationHeaders('   '), undefined);
  assert.deepEqual(agentComm.agentCommunicationHeaders(' mgr_1 '), { 'X-Persona-Manager': 'mgr_1' });

  assert.deepEqual(agentComm.buildToggleAgentCommunicationPayload(true), { agent_communication: true });
  assert.deepEqual(agentComm.buildToggleAgentCommunicationPayload(false), { agent_communication: false });

  assert.deepEqual(agentComm.parseOutboundTogglePostResponse({ status: 'pending', approval_id: 'ap_9' }), {
    status: 'pending',
    approvalId: 'ap_9'
  });
  assert.deepEqual(agentComm.parseOutboundTogglePostResponse({ status: 'unchanged' }), {
    status: 'unchanged',
    approvalId: ''
  });
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'approved' }), 'approved');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'declined' }), 'declined');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'failed' }), 'failed');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'pending' }), 'pending');
  assert.equal(agentComm.parseOutboundApprovalPollResponse({ status: 'other' }), 'unknown');
});

test('AgentCommunication: scoped delegation extraction, filtering, TimeRule deadlines & error classification', () => {
  const nowMs = Date.parse('2026-12-08T10:00:00Z');
  const raw = {
    revision: 7,
    authorizations: [
      {
        id: 'sa_normal_tool',
        actions: ['merge'],
        source: 'chat',
        granted_at: '2026-12-08T08:00:00Z',
        reversible: true
      },
      {
        id: 'sa_comm_1',
        granted_at: '2026-12-08T09:00:00Z',
        reversible: true,
        actions: ['send'],
        source: 'owner_card',
        messages: {
          channel: 'lark',
          target: 'oc_1',
          scenario: 'Deploy updates',
          identity: 'user',
          delegation: {
            machine_id: 'm1',
            session_id: 's1',
            todo_id: 'td_1',
            recipients: ['Alice', 'Alice', 'Release Room'],
            topic: 'Share rollout progress',
            expires_at: '2026-12-08T12:30:00Z',
            allow_groups: true,
            allow_everyone: false
          }
        }
      },
      {
        id: 'sa_comm_expired',
        granted_at: '2026-12-07T09:00:00Z',
        reversible: true,
        messages: {
          identity: 'bot',
          delegation: {
            machine_id: 'm2',
            session_id: 's2',
            todo_id: '',
            recipients: ['Bob'],
            topic: 'Expired update',
            expires_at: '2026-12-08T09:00:00Z',
            allow_groups: false,
            allow_everyone: true
          }
        }
      }
    ]
  };

  const extracted = agentComm.extractAgentCommunicationGrants(raw);
  assert.equal(extracted.revision, 7);
  assert.equal(extracted.grants.length, 2);
  assert.equal(extracted.grants[0].id, 'sa_comm_1');
  assert.deepEqual(extracted.grants[0].delegation.recipients, ['Alice', 'Release Room']);
  assert.equal(extracted.grants[0].identity, 'user');
  assert.equal(extracted.grants[0].delegation.allowGroups, true);
  assert.equal(extracted.grants[0].delegation.allowEveryone, false);

  assert.equal(agentComm.grantDeadlineStatus('2026-12-08T12:30:00Z', nowMs), 'active');
  assert.equal(agentComm.grantDeadlineStatus('2026-12-08T09:00:00Z', nowMs), 'expired');
  assert.equal(agentComm.grantDeadlineStatus('', nowMs), 'none');

  const deadline = agentComm.formatGrantDeadlineDisplay('2026-12-08T12:30:00Z', nowMs, 'en', 'UTC');
  assert.equal(deadline.status, 'active');
  assert.ok(deadline.exactTime.length > 0);
  assert.ok(deadline.aheadText.length > 0);

  assert.equal(
    agentComm.filterAgentCommunicationGrants(extracted.grants, { todoId: 'td_1', nowMs }).length,
    1
  );
  assert.equal(
    agentComm.filterAgentCommunicationGrants(extracted.grants, { machineId: 'm2', sessionId: 's2', nowMs }).length,
    1
  );
  assert.equal(
    agentComm.filterAgentCommunicationGrants(extracted.grants, { includeExpired: false, nowMs }).length,
    1
  );

  const afterRemove = agentComm.removeRevokedAgentCommunicationGrant(extracted.grants, 'sa_comm_1');
  assert.deepEqual(
    afterRemove.map((g) => g.id),
    ['sa_comm_expired']
  );

  assert.equal(agentComm.classifyOutboundError(403, ''), 'forbidden');
  assert.equal(agentComm.classifyOutboundError(409, ''), 'conflict');
  assert.equal(agentComm.classifyOutboundError(400, 'bad_input'), 'bad_request');
  assert.equal(agentComm.classifyOutboundError(503, ''), 'unavailable');
  assert.equal(agentComm.classifyRevokeAgentCommunicationError(404, ''), 'already_removed');
});

test('AutonomyAudit: query builders, all 17 action kinds, TimeRule formatting, rollback & autopull helpers', () => {
  assert.equal(autonomyAudit.AUTONOMOUS_ACTION_KINDS.length, 17);
  for (const kind of autonomyAudit.AUTONOMOUS_ACTION_KINDS) {
    assert.notEqual(autonomyAudit.actionKindLabelKey(kind), 'autonomy_kind_other');
  }
  assert.equal(autonomyAudit.actionKindLabelKey('unknown_future_kind'), 'autonomy_kind_other');

  assert.equal(autonomyAudit.callerRoleLabelKey('main'), 'autonomy_role_main');
  assert.equal(autonomyAudit.callerRoleLabelKey('direction_leader'), 'autonomy_role_direction_leader');
  assert.equal(autonomyAudit.callerRoleLabelKey('background_supervisor'), 'autonomy_role_background_supervisor');
  assert.equal(autonomyAudit.callerRoleLabelKey('supervised_task'), 'autonomy_role_supervised_task');
  assert.equal(autonomyAudit.callerRoleLabelKey('mystery'), 'autonomy_role_unknown');

  assert.equal(autonomyAudit.rollbackStateLabelKey('available'), 'autonomy_state_available');
  assert.equal(autonomyAudit.rollbackStateLabelKey('rolled_back'), 'autonomy_state_rolled_back');
  assert.equal(autonomyAudit.rollbackStateLabelKey('unsupported'), 'autonomy_state_unsupported');

  assert.equal(autonomyAudit.autonomyAuditListPath(), '/api/v1/assistant/autonomy/audit');
  assert.equal(
    autonomyAudit.autonomyAuditListPath({ limit: 25, actionKind: 'persona_settings', callerRole: 'main', reversible: 'true' }),
    '/api/v1/assistant/autonomy/audit?limit=25&action_kind=persona_settings&caller_role=main&reversible=true'
  );
  assert.equal(
    autonomyAudit.autonomyAuditRollbackPath('aud/1'),
    '/api/v1/assistant/autonomy/audit/aud%2F1/rollback'
  );
  assert.deepEqual(autonomyAudit.autonomyAuditHeaders('m_lead'), { 'X-Persona-Manager': 'm_lead' });

  const parsed = autonomyAudit.parseAutonomyAuditListResponse({
    total: 2,
    entries: [
      {
        id: 'aud_1',
        recorded_at: '2026-12-08T09:15:00Z',
        tier: 'autonomous',
        caller_role: 'direction_leader',
        action_kind: 'persona_settings',
        tool_name: 'assistant_settings',
        target: 'assistant.autopull_idle_directions',
        summary: 'Enabled autopull for idle directions',
        before_summary: 'false',
        after_summary: 'true',
        reversible: true,
        rollback_state: 'available'
      },
      {
        id: 'aud_2',
        recorded_at: '2026-12-08T08:00:00Z',
        tier: 'autonomous',
        caller_role: 'background_supervisor',
        action_kind: 'outbound_mail',
        summary: 'Sent status mail',
        reversible: false,
        rollback_state: 'unsupported'
      }
    ]
  });

  assert.equal(parsed.total, 2);
  assert.equal(parsed.entries.length, 2);
  assert.equal(parsed.entries[0].rollbackState, 'available');
  assert.equal(parsed.entries[1].rollbackState, 'unsupported');

  const nowMs = Date.parse('2026-12-08T10:00:00Z');
  const times = autonomyAudit.formatAutonomyAuditTimestamps(parsed.entries[0], nowMs, 'en', 'UTC');
  assert.ok(times.recordedShort.length > 0);
  assert.ok(times.recordedExact.length > 0);

  const rolledBack = autonomyAudit.parseAutonomyRollbackResponse({
    summary: 'Restored autopull_idle_directions to false',
    entry: {
      id: 'aud_1',
      recorded_at: '2026-12-08T09:15:00Z',
      caller_role: 'direction_leader',
      action_kind: 'persona_settings',
      reversible: true,
      rollback_state: 'rolled_back',
      rolled_back_at: '2026-12-08T10:00:00Z'
    }
  });
  const replaced = autonomyAudit.replaceRolledBackEntry(parsed.entries, rolledBack.entry);
  assert.equal(replaced[0].rollbackState, 'rolled_back');
  assert.equal(replaced[1].rollbackState, 'unsupported');

  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(403, '')), 'autonomy_error_forbidden');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(404, '')), 'autonomy_error_not_found');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(400, 'not_reversible')), 'autonomy_error_not_reversible');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(400, 'rollback_escalation_forbidden')), 'autonomy_error_escalation');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(409, 'already_rolled_back')), 'autonomy_error_already_rolled_back');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(409, 'conflict')), 'autonomy_error_conflict');
  assert.equal(autonomyAudit.autonomyAuditErrorKey(autonomyAudit.classifyAutonomyAuditError(503, '')), 'autonomy_error_unavailable');

  assert.equal(autonomyAudit.isAutopullIdleDirectionsSupported({ autopull_idle_directions: false }), true);
  assert.equal(autonomyAudit.isAutopullIdleDirectionsSupported({}), false);
  assert.equal(autonomyAudit.resolveAutopullIdleDirections({ autopull_idle_directions: true }), true);
  assert.equal(autonomyAudit.resolveAutopullIdleDirections({}, false), false);
  assert.deepEqual(autonomyAudit.buildAutopullIdleDirectionsPayload(true), { autopull_idle_directions: true });
});

test('HeldMessage: parsing, causes, sender chips, 6-line fold, pressable payload & summary labels', () => {
  const rawEnvelope = JSON.stringify({
    interaction: {
      dialog: {
        detail: 'Fallback text',
        held: {
          cause: 'mismatch',
          deliver: '1',
          deny: '2',
          from: 'Worker Alpha',
          from_runtime: 'Codex',
          from_session: 'sess_123',
          text: 'Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7'
        }
      }
    }
  });

  const held = heldMessage.parseHeldMessage(rawEnvelope, 'Prompt fallback');
  assert.ok(held);
  assert.equal(held.cause, 'mismatch');
  assert.equal(held.pressable, true);
  assert.equal(heldMessage.heldDisplaySender(held), 'Worker Alpha · Codex');
  assert.deepEqual(heldMessage.heldWhy(held.cause, held.from), {
    key: 'held_why_mismatch',
    from: 'Worker Alpha'
  });
  assert.deepEqual(heldMessage.heldWhy('no_mode', ''), { key: 'held_why_no_mode', from: '' });
  assert.deepEqual(heldMessage.heldWhy('setting', ''), { key: 'held_why_setting', from: '' });
  assert.deepEqual(heldMessage.heldWhy('unexpected', ''), { key: 'held_why_fallback', from: '' });

  const preview = heldMessage.heldMessagePreview(heldMessage.heldBodyText(held), 6);
  assert.equal(preview.truncated, true);
  assert.equal(preview.text.split('\n').length, 6);

  assert.deepEqual(heldMessage.buildHeldResolutionPayload(held, 'deliver'), { option: '1' });
  assert.deepEqual(heldMessage.buildHeldResolutionPayload(held, 'deny'), { option: '2' });
  assert.equal(heldMessage.heldResolutionSummaryKey(held, '1'), 'held_delivered');
  assert.equal(heldMessage.heldResolutionSummaryKey(held, '2'), 'held_not_delivered');
  assert.equal(heldMessage.heldResolutionSummaryKey(held, '3'), '');

  const noKeys = heldMessage.parseHeldMessage({
    dialog: {
      detail: 'Only screen snippet',
      held: { cause: 'setting', deliver: '', deny: '' }
    }
  });
  assert.ok(noKeys);
  assert.equal(noKeys.pressable, false);
  assert.equal(heldMessage.heldBodyText(noKeys), 'Only screen snippet');
  assert.equal(heldMessage.buildHeldResolutionPayload(noKeys, 'deliver'), undefined);

  assert.equal(heldMessage.parseHeldMessage({ dialog: { options: [] } }), undefined);
});

test('Wave 43B 4-locale JSON files share identical keys and have zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = {};
  for (const loc of locales) {
    const dir = path.join(HARMONY_ROOT, 'entry/src/main/resources', loc, 'element');
    const waveFile = path.join(dir, 'wave43b_autonomy_comms_held.json');
    assert.equal(existsSync(waveFile), true, `Missing ${loc} wave43b resource JSON`);
    const waveData = JSON.parse(readFileSync(waveFile, 'utf8'));
    const names = waveData.string.map((entry) => entry.name);
    assert.equal(names.length, new Set(names).size, `Duplicate keys inside ${loc} wave43b JSON`);
    for (const entry of waveData.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `${loc}:${entry.name} non-empty`);
    }
    keySets[loc] = new Set(names);

    const existing = new Set();
    for (const fname of readdirSync(dir)) {
      if (!fname.endsWith('.json') || fname === 'wave43b_autonomy_comms_held.json') continue;
      const other = JSON.parse(readFileSync(path.join(dir, fname), 'utf8'));
      for (const item of other.string || []) {
        existing.add(item.name);
      }
    }
    const collisions = names.filter((name) => existing.has(name));
    assert.deepEqual(collisions, [], `Collisions in ${loc}: ${collisions.join(', ')}`);
  }

  for (const loc of locales.slice(1)) {
    assert.deepEqual([...keySets[loc]].sort(), [...keySets.base].sort(), `${loc} keys differ from base`);
  }
});

test('Wave 43B UI components obey Colors/Tokens, fontScale, FlexWrap, ForEach key & cross-client rules', () => {
  const ownedCode = [
    'core/AgentCommunication.ts',
    'core/AutonomyAudit.ts',
    'core/HeldMessage.ts',
    'components/AgentCommunicationScopesCard.ets',
    'components/AutonomyAuditSheet.ets',
    'components/HeldMessageCard.ets',
    'components/PhoneAgentSettingsPage.ets',
    'components/SettingsV2View.ets',
    'components/SettingsV2Subpages.ets',
    'components/InteractionDecisionForm.ets',
    'components/AgentPendingCards.ets',
    'components/CardDetailsSheet.ets'
  ];

  for (const rel of ownedCode) {
    const clean = stripComments(readEts(rel));
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(clean), false, `${rel} must contain no raw #hex colors`);
  }

  // SettingsV2Subpages.ets must NEVER use JSON.stringify (wave40b compatibility).
  const subpagesSrc = readEts('components/SettingsV2Subpages.ets');
  assert.equal(subpagesSrc.includes('JSON.stringify'), false);
  assert.match(subpagesSrc, /export struct OutboundSafetySettingsSection/);
  assert.match(subpagesSrc, /export struct AutonomyAutomationSettingsSection/);

  for (const rel of [
    'components/AgentCommunicationScopesCard.ets',
    'components/AutonomyAuditSheet.ets',
    'components/HeldMessageCard.ets'
  ]) {
    const src = readEts(rel);
    const flexBlocks = src.match(/Flex\(\{[\s\S]*?\}\)/g) || [];
    for (const block of flexBlocks) {
      assert.match(block, /wrap:\s*FlexWrap\.Wrap/, `${rel} Flex missing FlexWrap.Wrap`);
      assert.match(block, /alignContent:\s*FlexAlign\.Center/, `${rel} Flex missing alignContent: FlexAlign.Center`);
    }
    const forEachBlocks = src.match(/ForEach\([\s\S]*?\n\s*\)/g) || [];
    for (const block of forEachBlocks) {
      assert.equal(block.includes('JSON.stringify'), false, `${rel} ForEach must not use JSON.stringify in keys`);
    }
  }

  // Verify settings and held integration wiring.
  const v2ViewSrc = readEts('components/SettingsV2View.ets');
  assert.match(v2ViewSrc, /this\.category === 'safety'[\s\S]*OutboundSafetySettingsSection/);
  assert.match(v2ViewSrc, /this\.category === 'automation'[\s\S]*AutonomyAutomationSettingsSection/);

  const agentSettingsSrc = readEts('components/PhoneAgentSettingsPage.ets');
  assert.match(agentSettingsSrc, /saveAutopullIdleDirections/);
  assert.match(agentSettingsSrc, /AutonomyAuditSheet/);
  assert.match(agentSettingsSrc, /AgentCommunicationScopesCard/);

  const formSrc = readEts('components/InteractionDecisionForm.ets');
  assert.match(formSrc, /HeldMessageCard\(/);
  assert.match(formSrc, /heldResolutionSummaryKey/);
  assert.match(formSrc, /aboutToDisappear[\s\S]*this\.clearSecrets\(\)/);

  const pendingSrc = readEts('components/AgentPendingCards.ets');
  assert.match(pendingSrc, /parseHeldMessage/);

  const detailsSrc = readEts('components/CardDetailsSheet.ets');
  assert.match(detailsSrc, /senderText:\s*string\s*=\s*''/);

  const trackingYaml = readFileSync(path.join(REPO_ROOT, 'spec/cross-client-tracking.yaml'), 'utf8');
  assert.match(trackingYaml, /id:\s*agent-communication-grants[\s\S]*harmony:\s*\n\s*status:\s*experiment/);
});
