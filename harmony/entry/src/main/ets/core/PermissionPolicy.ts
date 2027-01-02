/**
 * Pure TypeScript wire contract and draft state for Persona's canonical 3+1 permission policy
 * (RFC 51621 Phase 1B + Phase 2). Aligned with:
 * - server/internal/permissionmodel/modelwire/model.go
 * - server/internal/permissionmodel/presets.go
 * - server/internal/assistantwire/permission_tier_state.go
 * - server/internal/assistant/settings/permissions/policy.go
 *
 * Decoding is lenient: an older manager that omits `permission_policy` keeps the N-1 client
 * fallback, and unknown or newer server enum values degrade to plain-language custom labels
 * instead of crashing or leaking raw internal tokens. Minimum user-facing strings are plain
 * language; raw server `reasons` / `warnings` are never surfaced.
 *
 * Zero ArkUI dependencies so host tests and the ArkUI sheets share one implementation.
 */

export type PermissionPreset = 'strict_control' | 'developer_velocity' | 'full_custody' | 'custom';
export type SelectablePermissionPreset = 'strict_control' | 'developer_velocity' | 'full_custody';
export type WorkspaceTier = 'ask_every_time' | 'auto_edit' | 'full_access';
export type PersonalTier = 'disabled' | 'ask_every_time' | 'auto_within_scope' | 'full_delegation';
export type CredentialTier = 'disabled' | 'owner_isolated_only' | 'managed_vault_auto_fill' | 'full_delegation';
export type AutomationTier = 'draft' | 'rule_allowlist' | 'full_delegation';
export type ExternalTriggerTier = 'ignore' | 'read_only_draft' | 'allowlisted' | 'full_delegation';
export type OutwardSubDomain = 'money_spending' | 'health_privacy' | 'speaking_as_owner';
export type CredentialSubDomain = 'passwords_login' | 'second_factor' | 'device_physical_lock' | 'policy_settings_mutation';

export const PERMISSION_POLICY_CONFIRMATION_REQUIRED_CODE: string = 'permission_policy_confirmation_required';

export const SELECTABLE_PERMISSION_PRESETS: readonly SelectablePermissionPreset[] = [
  'strict_control',
  'developer_velocity',
  'full_custody'
];

export const WORKSPACE_TIERS: readonly WorkspaceTier[] = [
  'ask_every_time',
  'auto_edit',
  'full_access'
];

export const PERSONAL_TIERS: readonly PersonalTier[] = [
  'disabled',
  'ask_every_time',
  'auto_within_scope',
  'full_delegation'
];

export const CREDENTIAL_TIERS: readonly CredentialTier[] = [
  'disabled',
  'owner_isolated_only',
  'managed_vault_auto_fill',
  'full_delegation'
];

export const AUTOMATION_TIERS: readonly AutomationTier[] = [
  'draft',
  'rule_allowlist',
  'full_delegation'
];

export const EXTERNAL_TRIGGER_TIERS: readonly ExternalTriggerTier[] = [
  'ignore',
  'read_only_draft',
  'allowlisted',
  'full_delegation'
];

export const OUTWARD_SUB_DOMAINS: readonly OutwardSubDomain[] = [
  'money_spending',
  'health_privacy',
  'speaking_as_owner'
];

export const CREDENTIAL_SUB_DOMAINS: readonly CredentialSubDomain[] = [
  'passwords_login',
  'second_factor',
  'device_physical_lock',
  'policy_settings_mutation'
];

export interface WorkspacePolicyValue {
  readonly tier: WorkspaceTier;
  readonly confirmHighRiskChanges: boolean;
}

export interface PersonalDomainValue {
  readonly tier: PersonalTier;
}

export interface PersonalPoliciesValue {
  readonly moneySpending: PersonalDomainValue;
  readonly healthPrivacy: PersonalDomainValue;
  readonly speakingAsOwner: PersonalDomainValue;
}

export interface CredentialDomainValue {
  readonly tier: CredentialTier;
}

export interface CredentialPoliciesValue {
  readonly passwordsLogin: CredentialDomainValue;
  readonly secondFactor: CredentialDomainValue;
  readonly devicePhysicalLock: CredentialDomainValue;
  readonly policySettingsMutation: CredentialDomainValue;
}

export interface TriggerPolicyValue {
  readonly automationTier: AutomationTier;
  readonly externalTier: ExternalTriggerTier;
}

export interface PermissionPolicyValue {
  readonly trigger: TriggerPolicyValue;
  readonly workspace: WorkspacePolicyValue;
  readonly personal: PersonalPoliciesValue;
  readonly credentials: CredentialPoliciesValue;
}

export interface PermissionMigrationState {
  readonly present: boolean;
  readonly source: string;
  readonly sourceKnown: boolean;
  readonly legacyMixed: boolean;
  readonly reconciliationRequired: boolean;
  readonly hasReasons: boolean;
  readonly hasWarnings: boolean;
}

export interface PermissionPolicyState {
  readonly available: boolean;
  readonly policy: PermissionPolicyValue;
  readonly preset: string;
  readonly presetKnown: boolean;
  readonly unknownFields: string[];
  readonly migration: PermissionMigrationState;
}

export interface PermissionPolicyDraft {
  readonly policy: PermissionPolicyValue;
  readonly pendingPreset: string;
  readonly unknownFields: string[];
}

export interface PermissionReadOnlySummary {
  readonly available: boolean;
  readonly presetKey: string;
  readonly detailKey: string;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function readString(rec: Record<string, Object> | undefined, key: string): string {
  if (!rec) return '';
  const value = rec[key];
  return typeof value === 'string' ? (value as string).trim() : '';
}

function readBool(rec: Record<string, Object> | undefined, key: string, fallback: boolean): boolean {
  if (!rec) return fallback;
  const value = rec[key];
  return typeof value === 'boolean' ? (value as boolean) : fallback;
}

function readArrayPresent(rec: Record<string, Object> | undefined, key: string): boolean {
  if (!rec) return false;
  const value = rec[key];
  return Array.isArray(value) && (value as Object[]).length > 0;
}

export function isSelectablePermissionPreset(raw: string): boolean {
  return raw === 'strict_control' || raw === 'developer_velocity' || raw === 'full_custody';
}

export function isKnownPermissionPreset(raw: string): boolean {
  return isSelectablePermissionPreset(raw) || raw === 'custom';
}

function decodeWorkspaceTier(raw: string): WorkspaceTier {
  if (raw === 'auto_edit') return 'auto_edit';
  if (raw === 'full_access') return 'full_access';
  return 'ask_every_time';
}

function isWorkspaceTier(raw: string): boolean {
  return raw === 'ask_every_time' || raw === 'auto_edit' || raw === 'full_access';
}

function decodePersonalTier(raw: string): PersonalTier {
  if (raw === 'disabled') return 'disabled';
  if (raw === 'auto_within_scope') return 'auto_within_scope';
  if (raw === 'full_delegation') return 'full_delegation';
  return 'ask_every_time';
}

function isPersonalTier(raw: string): boolean {
  return raw === 'disabled' || raw === 'ask_every_time' || raw === 'auto_within_scope' || raw === 'full_delegation';
}

function decodeCredentialTier(raw: string): CredentialTier {
  if (raw === 'disabled') return 'disabled';
  if (raw === 'managed_vault_auto_fill') return 'managed_vault_auto_fill';
  if (raw === 'full_delegation') return 'full_delegation';
  return 'owner_isolated_only';
}

function isCredentialTier(raw: string): boolean {
  return raw === 'disabled' || raw === 'owner_isolated_only' || raw === 'managed_vault_auto_fill' || raw === 'full_delegation';
}

function decodeAutomationTier(raw: string): AutomationTier {
  if (raw === 'rule_allowlist') return 'rule_allowlist';
  if (raw === 'full_delegation') return 'full_delegation';
  return 'draft';
}

function isAutomationTier(raw: string): boolean {
  return raw === 'draft' || raw === 'rule_allowlist' || raw === 'full_delegation';
}

function decodeExternalTier(raw: string): ExternalTriggerTier {
  if (raw === 'read_only_draft') return 'read_only_draft';
  if (raw === 'allowlisted') return 'allowlisted';
  if (raw === 'full_delegation') return 'full_delegation';
  return 'ignore';
}

function isExternalTier(raw: string): boolean {
  return raw === 'ignore' || raw === 'read_only_draft' || raw === 'allowlisted' || raw === 'full_delegation';
}

function isMigrationSource(raw: string): boolean {
  return raw === 'explicit_policy' || raw === 'legacy_migration' || raw === 'legacy_mixed' || raw === 'invalid_stored_policy';
}

export function defaultPermissionPolicyValue(): PermissionPolicyValue {
  return {
    trigger: { automationTier: 'draft', externalTier: 'ignore' },
    workspace: { tier: 'ask_every_time', confirmHighRiskChanges: true },
    personal: {
      moneySpending: { tier: 'ask_every_time' },
      healthPrivacy: { tier: 'ask_every_time' },
      speakingAsOwner: { tier: 'ask_every_time' }
    },
    credentials: {
      passwordsLogin: { tier: 'owner_isolated_only' },
      secondFactor: { tier: 'owner_isolated_only' },
      devicePhysicalLock: { tier: 'owner_isolated_only' },
      policySettingsMutation: { tier: 'owner_isolated_only' }
    }
  };
}

export function permissionPresetPolicy(preset: SelectablePermissionPreset): PermissionPolicyValue {
  if (preset === 'strict_control') {
    return {
      trigger: { automationTier: 'draft', externalTier: 'ignore' },
      workspace: { tier: 'ask_every_time', confirmHighRiskChanges: true },
      personal: {
        moneySpending: { tier: 'ask_every_time' },
        healthPrivacy: { tier: 'ask_every_time' },
        speakingAsOwner: { tier: 'ask_every_time' }
      },
      credentials: {
        passwordsLogin: { tier: 'owner_isolated_only' },
        secondFactor: { tier: 'owner_isolated_only' },
        devicePhysicalLock: { tier: 'owner_isolated_only' },
        policySettingsMutation: { tier: 'owner_isolated_only' }
      }
    };
  }
  if (preset === 'developer_velocity') {
    return {
      trigger: { automationTier: 'rule_allowlist', externalTier: 'read_only_draft' },
      workspace: { tier: 'full_access', confirmHighRiskChanges: true },
      personal: {
        moneySpending: { tier: 'ask_every_time' },
        healthPrivacy: { tier: 'ask_every_time' },
        speakingAsOwner: { tier: 'ask_every_time' }
      },
      credentials: {
        passwordsLogin: { tier: 'owner_isolated_only' },
        secondFactor: { tier: 'owner_isolated_only' },
        devicePhysicalLock: { tier: 'owner_isolated_only' },
        policySettingsMutation: { tier: 'owner_isolated_only' }
      }
    };
  }
  return {
    trigger: { automationTier: 'full_delegation', externalTier: 'full_delegation' },
    workspace: { tier: 'full_access', confirmHighRiskChanges: false },
    personal: {
      moneySpending: { tier: 'full_delegation' },
      healthPrivacy: { tier: 'full_delegation' },
      speakingAsOwner: { tier: 'full_delegation' }
    },
    credentials: {
      passwordsLogin: { tier: 'full_delegation' },
      secondFactor: { tier: 'full_delegation' },
      devicePhysicalLock: { tier: 'full_delegation' },
      policySettingsMutation: { tier: 'full_delegation' }
    }
  };
}

export function copyPermissionPolicyValue(value: PermissionPolicyValue): PermissionPolicyValue {
  return {
    trigger: {
      automationTier: value.trigger.automationTier,
      externalTier: value.trigger.externalTier
    },
    workspace: {
      tier: value.workspace.tier,
      confirmHighRiskChanges: value.workspace.confirmHighRiskChanges
    },
    personal: {
      moneySpending: { tier: value.personal.moneySpending.tier },
      healthPrivacy: { tier: value.personal.healthPrivacy.tier },
      speakingAsOwner: { tier: value.personal.speakingAsOwner.tier }
    },
    credentials: {
      passwordsLogin: { tier: value.credentials.passwordsLogin.tier },
      secondFactor: { tier: value.credentials.secondFactor.tier },
      devicePhysicalLock: { tier: value.credentials.devicePhysicalLock.tier },
      policySettingsMutation: { tier: value.credentials.policySettingsMutation.tier }
    }
  };
}

function decodePolicy(policyRecord: Record<string, Object>, unknownFields: string[]): PermissionPolicyValue {
  const triggerRecord = asRecord(policyRecord['trigger']);
  const rawAutomation = readString(triggerRecord, 'automation_tier');
  const rawExternal = readString(triggerRecord, 'external_tier');
  if (!isAutomationTier(rawAutomation)) unknownFields.push('trigger.automation_tier');
  if (!isExternalTier(rawExternal)) unknownFields.push('trigger.external_tier');

  const workspaceRecord = asRecord(policyRecord['workspace']);
  const rawWorkspace = readString(workspaceRecord, 'tier');
  if (!isWorkspaceTier(rawWorkspace)) unknownFields.push('workspace.tier');
  const confirmRaw = workspaceRecord ? workspaceRecord['confirm_high_risk_changes'] : undefined;
  const confirmHighRiskChanges = typeof confirmRaw === 'boolean' ? (confirmRaw as boolean) : true;

  const personalRecord = asRecord(policyRecord['personal']);
  const personal = {
    moneySpending: decodePersonalDomain(asRecord(personalRecord ? personalRecord['money_spending'] : undefined), 'personal.money_spending.tier', unknownFields),
    healthPrivacy: decodePersonalDomain(asRecord(personalRecord ? personalRecord['health_privacy'] : undefined), 'personal.health_privacy.tier', unknownFields),
    speakingAsOwner: decodePersonalDomain(asRecord(personalRecord ? personalRecord['speaking_as_owner'] : undefined), 'personal.speaking_as_owner.tier', unknownFields)
  };

  const credentialsRecord = asRecord(policyRecord['credentials']);
  const credentials = {
    passwordsLogin: decodeCredentialDomain(asRecord(credentialsRecord ? credentialsRecord['passwords_login'] : undefined), 'credentials.passwords_login.tier', unknownFields),
    secondFactor: decodeCredentialDomain(asRecord(credentialsRecord ? credentialsRecord['second_factor'] : undefined), 'credentials.second_factor.tier', unknownFields),
    devicePhysicalLock: decodeCredentialDomain(asRecord(credentialsRecord ? credentialsRecord['device_physical_lock'] : undefined), 'credentials.device_physical_lock.tier', unknownFields),
    policySettingsMutation: decodeCredentialDomain(asRecord(credentialsRecord ? credentialsRecord['policy_settings_mutation'] : undefined), 'credentials.policy_settings_mutation.tier', unknownFields)
  };

  return {
    trigger: {
      automationTier: decodeAutomationTier(rawAutomation),
      externalTier: decodeExternalTier(rawExternal)
    },
    workspace: {
      tier: decodeWorkspaceTier(rawWorkspace),
      confirmHighRiskChanges: confirmHighRiskChanges
    },
    personal: personal,
    credentials: credentials
  };
}

function decodePersonalDomain(record: Record<string, Object> | undefined, field: string, unknownFields: string[]): PersonalDomainValue {
  const raw = readString(record, 'tier');
  if (!isPersonalTier(raw)) unknownFields.push(field);
  return { tier: decodePersonalTier(raw) };
}

function decodeCredentialDomain(record: Record<string, Object> | undefined, field: string, unknownFields: string[]): CredentialDomainValue {
  const raw = readString(record, 'tier');
  if (!isCredentialTier(raw)) unknownFields.push(field);
  return { tier: decodeCredentialTier(raw) };
}

function decodeMigration(raw: Record<string, Object> | undefined): PermissionMigrationState {
  const migrationRecord = asRecord(raw ? raw['permission_migration'] : undefined);
  if (!migrationRecord) {
    return {
      present: false,
      source: '',
      sourceKnown: false,
      legacyMixed: false,
      reconciliationRequired: false,
      hasReasons: false,
      hasWarnings: false
    };
  }
  const source = readString(migrationRecord, 'source');
  return {
    present: true,
    source: isMigrationSource(source) ? source : 'unknown',
    sourceKnown: isMigrationSource(source),
    legacyMixed: readBool(migrationRecord, 'legacy_mixed', false),
    reconciliationRequired: readBool(migrationRecord, 'reconciliation_required', false),
    hasReasons: readArrayPresent(migrationRecord, 'reasons'),
    hasWarnings: readArrayPresent(migrationRecord, 'warnings')
  };
}

/**
 * Leniently decodes the server's canonical `permission_policy` and `permission_migration`
 * projections from `/api/v1/assistant` or `/api/v1/model-config`. Returns `available: false`
 * when an older manager omits `permission_policy`, preserving the N-1 client fallback.
 * Raw `reasons` / `warnings` content is never retained.
 */
export function decodePermissionPolicyState(raw?: Record<string, Object> | null): PermissionPolicyState {
  const migration = decodeMigration(raw);
  const policyRecord = asRecord(raw ? raw['permission_policy'] : undefined);
  if (!policyRecord) {
    return {
      available: false,
      policy: defaultPermissionPolicyValue(),
      preset: 'custom',
      presetKnown: false,
      unknownFields: [],
      migration: migration
    };
  }
  const unknownFields: string[] = [];
  const policy = decodePolicy(policyRecord, unknownFields);
  const rawPreset = readString(policyRecord, 'preset');
  const presetKnown = isKnownPermissionPreset(rawPreset);
  return {
    available: true,
    policy: policy,
    preset: presetKnown ? rawPreset : 'custom',
    presetKnown: presetKnown,
    unknownFields: unknownFields,
    migration: migration
  };
}

export function permissionPolicyFieldUnknown(state: PermissionPolicyState, field: string): boolean {
  return state.unknownFields.includes(field);
}

export function permissionPolicyValuesEqual(a: PermissionPolicyValue, b: PermissionPolicyValue): boolean {
  if (a.trigger.automationTier !== b.trigger.automationTier || a.trigger.externalTier !== b.trigger.externalTier) return false;
  if (a.workspace.tier !== b.workspace.tier || a.workspace.confirmHighRiskChanges !== b.workspace.confirmHighRiskChanges) return false;
  if (a.personal.moneySpending.tier !== b.personal.moneySpending.tier ||
    a.personal.healthPrivacy.tier !== b.personal.healthPrivacy.tier ||
    a.personal.speakingAsOwner.tier !== b.personal.speakingAsOwner.tier) return false;
  return a.credentials.passwordsLogin.tier === b.credentials.passwordsLogin.tier &&
    a.credentials.secondFactor.tier === b.credentials.secondFactor.tier &&
    a.credentials.devicePhysicalLock.tier === b.credentials.devicePhysicalLock.tier &&
    a.credentials.policySettingsMutation.tier === b.credentials.policySettingsMutation.tier;
}

export function matchingPermissionPreset(policy: PermissionPolicyValue): PermissionPreset {
  for (let i = 0; i < SELECTABLE_PERMISSION_PRESETS.length; i += 1) {
    const preset = SELECTABLE_PERMISSION_PRESETS[i];
    if (permissionPolicyValuesEqual(policy, permissionPresetPolicy(preset))) return preset;
  }
  return 'custom';
}

function workspaceRank(tier: WorkspaceTier): number {
  if (tier === 'auto_edit') return 1;
  if (tier === 'full_access') return 2;
  return 0;
}

function automationRank(tier: AutomationTier): number {
  if (tier === 'rule_allowlist') return 1;
  if (tier === 'full_delegation') return 2;
  return 0;
}

function externalRank(tier: ExternalTriggerTier): number {
  if (tier === 'read_only_draft') return 1;
  if (tier === 'allowlisted') return 2;
  if (tier === 'full_delegation') return 3;
  return 0;
}

function personalRank(tier: PersonalTier): number {
  if (tier === 'ask_every_time') return 1;
  if (tier === 'auto_within_scope') return 2;
  if (tier === 'full_delegation') return 3;
  return 0;
}

function credentialRank(tier: CredentialTier): number {
  if (tier === 'owner_isolated_only') return 1;
  if (tier === 'managed_vault_auto_fill') return 2;
  if (tier === 'full_delegation') return 3;
  return 0;
}

/**
 * Conservative client mirror of server `PermissionPolicyEscalates` over every tier and the
 * high-risk confirmation toggle. The server remains authoritative and re-validates every write.
 */
export function permissionPolicyEscalates(current: PermissionPolicyValue, next: PermissionPolicyValue): boolean {
  if (workspaceRank(next.workspace.tier) > workspaceRank(current.workspace.tier)) return true;
  if (current.workspace.confirmHighRiskChanges && !next.workspace.confirmHighRiskChanges) return true;
  if (automationRank(next.trigger.automationTier) > automationRank(current.trigger.automationTier)) return true;
  if (externalRank(next.trigger.externalTier) > externalRank(current.trigger.externalTier)) return true;
  if (personalRank(next.personal.moneySpending.tier) > personalRank(current.personal.moneySpending.tier)) return true;
  if (personalRank(next.personal.healthPrivacy.tier) > personalRank(current.personal.healthPrivacy.tier)) return true;
  if (personalRank(next.personal.speakingAsOwner.tier) > personalRank(current.personal.speakingAsOwner.tier)) return true;
  if (credentialRank(next.credentials.passwordsLogin.tier) > credentialRank(current.credentials.passwordsLogin.tier)) return true;
  if (credentialRank(next.credentials.secondFactor.tier) > credentialRank(current.credentials.secondFactor.tier)) return true;
  if (credentialRank(next.credentials.devicePhysicalLock.tier) > credentialRank(current.credentials.devicePhysicalLock.tier)) return true;
  return credentialRank(next.credentials.policySettingsMutation.tier) > credentialRank(current.credentials.policySettingsMutation.tier);
}

export function draftFromPermissionState(state: PermissionPolicyState): PermissionPolicyDraft {
  return {
    policy: copyPermissionPolicyValue(state.policy),
    pendingPreset: '',
    unknownFields: state.unknownFields.slice()
  };
}

export function draftFieldUnknown(draft: PermissionPolicyDraft, field: string): boolean {
  return draft.unknownFields.includes(field);
}

function withoutField(fields: readonly string[], field: string): string[] {
  const out: string[] = [];
  for (let i = 0; i < fields.length; i += 1) {
    if (fields[i] !== field) out.push(fields[i]);
  }
  return out;
}

export function selectPermissionPresetInDraft(draft: PermissionPolicyDraft, preset: SelectablePermissionPreset): PermissionPolicyDraft {
  return {
    policy: permissionPresetPolicy(preset),
    pendingPreset: preset,
    unknownFields: []
  };
}

export function setDraftWorkspaceTier(draft: PermissionPolicyDraft, tier: WorkspaceTier): PermissionPolicyDraft {
  const confirmHighRiskChanges = tier === 'full_access' ? draft.policy.workspace.confirmHighRiskChanges : true;
  const updated: PermissionPolicyValue = {
    trigger: draft.policy.trigger,
    workspace: { tier: tier, confirmHighRiskChanges: confirmHighRiskChanges },
    personal: draft.policy.personal,
    credentials: draft.policy.credentials
  };
  return {
    policy: updated,
    pendingPreset: '',
    unknownFields: withoutField(draft.unknownFields, 'workspace.tier')
  };
}

export function setDraftConfirmHighRisk(draft: PermissionPolicyDraft, enabled: boolean): PermissionPolicyDraft {
  const allowed = draft.policy.workspace.tier === 'full_access' ? enabled : true;
  const updated: PermissionPolicyValue = {
    trigger: draft.policy.trigger,
    workspace: { tier: draft.policy.workspace.tier, confirmHighRiskChanges: allowed },
    personal: draft.policy.personal,
    credentials: draft.policy.credentials
  };
  return {
    policy: updated,
    pendingPreset: '',
    unknownFields: draft.unknownFields.slice()
  };
}

export function setDraftPersonalTier(draft: PermissionPolicyDraft, domain: OutwardSubDomain, tier: PersonalTier): PermissionPolicyDraft {
  const updated: PermissionPolicyValue = {
    trigger: draft.policy.trigger,
    workspace: draft.policy.workspace,
    personal: {
      moneySpending: domain === 'money_spending' ? { tier: tier } : draft.policy.personal.moneySpending,
      healthPrivacy: domain === 'health_privacy' ? { tier: tier } : draft.policy.personal.healthPrivacy,
      speakingAsOwner: domain === 'speaking_as_owner' ? { tier: tier } : draft.policy.personal.speakingAsOwner
    },
    credentials: draft.policy.credentials
  };
  return {
    policy: updated,
    pendingPreset: '',
    unknownFields: withoutField(draft.unknownFields, 'personal.' + domain + '.tier')
  };
}

export function setDraftCredentialTier(draft: PermissionPolicyDraft, domain: CredentialSubDomain, tier: CredentialTier): PermissionPolicyDraft {
  const updated: PermissionPolicyValue = {
    trigger: draft.policy.trigger,
    workspace: draft.policy.workspace,
    personal: draft.policy.personal,
    credentials: {
      passwordsLogin: domain === 'passwords_login' ? { tier: tier } : draft.policy.credentials.passwordsLogin,
      secondFactor: domain === 'second_factor' ? { tier: tier } : draft.policy.credentials.secondFactor,
      devicePhysicalLock: domain === 'device_physical_lock' ? { tier: tier } : draft.policy.credentials.devicePhysicalLock,
      policySettingsMutation: domain === 'policy_settings_mutation' ? { tier: tier } : draft.policy.credentials.policySettingsMutation
    }
  };
  return {
    policy: updated,
    pendingPreset: '',
    unknownFields: withoutField(draft.unknownFields, 'credentials.' + domain + '.tier')
  };
}

export function setDraftAutomationTier(draft: PermissionPolicyDraft, tier: AutomationTier): PermissionPolicyDraft {
  const updated: PermissionPolicyValue = {
    trigger: { automationTier: tier, externalTier: draft.policy.trigger.externalTier },
    workspace: draft.policy.workspace,
    personal: draft.policy.personal,
    credentials: draft.policy.credentials
  };
  return {
    policy: updated,
    pendingPreset: '',
    unknownFields: withoutField(draft.unknownFields, 'trigger.automation_tier')
  };
}

export function setDraftExternalTier(draft: PermissionPolicyDraft, tier: ExternalTriggerTier): PermissionPolicyDraft {
  const updated: PermissionPolicyValue = {
    trigger: { automationTier: draft.policy.trigger.automationTier, externalTier: tier },
    workspace: draft.policy.workspace,
    personal: draft.policy.personal,
    credentials: draft.policy.credentials
  };
  return {
    policy: updated,
    pendingPreset: '',
    unknownFields: withoutField(draft.unknownFields, 'trigger.external_tier')
  };
}

function draftResolvedField(state: PermissionPolicyState, draft: PermissionPolicyDraft, field: string): boolean {
  return state.unknownFields.includes(field) && !draft.unknownFields.includes(field);
}

export function permissionPolicyDraftDirty(state: PermissionPolicyState, draft: PermissionPolicyDraft): boolean {
  if (!state.available) return false;
  if (draft.pendingPreset !== '') {
    if (state.presetKnown && state.preset === draft.pendingPreset && permissionPolicyValuesEqual(state.policy, draft.policy)) return false;
    return true;
  }
  if (!permissionPolicyValuesEqual(state.policy, draft.policy)) return true;
  return !sameStringSet(state.unknownFields, draft.unknownFields);
}

function sameStringSet(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (!b.includes(a[i])) return false;
  }
  return true;
}

export function permissionPolicyDraftEscalates(state: PermissionPolicyState, draft: PermissionPolicyDraft): boolean {
  if (!permissionPolicyDraftDirty(state, draft)) return false;
  if (draft.pendingPreset === 'strict_control') return false;
  if (state.unknownFields.length > 0) {
    // Unknown newer server values cannot be ranked safely; ask for confirmation conservatively.
    return true;
  }
  return permissionPolicyEscalates(state.policy, draft.policy);
}

function setChanged(patch: Record<string, Object>, key: string, changed: boolean, value: Object): void {
  if (changed) patch[key] = value;
}

/**
 * Builds the `permission_policy` request object for a draft: a preset write when a preset is
 * pending, otherwise an explicit block patch naming only changed fields.
 */
export function buildPermissionPolicyWritePayload(
  state: PermissionPolicyState,
  draft: PermissionPolicyDraft
): Record<string, Object> | null {
  if (!state.available) return null;
  if (draft.pendingPreset !== '') {
    if (!isSelectablePermissionPreset(draft.pendingPreset)) return null;
    if (!permissionPolicyDraftDirty(state, draft)) return null;
    const presetPayload: Record<string, Object> = {};
    presetPayload['preset'] = draft.pendingPreset;
    return presetPayload;
  }
  if (!permissionPolicyDraftDirty(state, draft)) return null;
  const patch: Record<string, Object> = {};

  const trigger: Record<string, Object> = {};
  setChanged(trigger, 'automation_tier',
    draft.policy.trigger.automationTier !== state.policy.trigger.automationTier ||
      draftResolvedField(state, draft, 'trigger.automation_tier'),
    draft.policy.trigger.automationTier);
  setChanged(trigger, 'external_tier',
    draft.policy.trigger.externalTier !== state.policy.trigger.externalTier ||
      draftResolvedField(state, draft, 'trigger.external_tier'),
    draft.policy.trigger.externalTier);
  if (Object.keys(trigger).length > 0) patch['trigger'] = trigger;

  const workspaceChanged =
    draft.policy.workspace.tier !== state.policy.workspace.tier ||
    draft.policy.workspace.confirmHighRiskChanges !== state.policy.workspace.confirmHighRiskChanges ||
    draftResolvedField(state, draft, 'workspace.tier');
  if (workspaceChanged) {
    const workspace: Record<string, Object> = {};
    workspace['tier'] = draft.policy.workspace.tier;
    workspace['confirm_high_risk_changes'] = draft.policy.workspace.confirmHighRiskChanges;
    patch['workspace'] = workspace;
  }

  const personal: Record<string, Object> = {};
  setPersonalDomainPatch(personal, 'money_spending', state, draft,
    draft.policy.personal.moneySpending.tier, state.policy.personal.moneySpending.tier);
  setPersonalDomainPatch(personal, 'health_privacy', state, draft,
    draft.policy.personal.healthPrivacy.tier, state.policy.personal.healthPrivacy.tier);
  setPersonalDomainPatch(personal, 'speaking_as_owner', state, draft,
    draft.policy.personal.speakingAsOwner.tier, state.policy.personal.speakingAsOwner.tier);
  if (Object.keys(personal).length > 0) patch['personal'] = personal;

  const credentials: Record<string, Object> = {};
  setCredentialDomainPatch(credentials, 'passwords_login', state, draft,
    draft.policy.credentials.passwordsLogin.tier, state.policy.credentials.passwordsLogin.tier);
  setCredentialDomainPatch(credentials, 'second_factor', state, draft,
    draft.policy.credentials.secondFactor.tier, state.policy.credentials.secondFactor.tier);
  setCredentialDomainPatch(credentials, 'device_physical_lock', state, draft,
    draft.policy.credentials.devicePhysicalLock.tier, state.policy.credentials.devicePhysicalLock.tier);
  setCredentialDomainPatch(credentials, 'policy_settings_mutation', state, draft,
    draft.policy.credentials.policySettingsMutation.tier, state.policy.credentials.policySettingsMutation.tier);
  if (Object.keys(credentials).length > 0) patch['credentials'] = credentials;

  return Object.keys(patch).length > 0 ? patch : null;
}

function setPersonalDomainPatch(
  personal: Record<string, Object>,
  wireName: string,
  state: PermissionPolicyState,
  draft: PermissionPolicyDraft,
  nextTier: PersonalTier,
  savedTier: PersonalTier
): void {
  const field = 'personal.' + wireName + '.tier';
  if (nextTier === savedTier && !draftResolvedField(state, draft, field)) return;
  const entry: Record<string, Object> = {};
  entry['tier'] = nextTier;
  personal[wireName] = entry;
}

function setCredentialDomainPatch(
  credentials: Record<string, Object>,
  wireName: string,
  state: PermissionPolicyState,
  draft: PermissionPolicyDraft,
  nextTier: CredentialTier,
  savedTier: CredentialTier
): void {
  const field = 'credentials.' + wireName + '.tier';
  if (nextTier === savedTier && !draftResolvedField(state, draft, field)) return;
  const entry: Record<string, Object> = {};
  entry['tier'] = nextTier;
  credentials[wireName] = entry;
}

/**
 * Re-confirms the currently projected policy as an explicit canonical policy (a no-op block
 * patch on the unchanged workspace block). Returns null when the projection carries unknown
 * newer values the server would reject, so the caller keeps the migration banner visible.
 */
export function buildPermissionPolicyReconfirmPayload(state: PermissionPolicyState): Record<string, Object> | null {
  if (!state.available) return null;
  if (state.unknownFields.length > 0) return null;
  const workspace: Record<string, Object> = {};
  workspace['tier'] = state.policy.workspace.tier;
  workspace['confirm_high_risk_changes'] = state.policy.workspace.confirmHighRiskChanges;
  const payload: Record<string, Object> = {};
  payload['workspace'] = workspace;
  return payload;
}

export function buildPermissionPolicyPresetPayload(preset: SelectablePermissionPreset): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['preset'] = preset;
  return payload;
}

export function isPermissionPolicyConfirmationRequiredError(status: number, code?: string | null): boolean {
  return status === 400 && (code || '').trim() === PERMISSION_POLICY_CONFIRMATION_REQUIRED_CODE;
}

export function verifyPermissionPolicyEcho(
  reply: Record<string, Object> | undefined | null,
  expectedManager?: string | null
): boolean {
  if (!reply) return false;
  const state = decodePermissionPolicyState(reply);
  if (!state.available) return false;
  const expected = (expectedManager || '').trim();
  if (expected && readString(reply, 'manager') !== expected) return false;
  return true;
}

export function permissionPolicyMigrationNeedsReview(state: PermissionPolicyState): boolean {
  const migration = state.migration;
  if (!state.available) return false;
  if (migration.reconciliationRequired || migration.legacyMixed) return true;
  return migration.sourceKnown && migration.source !== 'explicit_policy';
}

export function permissionPolicyDraftPreset(state: PermissionPolicyState, draft: PermissionPolicyDraft): string {
  if (draft.pendingPreset !== '') return draft.pendingPreset;
  if (!permissionPolicyDraftDirty(state, draft)) return state.presetKnown ? state.preset : 'custom';
  return matchingPermissionPreset(draft.policy);
}

export function permissionPresetLabelKey(preset: string, known: boolean = true): string {
  if (known && isSelectablePermissionPreset(preset)) return 'permission_policy_preset_' + preset;
  return 'permission_policy_preset_custom';
}

export function permissionPresetDescKey(preset: string, known: boolean = true): string {
  if (known && isSelectablePermissionPreset(preset)) return 'permission_policy_preset_' + preset + '_desc';
  return 'permission_policy_preset_custom_desc';
}

export function permissionWorkspaceTierLabelKey(tier: WorkspaceTier): string {
  return 'permission_policy_workspace_label_' + tier;
}

export function permissionWorkspaceTierDescKey(tier: WorkspaceTier): string {
  return 'permission_policy_workspace_desc_' + tier;
}

export function permissionPersonalTierLabelKey(tier: PersonalTier): string {
  return 'permission_policy_personal_label_' + tier;
}

export function permissionPersonalTierDescKey(tier: PersonalTier): string {
  return 'permission_policy_personal_desc_' + tier;
}

export function permissionPersonalDomainLabelKey(domain: OutwardSubDomain): string {
  return 'permission_policy_personal_domain_' + domain;
}

export function permissionCredentialTierLabelKey(tier: CredentialTier): string {
  return 'permission_policy_credential_label_' + tier;
}

export function permissionCredentialTierDescKey(tier: CredentialTier): string {
  return 'permission_policy_credential_desc_' + tier;
}

export function permissionCredentialDomainLabelKey(domain: CredentialSubDomain): string {
  return 'permission_policy_credential_domain_' + domain;
}

export function permissionAutomationTierLabelKey(tier: AutomationTier): string {
  return 'permission_policy_automation_label_' + tier;
}

export function permissionAutomationTierDescKey(tier: AutomationTier): string {
  return 'permission_policy_automation_desc_' + tier;
}

export function permissionExternalTierLabelKey(tier: ExternalTriggerTier): string {
  return 'permission_policy_external_label_' + tier;
}

export function permissionExternalTierDescKey(tier: ExternalTriggerTier): string {
  return 'permission_policy_external_desc_' + tier;
}

export function permissionPolicyFieldLabelKey(state: PermissionPolicyState, field: string, knownKey: string): string {
  return permissionPolicyFieldUnknown(state, field) ? 'permission_policy_value_custom' : knownKey;
}

export function permissionPolicyFieldDescKey(state: PermissionPolicyState, field: string, knownKey: string): string {
  return permissionPolicyFieldUnknown(state, field) ? 'permission_policy_value_custom_desc' : knownKey;
}

/**
 * Read-only derived summary keys for the Automation / follow-up screen. When the server
 * projects a 3+1 policy, use the preset and workspace labels; otherwise fall back to the
 * caller's legacy tier label key (N-1 manager).
 */
export function permissionPolicyReadOnlySummaryKeys(
  state: PermissionPolicyState,
  fallbackTierKey: string
): PermissionReadOnlySummary {
  if (!state.available) {
    return {
      available: false,
      presetKey: fallbackTierKey,
      detailKey: ''
    };
  }
  const presetKey = permissionPresetLabelKey(state.preset, state.presetKnown);
  const detailKey = permissionPolicyFieldLabelKey(
    state,
    'workspace.tier',
    permissionWorkspaceTierLabelKey(state.policy.workspace.tier)
  );
  return {
    available: true,
    presetKey: presetKey,
    detailKey: detailKey
  };
}
