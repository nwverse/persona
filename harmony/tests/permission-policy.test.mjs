import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.endsWith('/core/PhoneSettingsPermissions') ||
      specifier.endsWith('/core/IdleCloseSettings') ||
      specifier.endsWith('/core/AutomationGovernanceGuards') ||
      specifier.endsWith('/core/UnifiedPermissionTier') ||
      specifier.endsWith('/core/PermissionPolicy')
    ) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/PhoneAgentSettings.ets') && specifier === './Wire') {
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const policy = await import('../entry/src/main/ets/core/PermissionPolicy.ts');
const copy = await import('../entry/src/main/ets/core/SettingsCopy.ts');
const { PhoneAgentSettings } = await import('../entry/src/main/ets/models/PhoneAgentSettings.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

const harmonyRoot = resolve(import.meta.dirname, '..');
const etsRoot = resolve(harmonyRoot, 'entry/src/main/ets');
const resRoot = resolve(harmonyRoot, 'entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

function strictPolicy() {
  return {
    trigger: { automation_tier: 'draft', external_tier: 'ignore' },
    workspace: { tier: 'ask_every_time', confirm_high_risk_changes: true },
    personal: {
      money_spending: { tier: 'ask_every_time', scope: {} },
      health_privacy: { tier: 'ask_every_time', scope: {} },
      speaking_as_owner: { tier: 'ask_every_time', scope: {} }
    },
    credentials: {
      passwords_login: { tier: 'owner_isolated_only' },
      second_factor: { tier: 'owner_isolated_only' },
      device_physical_lock: { tier: 'owner_isolated_only' },
      policy_settings_mutation: { tier: 'owner_isolated_only' }
    }
  };
}

function developerPolicy() {
  const p = strictPolicy();
  p.preset = 'developer_velocity';
  p.trigger.automation_tier = 'rule_allowlist';
  p.trigger.external_tier = 'read_only_draft';
  p.workspace.tier = 'full_access';
  return p;
}

function serverView(policyBlock, migration, preset) {
  const block = JSON.parse(JSON.stringify(policyBlock));
  if (preset) block.preset = preset;
  return {
    manager: 'work',
    permission_tier: 'default',
    permission_tier_explicit: true,
    permission_policy: block,
    permission_migration: migration || { source: 'explicit_policy', legacy_mixed: false, reconciliation_required: false }
  };
}

function makeHarness(request) {
  const calls = [];
  const state = { generation: 1, scope: 'work', manager: 'work' };
  const accepted = [];
  let refreshed = 0;
  const repository = {
    async call(path, verb = 'GET', body = {}, op = '', admit) {
      calls.push({ path, verb, body });
      return request(path, verb, body, admit);
    }
  };
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: state.manager },
    machines: [],
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (gen, scope) => gen === state.generation && scope === state.scope,
    acceptAssistantSettings: (row) => accepted.push(row),
    refreshAssistantSettings: async () => { refreshed += 1; },
    repo: () => repository
  };
  return { model, state, calls, accepted, getRefreshed: () => refreshed };
}

test('3+1 wire decode/encode round-trip preserves server projection and writes only changed fields', () => {
  const raw = serverView(developerPolicy(), undefined, 'developer_velocity');
  const state = policy.decodePermissionPolicyState(raw);
  assert.equal(state.available, true);
  assert.equal(state.preset, 'developer_velocity');
  assert.equal(state.presetKnown, true);
  assert.deepEqual(state.unknownFields, []);
  assert.equal(state.policy.workspace.tier, 'full_access');
  assert.equal(state.policy.workspace.confirmHighRiskChanges, true);
  assert.equal(state.policy.trigger.automationTier, 'rule_allowlist');
  assert.equal(state.policy.trigger.externalTier, 'read_only_draft');
  assert.equal(state.policy.personal.speakingAsOwner.tier, 'ask_every_time');
  assert.equal(state.policy.credentials.policySettingsMutation.tier, 'owner_isolated_only');
  assert.equal(policy.permissionPolicyDraftPreset(state, policy.draftFromPermissionState(state)), 'developer_velocity');

  // Explicit block patch names only the changed field.
  let draft = policy.draftFromPermissionState(state);
  assert.equal(policy.permissionPolicyDraftDirty(state, draft), false);
  draft = policy.setDraftPersonalTier(draft, 'speaking_as_owner', 'auto_within_scope');
  assert.equal(policy.permissionPolicyDraftDirty(state, draft), true);
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, draft), {
    personal: { speaking_as_owner: { tier: 'auto_within_scope' } }
  });

  // Round-trip: apply that patch to the server fixture and decode again.
  const merged = JSON.parse(JSON.stringify(developerPolicy()));
  merged.preset = 'custom';
  merged.personal.speaking_as_owner.tier = 'auto_within_scope';
  const after = policy.decodePermissionPolicyState(serverView(merged, undefined, 'custom'));
  assert.equal(after.available, true);
  assert.equal(after.preset, 'custom');
  assert.equal(policy.permissionPolicyValuesEqual(after.policy, draft.policy), true);
  assert.equal(policy.permissionPolicyDraftDirty(after, policy.draftFromPermissionState(after)), false);

  // Workspace changes carry both tier and the high-risk confirmation flag.
  let wsDraft = policy.setDraftWorkspaceTier(policy.draftFromPermissionState(state), 'auto_edit');
  assert.equal(wsDraft.policy.workspace.confirmHighRiskChanges, true);
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, wsDraft), {
    workspace: { tier: 'auto_edit', confirm_high_risk_changes: true }
  });

  // Confirm-high-risk toggle is meaningful only under full access.
  let toggleDraft = policy.setDraftConfirmHighRisk(policy.draftFromPermissionState(state), false);
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, toggleDraft), {
    workspace: { tier: 'full_access', confirm_high_risk_changes: false }
  });
  const lowered = policy.setDraftWorkspaceTier(toggleDraft, 'ask_every_time');
  assert.equal(lowered.policy.workspace.confirmHighRiskChanges, true);
  const forced = policy.setDraftConfirmHighRisk(policy.draftFromPermissionState(policy.decodePermissionPolicyState(serverView(strictPolicy(), undefined, 'strict_control'))), false);
  assert.equal(forced.policy.workspace.confirmHighRiskChanges, true);
  assert.equal(policy.permissionPolicyDraftDirty(policy.decodePermissionPolicyState(serverView(strictPolicy(), undefined, 'strict_control')), forced), false);

  // Preset writes send the preset name and express every block's target shape.
  let presetDraft = policy.selectPermissionPresetInDraft(policy.draftFromPermissionState(state), 'full_custody');
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, presetDraft), { preset: 'full_custody' });
  assert.equal(policy.permissionPolicyDraftEscalates(state, presetDraft), true);
  assert.equal(presetDraft.policy.workspace.confirmHighRiskChanges, false);
  assert.equal(presetDraft.policy.personal.moneySpending.tier, 'full_delegation');
  assert.equal(presetDraft.policy.credentials.secondFactor.tier, 'full_delegation');
  assert.equal(presetDraft.policy.trigger.externalTier, 'full_delegation');
  const downgrade = policy.selectPermissionPresetInDraft(policy.draftFromPermissionState(state), 'strict_control');
  assert.equal(policy.permissionPolicyDraftEscalates(state, downgrade), false);
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, downgrade), { preset: 'strict_control' });

  // Re-confirm payload re-states the projected workspace block without changing authority.
  assert.deepEqual(policy.buildPermissionPolicyReconfirmPayload(state), {
    workspace: { tier: 'full_access', confirm_high_risk_changes: true }
  });
  assert.equal(policy.permissionPolicyEscalates(state.policy, state.policy), false);
  assert.equal(policy.isPermissionPolicyConfirmationRequiredError(400, 'permission_policy_confirmation_required'), true);
  assert.equal(policy.isPermissionPolicyConfirmationRequiredError(400, 'full_access_confirmation_required'), false);
  assert.equal(policy.verifyPermissionPolicyEcho(serverView(strictPolicy(), undefined, 'strict_control'), 'work'), true);
  assert.equal(policy.verifyPermissionPolicyEcho(serverView(strictPolicy(), undefined, 'strict_control'), 'other'), false);
  assert.equal(policy.verifyPermissionPolicyEcho({ manager: 'work' }, 'work'), false);
});

test('N-1 fallback: older managers without permission_policy keep legacy fallback and read-only summary', () => {
  const legacy = policy.decodePermissionPolicyState({ manager: 'assistant', permission_tier: 'auto', default_permission_mode: 'auto' });
  assert.equal(legacy.available, false);
  assert.equal(legacy.migration.present, false);
  assert.equal(policy.permissionPolicyDraftDirty(legacy, policy.draftFromPermissionState(legacy)), false);
  assert.equal(policy.buildPermissionPolicyWritePayload(legacy, policy.draftFromPermissionState(legacy)), null);
  assert.equal(policy.buildPermissionPolicyReconfirmPayload(legacy), null);
  assert.equal(policy.permissionPolicyMigrationNeedsReview(legacy), false);
  assert.deepEqual(policy.permissionPolicyReadOnlySummaryKeys(legacy, 'assistant_feed_permission_auto'), {
    available: false,
    presetKey: 'assistant_feed_permission_auto',
    detailKey: ''
  });
  const summary = policy.permissionPolicyReadOnlySummaryKeys(policy.decodePermissionPolicyState(serverView(developerPolicy(), undefined, 'developer_velocity')), 'fallback');
  assert.deepEqual(summary, {
    available: true,
    presetKey: 'permission_policy_preset_developer_velocity',
    detailKey: 'permission_policy_workspace_label_full_access'
  });
});

test('unknown and newer server enum values degrade to plain-language custom labels without crashing or leaking raw tokens', () => {
  const raw = serverView(developerPolicy(), {
    source: 'legacy_mixed',
    legacy_mixed: true,
    reconciliation_required: true,
    reasons: ['RAW_REASON_TOKEN_SHOULD_NOT_LEAK'],
    warnings: ['RAW_WARNING_TOKEN_SHOULD_NOT_LEAK']
  }, 'future_preset');
  raw.permission_policy.workspace.tier = 'future_workspace_level';
  raw.permission_policy.trigger.automation_tier = 'future_automation_level';
  raw.permission_policy.trigger.external_tier = 'future_external_level';
  raw.permission_policy.personal.money_spending.tier = 'future_personal_level';
  raw.permission_policy.credentials.passwords_login.tier = 'future_credential_level';
  const state = policy.decodePermissionPolicyState(raw);
  assert.equal(state.available, true);
  assert.equal(state.preset, 'custom');
  assert.equal(state.presetKnown, false);
  assert.equal(state.unknownFields.includes('workspace.tier'), true);
  assert.equal(state.unknownFields.includes('trigger.automation_tier'), true);
  assert.equal(state.unknownFields.includes('trigger.external_tier'), true);
  assert.equal(state.unknownFields.includes('personal.money_spending.tier'), true);
  assert.equal(state.unknownFields.includes('credentials.passwords_login.tier'), true);
  assert.equal(policy.permissionPresetLabelKey(state.preset, state.presetKnown), 'permission_policy_preset_custom');
  assert.equal(policy.permissionPolicyDraftPreset(state, policy.draftFromPermissionState(state)), 'custom');
  const readOnlySummary = policy.permissionPolicyReadOnlySummaryKeys(state, 'fallback');
  assert.equal(readOnlySummary.available, true);
  assert.equal(readOnlySummary.presetKey, 'permission_policy_preset_custom');
  assert.equal(readOnlySummary.detailKey, 'permission_policy_value_custom');
  assert.equal(policy.permissionPolicyFieldLabelKey(state, 'workspace.tier', policy.permissionWorkspaceTierLabelKey(state.policy.workspace.tier)), 'permission_policy_value_custom');
  assert.equal(policy.permissionPolicyFieldDescKey(state, 'workspace.tier', 'x'), 'permission_policy_value_custom_desc');
  const serialized = JSON.stringify(state);
  for (const leaked of ['future_preset', 'future_workspace_level', 'future_automation_level', 'future_external_level',
    'future_personal_level', 'future_credential_level', 'RAW_REASON_TOKEN_SHOULD_NOT_LEAK', 'RAW_WARNING_TOKEN_SHOULD_NOT_LEAK']) {
    assert.equal(serialized.includes(leaked), false, `state must not retain raw server token ${leaked}`);
  }
  // Migration flags and boolean presence are retained, raw text is not.
  assert.equal(state.migration.present, true);
  assert.equal(state.migration.source, 'legacy_mixed');
  assert.equal(state.migration.legacyMixed, true);
  assert.equal(state.migration.reconciliationRequired, true);
  assert.equal(state.migration.hasReasons, true);
  assert.equal(state.migration.hasWarnings, true);
  assert.equal(policy.permissionPolicyMigrationNeedsReview(state), true);

  // Unknown values cannot be reconfirmed as a full patch; edits escalate conservatively.
  assert.equal(policy.buildPermissionPolicyReconfirmPayload(state), null);
  const draft = policy.setDraftWorkspaceTier(policy.draftFromPermissionState(state), 'auto_edit');
  assert.equal(policy.permissionPolicyDraftEscalates(state, draft), true);
  // Resolving one unknown field sends that field only; untouched unknown fields stay server-side.
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, draft), {
    workspace: { tier: 'auto_edit', confirm_high_risk_changes: true }
  });
  const resolved = policy.setDraftPersonalTier(draft, 'money_spending', 'ask_every_time');
  assert.deepEqual(policy.buildPermissionPolicyWritePayload(state, resolved), {
    workspace: { tier: 'auto_edit', confirm_high_risk_changes: true },
    personal: { money_spending: { tier: 'ask_every_time' } }
  });
  // Strict control remains an explicit one-click downgrade even with unknown newer values.
  const strictPreset = policy.selectPermissionPresetInDraft(policy.draftFromPermissionState(state), 'strict_control');
  assert.equal(policy.permissionPolicyDraftEscalates(state, strictPreset), false);

  // Unknown migration source degrades without exposing the raw enum.
  const unknownMigration = policy.decodePermissionPolicyState(serverView(strictPolicy(), { source: 'future_source', legacy_mixed: false, reconciliation_required: false }, 'strict_control'));
  assert.equal(unknownMigration.migration.source, 'unknown');
  assert.equal(unknownMigration.migration.sourceKnown, false);
  assert.equal(policy.permissionPolicyMigrationNeedsReview(unknownMigration), false);
});

test('migration review flags cover legacy migration, mixed state, invalid stored policy and explicit policy', () => {
  for (const source of ['legacy_migration', 'legacy_mixed', 'invalid_stored_policy']) {
    const state = policy.decodePermissionPolicyState(serverView(strictPolicy(), {
      source,
      legacy_mixed: source === 'legacy_mixed',
      reconciliation_required: source !== 'legacy_migration',
      reasons: ['x'],
      warnings: ['y']
    }, 'strict_control'));
    assert.equal(policy.permissionPolicyMigrationNeedsReview(state), true, source);
  }
  const explicit = policy.decodePermissionPolicyState(serverView(strictPolicy(), undefined, 'strict_control'));
  assert.equal(policy.permissionPolicyMigrationNeedsReview(explicit), false);
});

test('PhoneAgentSettings enforces unsaved-vs-saved, confirm_autonomous escalation, authoritative sync, and migration actions', async () => {
  let serverPolicy = strictPolicy();
  let serverPreset = 'strict_control';
  let serverMigration = { source: 'legacy_mixed', legacy_mixed: true, reconciliation_required: true, reasons: ['r'], warnings: ['w'] };
  let mode = 'ok';
  let serverReceivedConfirm = false;
  const env = makeHarness(async (path, verb, body) => {
    assert.equal(path, '/api/v1/assistant');
    if (verb === 'GET') return serverView(serverPolicy, serverMigration, serverPreset);
    if (mode === 'reject_confirm' || mode === 'server_requires_confirm') {
      if (body.confirm_autonomous !== true) {
        throw Object.assign(new Error('permission_policy_confirmation_required'), {
          status: 400,
          code: 'permission_policy_confirmation_required'
        });
      }
    }
    if (mode === 'bad_echo') return { manager: 'work' };
    serverReceivedConfirm = body.confirm_autonomous === true;
    const patch = body.permission_policy;
    if (patch.preset) {
      serverPreset = patch.preset;
      serverPolicy = patch.preset === 'strict_control' ? strictPolicy() : developerPolicy();
      if (patch.preset === 'strict_control') {
        serverPolicy = strictPolicy();
        serverPolicy.preset = 'strict_control';
      }
    } else if (patch.workspace) {
      serverPolicy.workspace.tier = patch.workspace.tier;
      serverPolicy.workspace.confirm_high_risk_changes = patch.workspace.confirm_high_risk_changes;
      serverPreset = 'custom';
    }
    serverMigration = { source: 'explicit_policy', legacy_mixed: false, reconciliation_required: false };
    return serverView(serverPolicy, serverMigration, serverPreset);
  });
  const form = new PhoneAgentSettings();
  await form.open(env.model, 'phone_default_permissions');
  assert.equal(form.permissionPolicyState().available, true);
  assert.equal(form.permissionPolicyDirty(), false);
  assert.equal(form.permissionPolicyState().migration.legacyMixed, true);

  // Local edits are unsaved drafts: saved data and server state do not change yet.
  form.setPermissionPolicyWorkspaceTier('auto_edit');
  assert.equal(form.permissionPolicyDirty(), true);
  assert.equal(form.permissionPolicyState().policy.workspace.tier, 'ask_every_time');
  assert.equal(form.permissionPolicyEscalationRequired(), true);
  const beforeCalls = env.calls.length;
  assert.equal(await form.savePermissionPolicy(false), false);
  assert.equal(env.calls.length, beforeCalls, 'escalating draft must not send an unconfirmed write');
  assert.equal(form.permissionPolicyConfirmationRequired, true);
  assert.equal(form.permissionPolicyNotice, 'permission_policy_confirm_required');
  assert.equal(form.permissionPolicyDirty(), true);

  // Confirming sends confirm_autonomous and adopts the authoritative server response.
  assert.equal(await form.confirmPendingPermissionPolicySave(), true);
  const confirmedWrite = env.calls.at(-1);
  assert.deepEqual(confirmedWrite.body, {
    permission_policy: { workspace: { tier: 'auto_edit', confirm_high_risk_changes: true } },
    confirm_autonomous: true
  });
  assert.equal(serverReceivedConfirm, true);
  assert.equal(form.permissionPolicyNotice, '');
  assert.equal(form.permissionPolicyConfirmationRequired, false);
  assert.equal(form.permissionPolicyDirty(), false);
  assert.equal(form.permissionPolicyState().policy.workspace.tier, 'auto_edit');
  assert.equal(form.permissionPolicyState().migration.source, 'explicit_policy');
  assert.equal(env.accepted.length, 1);
  assert.equal(env.getRefreshed(), 1);

  // Non-escalating downgrade saves without confirm_autonomous; server preset 'custom' is synced.
  form.setPermissionPolicyWorkspaceTier('ask_every_time');
  assert.equal(form.permissionPolicyEscalationRequired(), false);
  assert.equal(await form.savePermissionPolicy(false), true);
  assert.deepEqual(env.calls.at(-1).body, {
    permission_policy: { workspace: { tier: 'ask_every_time', confirm_high_risk_changes: true } }
  });
  assert.equal(form.permissionPolicyState().preset, 'custom');
  assert.equal(form.permissionPolicyDirty(), false);
  assert.equal(form.permissionPolicyConfirmationRequired, false);

  // Failed echo never marks the draft saved.
  form.setPermissionPolicyPersonalTier('health_privacy', 'auto_within_scope');
  assert.equal(form.permissionPolicyDirty(), true);
  mode = 'bad_echo';
  assert.equal(await form.savePermissionPolicy(true), false);
  assert.equal(form.permissionPolicyNotice, 'permission_policy_save_failed');
  assert.equal(form.permissionPolicyDirty(), true);
  assert.equal(form.permissionPolicyState().policy.personal.healthPrivacy.tier, 'ask_every_time');
  form.discardPermissionPolicyDraft();
  assert.equal(form.permissionPolicyDirty(), false);
  mode = 'ok';

  // Server 400 permission_policy_confirmation_required on a quick migration action retries with confirmation.
  mode = 'server_requires_confirm';
  form.discardPermissionPolicyDraft();
  serverPolicy = strictPolicy();
  serverPreset = 'strict_control';
  serverMigration = { source: 'legacy_mixed', legacy_mixed: true, reconciliation_required: true };
  await form.read();
  assert.equal(form.permissionPolicyState().migration.legacyMixed, true);
  // Migration quick actions never silently drop an unsaved draft.
  form.setPermissionPolicyWorkspaceTier('auto_edit');
  const beforeDirtyAction = env.calls.length;
  assert.equal(await form.applyPermissionPolicyMigrationAction('reconfirm'), false);
  assert.equal(env.calls.length, beforeDirtyAction);
  form.discardPermissionPolicyDraft();
  assert.equal(await form.applyPermissionPolicyMigrationAction('reconfirm'), false);
  assert.equal(form.permissionPolicyConfirmationRequired, true);
  assert.deepEqual(env.calls.at(-1).body, {
    permission_policy: { workspace: { tier: 'ask_every_time', confirm_high_risk_changes: true } }
  });
  assert.equal(await form.confirmPendingPermissionPolicySave(), true);
  assert.deepEqual(env.calls.at(-1).body, {
    permission_policy: { workspace: { tier: 'ask_every_time', confirm_high_risk_changes: true } },
    confirm_autonomous: true
  });
  assert.equal(form.permissionPolicyState().migration.source, 'explicit_policy');
  mode = 'ok';

  // One-click downgrade sends the Strict control preset and clears the migration banner.
  serverPolicy = developerPolicy();
  serverPreset = 'developer_velocity';
  serverMigration = { source: 'legacy_migration', legacy_mixed: false, reconciliation_required: true };
  await form.read();
  assert.equal(form.permissionPolicyState().preset, 'developer_velocity');
  assert.equal(await form.applyPermissionPolicyMigrationAction('strict_control'), true);
  assert.deepEqual(env.calls.at(-1).body, { permission_policy: { preset: 'strict_control' } });
  assert.equal(form.permissionPolicyState().preset, 'strict_control');
  assert.equal(form.permissionPolicyState().migration.source, 'explicit_policy');
  assert.equal(form.permissionPolicyDirty(), false);
});

test('Automation alignment: managed read-only summary for unified/3+1 managers with gated legacy fallback', () => {
  const pageSrc = readFileSync(resolve(etsRoot, 'components/PhoneAgentSettingsPage.ets'), 'utf8');
  assert.match(pageSrc, /settings\.agent\.orchestration\.managed/);
  assert.match(pageSrc, /permissionPolicyReadOnlySummaryKeys/);
  assert.match(pageSrc, /permissionPolicySummaryText\(\)/);
  assert.match(pageSrc, /openUnifiedPermissions\(\)/);
  assert.match(pageSrc, /settings\.agent\.park_watch_managed/);
  assert.match(pageSrc, /key === 'park_watch_auto_approve' && this\.hasUnifiedPermissionTier\(\)/);
  assert.match(pageSrc, /key === 'park_watch_auto_approve' && this\.form\.permissionPolicyState\(\)\.available/);
  assert.match(pageSrc, /if \(\(this\.hasUnifiedPermissionTier\(\) \|\| this\.form\.permissionPolicyState\(\)\.available\) && !this\.model\.demo\)/);
  // Unified-tier and 3+1 managers get the managed row only; legacy write controls render
  // exclusively in the else branch for older managers with neither projection.
  const sectionStart = pageSrc.indexOf("if (this.page==='phone_agent_followup') Column({space:Tokens.spaceS}) {");
  assert.ok(sectionStart > 0);
  const section = pageSrc.slice(sectionStart);
  const gate = "if (this.hasUnifiedPermissionTier() || this.form.permissionPolicyState().available || !isKnownOrchestrationPolicy(this.currentOrchestrationPolicy())) {";
  const gateIndex = section.indexOf(gate);
  const elseIndex = section.indexOf('} else {', gateIndex);
  const managedIndex = section.indexOf('settings.agent.orchestration.managed');
  const legacySelectorIndex = section.indexOf('onSelectOrchestrationTier(tier)');
  const legacyConfirmIndex = section.indexOf('autonomousConfirmSheetBuilder');
  assert.ok(gateIndex >= 0, 'missing legacy fallback gate');
  assert.ok(elseIndex > gateIndex, 'missing legacy fallback else branch');
  assert.ok(managedIndex > gateIndex && managedIndex < elseIndex, 'managed summary must render in the unified branch');
  assert.ok(legacySelectorIndex > elseIndex, 'guided/autonomous selector must stay gated to legacy fallback');
  assert.ok(legacyConfirmIndex > 0, 'legacy autonomous confirmation sheet must remain for fallback');
  assert.match(pageSrc, /isKnownOrchestrationPolicy\(this\.currentOrchestrationPolicy\(\)\)/);
  // The retired model-led notice card must render only in the legacy fallback branch.
  const promptSlimIndex = section.indexOf("if (promptSlimRows(this.form.data).length > 0) {", elseIndex);
  const noticeIndex = section.indexOf('hasModelLedRetiredNotice(this.form.data)', elseIndex);
  const noticeCardIndex = section.indexOf("settings.agent.orchestration.notice'", elseIndex);
  assert.ok(promptSlimIndex > elseIndex, 'missing prompt-slim boundary after legacy fallback');
  assert.ok(noticeIndex > elseIndex && noticeIndex < promptSlimIndex, 'model-led notice must stay inside legacy fallback else branch');
  assert.ok(noticeCardIndex > elseIndex && noticeCardIndex < promptSlimIndex, 'model-led notice card id must stay inside legacy fallback else branch');
  assert.equal((pageSrc.match(/hasModelLedRetiredNotice\(this\.form\.data\)/g) || []).length, 1);
  assert.equal((pageSrc.match(/settings\.agent\.orchestration\.notice'/g) || []).length, 1);
  const unifiedBranch = section.slice(gateIndex, elseIndex);
  assert.equal(unifiedBranch.includes('hasModelLedRetiredNotice'), false, 'managed branch must not render the legacy model-led notice');
  assert.equal(unifiedBranch.includes('orchestration_policy_model_led_retired'), false, 'managed branch must not mention the retired legacy notice');
});

test('Permissions home renders the unified 4-block 3+1 policy with presets, migration actions and N-1 fallback', () => {
  const parentSrc = readFileSync(resolve(etsRoot, 'components/PhoneDefaultPermissionSection.ets'), 'utf8');
  const src = readFileSync(resolve(etsRoot, 'components/settings/PermissionPolicyHomeSection.ets'), 'utf8');
  for (const marker of [
    'if (this.policyAvailable)',
    'PermissionPolicyHomeSection',
    'else {',
    'this.legacySections()',
    'if (this.unifiedTierSupported)',
    'settings.unified_permission_tier',
    'settings.unified_permission.unpersisted',
    'settings.unified_permission.full_confirm.submit',
    'settings.supervision_scope'
  ]) {
    assert.ok(parentSrc.includes(marker), `missing permissions home parent marker: ${marker}`);
  }
  for (const marker of [
    'settings.permission_policy_home',
    'settings.permission_policy.preset.',
    'settings.permission_policy.workspace.',
    'settings.permission_policy.confirm_high_risk',
    'settings.permission_policy.personal.',
    'settings.permission_policy.credential.',
    'settings.permission_policy.automation.',
    'settings.permission_policy.external.',
    'settings.permission_policy.unsaved',
    'settings.permission_policy.save',
    'settings.permission_policy.discard',
    'settings.permission_policy.migration_banner',
    'settings.permission_policy.migration.reconfirm',
    'settings.permission_policy.migration.downgrade',
    'settings.permission_policy.boundaries',
    'settings.permission_policy.scope_notes',
    'settings.permission_policy.confirm.submit',
    'private policyConfirmSheetBuilder',
    'permission_policy_boundary_read_only',
    'permission_policy_boundary_irreversible',
    'permission_policy_boundary_credentials',
    'permission_policy_boundary_physical_lock',
    'permission_policy_boundary_privacy_outbound',
    'permission_policy_scope_global',
    'permission_policy_scope_session',
    'permission_policy_scope_launcher',
    'permission_policy_scope_legacy',
    'permission_policy_migration_reconfirm',
    'permission_policy_migration_downgrade',
    ".id('settings.permission_policy.supervision_scope')",
    ".id('settings.permission_policy.supervision_scope.'+scope)",
    ".id('settings.permission_policy.supervision')",
    'setAgentCardSupervision',
    'supervisionScopeOf'
  ]) {
    assert.ok(src.includes(marker), `missing unified permissions home marker: ${marker}`);
  }
  assert.match(parentSrc, /onDisappear:\s*\(\)\s*=>\s*\{[\s\S]*this\.radioEpoch\+\+;/);
  const confirmSheetBlock = src.slice(src.indexOf('policyConfirmSheetBuilder'));
  assert.equal(confirmSheetBlock.includes('reasons'), false);
  assert.equal(confirmSheetBlock.includes('warnings'), false);
  const coreSrc = readFileSync(resolve(etsRoot, 'core/PermissionPolicy.ts'), 'utf8');
  assert.equal(/@Component|@Builder|from '@kit\./.test(coreSrc), false, 'PermissionPolicy core must stay pure TypeScript');
  assert.equal(coreSrc.includes('reasons['), false);
});

test('copy-settings keeps the exact 5-boolean boundary and never copies permission tiers', () => {
  const expected = [
    'main_tasks_quiet',
    'supervised_tasks_quiet_unread',
    'main_background_folded',
    'recent_task_chats',
    'idle_auto_compact'
  ];
  assert.deepEqual([...copy.PORTABLE_COPY_KEYS], expected);
  assert.equal(copy.PORTABLE_COPY_KEYS.length, 5);
  for (const forbidden of ['permission_policy', 'permission_tier', 'orchestration_policy', 'bypassPermissions',
    'workspace', 'personal', 'credentials', 'trigger', 'default_permission_mode', 'confirm_high_risk_changes']) {
    assert.equal(copy.isPortableCopyKey(forbidden), false, `${forbidden} must not be portable`);
  }
  assert.deepEqual(
    copy.sanitizePortableCopyKeys(['main_tasks_quiet', 'permission_policy', 'permission_tier', 'idle_auto_compact']),
    ['main_tasks_quiet', 'idle_auto_compact']
  );
  assert.deepEqual(copy.buildSettingsCopyPreviewPayload(
    ['recent_task_chats', 'permission_policy', 'bypassPermissions'],
    ['other']
  ), {
    keys: ['recent_task_chats'],
    targets: [{ manager: 'other' }]
  });
  const sheetSrc = readFileSync(resolve(etsRoot, 'components/SettingsCopySheet.ets'), 'utf8');
  assert.match(sheetSrc, /settings_copy_permission_boundary_note/);
  assert.match(sheetSrc, /settings\.copy\.permission_boundary/);
});

test('trilingual permission policy resources share keys, placeholders and plain language across all four locales', () => {
  const expectedKeys = [
    'permission_policy_title',
    'permission_policy_scope_intro',
    'permission_policy_saved_state',
    'permission_policy_unsaved',
    'permission_policy_save',
    'permission_policy_discard',
    'permission_policy_saved',
    'permission_policy_save_failed',
    'permission_policy_confirm_required',
    'permission_policy_confirm_title',
    'permission_policy_confirm_intro',
    'permission_policy_confirm_action',
    'permission_policy_presets_title',
    'permission_policy_preset_strict_control',
    'permission_policy_preset_strict_control_desc',
    'permission_policy_preset_developer_velocity',
    'permission_policy_preset_developer_velocity_desc',
    'permission_policy_preset_full_custody',
    'permission_policy_preset_full_custody_desc',
    'permission_policy_preset_custom',
    'permission_policy_preset_custom_desc',
    'permission_policy_value_custom',
    'permission_policy_value_custom_desc',
    'permission_policy_block_workspace',
    'permission_policy_block_workspace_desc',
    'permission_policy_block_personal',
    'permission_policy_block_personal_desc',
    'permission_policy_block_credentials',
    'permission_policy_block_credentials_desc',
    'permission_policy_block_trigger',
    'permission_policy_block_trigger_desc',
    'permission_policy_confirm_high_risk_label',
    'permission_policy_confirm_high_risk_hint',
    'permission_policy_boundaries_title',
    'permission_policy_boundary_read_only',
    'permission_policy_boundary_irreversible',
    'permission_policy_boundary_credentials',
    'permission_policy_boundary_physical_lock',
    'permission_policy_boundary_privacy_outbound',
    'permission_policy_scope_notes_title',
    'permission_policy_scope_global',
    'permission_policy_scope_session',
    'permission_policy_scope_launcher',
    'permission_policy_scope_legacy',
    'permission_policy_migration_title',
    'permission_policy_migration_mixed_body',
    'permission_policy_migration_legacy_body',
    'permission_policy_migration_invalid_body',
    'permission_policy_migration_reconfirm',
    'permission_policy_migration_downgrade',
    'permission_policy_current_preset',
    'permission_policy_managed_title',
    'permission_policy_managed_hint',
    'settings_copy_permission_boundary_note'
  ];
  for (const suffix of [
    'workspace_label_ask_every_time', 'workspace_label_auto_edit', 'workspace_label_full_access',
    'workspace_desc_ask_every_time', 'workspace_desc_auto_edit', 'workspace_desc_full_access',
    'personal_domain_money_spending', 'personal_domain_health_privacy', 'personal_domain_speaking_as_owner',
    'personal_label_disabled', 'personal_label_ask_every_time', 'personal_label_auto_within_scope', 'personal_label_full_delegation',
    'personal_desc_disabled', 'personal_desc_ask_every_time', 'personal_desc_auto_within_scope', 'personal_desc_full_delegation',
    'credential_domain_passwords_login', 'credential_domain_second_factor', 'credential_domain_device_physical_lock',
    'credential_domain_policy_settings_mutation',
    'credential_label_disabled', 'credential_label_owner_isolated_only', 'credential_label_managed_vault_auto_fill', 'credential_label_full_delegation',
    'credential_desc_disabled', 'credential_desc_owner_isolated_only', 'credential_desc_managed_vault_auto_fill', 'credential_desc_full_delegation',
    'external_title', 'external_label_ignore', 'external_label_read_only_draft', 'external_label_allowlisted', 'external_label_full_delegation',
    'external_desc_ignore', 'external_desc_read_only_draft', 'external_desc_allowlisted', 'external_desc_full_delegation',
    'automation_title', 'automation_label_draft', 'automation_label_rule_allowlist', 'automation_label_full_delegation',
    'automation_desc_draft', 'automation_desc_rule_allowlist', 'automation_desc_full_delegation'
  ]) {
    expectedKeys.push('permission_policy_' + suffix);
  }
  const forbiddenTokens = /permission_tier|bypassPermissions|acceptEdits|permission_policy|permission_migration|ask_every_time|auto_edit|full_access|rule_allowlist|read_only_draft|auto_within_scope|owner_isolated_only|managed_vault_auto_fill|full_delegation|strict_control|developer_velocity|full_custody|legacy_mixed|reconciliation_required|legacy_migration|invalid_stored_policy|guided|autonomous|model_led|confirm_autonomous|orchestration_policy|default_permission_mode|external_tier|automation_tier|workspace_device|outward_personal|credentials_sovereignty|permission_tier_migration_hint/;
  let baseKeys = null;
  let basePlaceholders = null;
  const placeholderTokens = (value) => (value.match(/\{\w+\}/g) || []).sort();
  for (const locale of LOCALES) {
    const filePath = resolve(resRoot, `${locale}/element/permission_policy.json`);
    assert.equal(existsSync(filePath), true, `missing ${filePath}`);
    const parsed = JSON.parse(readFileSync(filePath, 'utf8'));
    const map = new Map();
    for (const entry of parsed.string || []) {
      assert.equal(typeof entry.value, 'string');
      assert.notEqual(entry.value.trim(), '', `empty translation ${locale}:${entry.name}`);
      assert.equal(map.has(entry.name), false, `duplicate key ${entry.name} in ${locale}`);
      map.set(entry.name, entry.value);
      assert.equal(forbiddenTokens.test(entry.value), false, `internal token leaked in ${locale}:${entry.name}: ${entry.value}`);
    }
    const names = [...map.keys()].sort();
    if (baseKeys === null) baseKeys = names;
    else assert.deepEqual(names, baseKeys, `key parity mismatch in ${locale}`);
    for (const key of expectedKeys) assert.equal(map.has(key), true, `missing key ${key} in ${locale}`);
    const placeholders = new Map();
    for (const [key, value] of map.entries()) placeholders.set(key, placeholderTokens(value));
    if (basePlaceholders === null) basePlaceholders = placeholders;
    else for (const [key, tokens] of placeholders.entries()) {
      assert.deepEqual(tokens, basePlaceholders.get(key), `placeholder mismatch for ${locale}:${key}`);
    }
    assert.match(map.get('settings_copy_permission_boundary_note'), locale === 'zh_CN' ? /五/ : locale === 'ja_JP' ? /5/ : /five/i);
    for (const key of ['permission_policy_boundary_read_only', 'permission_policy_boundary_irreversible',
      'permission_policy_boundary_credentials', 'permission_policy_boundary_physical_lock',
      'permission_policy_boundary_privacy_outbound']) {
      assert.ok(map.get(key).trim().length > 0);
    }
    // No key may collide with another resource file in the same locale.
    const elemDir = resolve(resRoot, `${locale}/element`);
    for (const fileName of readdirSync(elemDir)) {
      if (fileName === 'permission_policy.json' || !fileName.endsWith('.json')) continue;
      const other = JSON.parse(readFileSync(resolve(elemDir, fileName), 'utf8'));
      for (const entry of other.string || []) {
        assert.equal(map.has(entry.name), false, `key collision ${entry.name} in ${locale}/${fileName}`);
      }
    }
  }
  // The three presets are named consistently across locales.
  const en = JSON.parse(readFileSync(resolve(resRoot, 'en_US/element/permission_policy.json'), 'utf8')).string;
  const byName = new Map(en.map((e) => [e.name, e.value]));
  assert.equal(byName.get('permission_policy_preset_strict_control'), 'Strict control');
  assert.equal(byName.get('permission_policy_preset_developer_velocity'), 'Developer velocity');
  assert.equal(byName.get('permission_policy_preset_full_custody'), 'Full custody');
});

test('source references every new permission policy string key', () => {
  const source = [
    readFileSync(resolve(etsRoot, 'components/PhoneDefaultPermissionSection.ets'), 'utf8'),
    readFileSync(resolve(etsRoot, 'components/settings/PermissionPolicyHomeSection.ets'), 'utf8'),
    readFileSync(resolve(etsRoot, 'components/PhoneAgentSettingsPage.ets'), 'utf8'),
    readFileSync(resolve(etsRoot, 'models/PhoneAgentSettings.ets'), 'utf8'),
    readFileSync(resolve(etsRoot, 'core/PermissionPolicy.ts'), 'utf8'),
    readFileSync(resolve(etsRoot, 'components/SettingsCopySheet.ets'), 'utf8')
  ].join('\n');
  const en = JSON.parse(readFileSync(resolve(resRoot, 'en_US/element/permission_policy.json'), 'utf8')).string;
  const filesMap = new Map(en.map((e) => [e.name, e.value]));
  // Keys produced dynamically by label helpers are checked through their prefixes.
  for (const prefix of ['permission_policy_workspace_label_', 'permission_policy_workspace_desc_',
    'permission_policy_personal_label_', 'permission_policy_personal_desc_', 'permission_policy_personal_domain_',
    'permission_policy_credential_label_', 'permission_policy_credential_desc_', 'permission_policy_credential_domain_',
    'permission_policy_automation_label_', 'permission_policy_automation_desc_',
    'permission_policy_external_label_', 'permission_policy_external_desc_',
    'permission_policy_preset_']) {
    assert.ok(source.includes(prefix), `label helper prefix missing from source: ${prefix}`);
  }
  for (const key of filesMap.keys()) {
    if (/^permission_policy_(workspace|personal|credential|automation|external)_(label|desc|domain)_/.test(key)) continue;
    if (/^permission_policy_preset_(strict_control|developer_velocity|full_custody|custom)(_desc)?$/.test(key)) continue;
    assert.ok(source.includes(key), `unreferenced locale key ${key}`);
  }
});
