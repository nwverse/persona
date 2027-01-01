// Typed client view of Persona's canonical 3 + 1 permission policy and its migration projection
// (server/internal/permissionmodel/modelwire/model.go). The server remains the single source of
// truth: this module only normalizes the received projection, prepares complete policy documents
// for explicit writes, mirrors the server's conservative escalation check for confirmation prompts,
// and keeps preset previews for unsaved draft display until the server answers.

export type OptionalBool = "unset" | "true" | "false";
export type PermissionPreset = "strict_control" | "developer_velocity" | "full_custody" | "custom";
export type SelectablePermissionPreset = Exclude<PermissionPreset, "custom">;
export type AutomationTier = "draft" | "rule_allowlist" | "full_delegation";
export type ExternalTriggerTier = "ignore" | "read_only_draft" | "allowlisted" | "full_delegation";
export type WorkspaceTier = "ask_every_time" | "auto_edit" | "full_access";
export type OutwardSubDomain = "money_spending" | "health_privacy" | "speaking_as_owner";
export type PersonalTier = "disabled" | "ask_every_time" | "auto_within_scope" | "full_delegation";
export type CredentialSubDomain = "passwords_login" | "second_factor" | "device_physical_lock" | "policy_settings_mutation";
export type CredentialTier = "disabled" | "owner_isolated_only" | "managed_vault_auto_fill" | "full_delegation";
export type MigrationSource = "explicit_policy" | "legacy_migration" | "legacy_mixed" | "invalid_stored_policy";

export interface AutomationRuleSpec {
  id: string;
  source: string;
  allowed_actions?: string[];
  target_allowlist?: string[];
}

export interface TriggerPolicy {
  automation_tier: AutomationTier;
  external_tier: ExternalTriggerTier;
  automation_rules?: AutomationRuleSpec[];
  external_allowed_actions?: string[];
}

export interface WorkspacePolicy {
  tier: WorkspaceTier;
  confirm_high_risk_changes: boolean;
}

export interface ScopeLimits {
  per_transaction_cap_cents?: number;
  daily_cap_cents?: number;
  allowed_merchants?: string[];
  allowed_channels?: string[];
  allowed_recipients?: string[];
}

export interface PersonalDomainPolicy {
  tier: PersonalTier;
  scope?: ScopeLimits;
}

export interface PersonalPolicies {
  money_spending: PersonalDomainPolicy;
  health_privacy: PersonalDomainPolicy;
  speaking_as_owner: PersonalDomainPolicy;
}

export interface CredentialDomainPolicy {
  tier: CredentialTier;
  allowed_vault_targets?: string[];
}

export interface CredentialPolicies {
  passwords_login: CredentialDomainPolicy;
  second_factor: CredentialDomainPolicy;
  device_physical_lock: CredentialDomainPolicy;
  policy_settings_mutation: CredentialDomainPolicy;
}

export interface PermissionPolicy {
  trigger: TriggerPolicy;
  workspace: WorkspacePolicy;
  personal: PersonalPolicies;
  credentials: CredentialPolicies;
}

export interface PermissionPolicyProjection extends PermissionPolicy {
  preset: PermissionPreset;
}

export interface PermissionMigrationView {
  source: MigrationSource;
  legacy_mixed: boolean;
  reconciliation_required: boolean;
  reasons?: string[];
  warnings?: string[];
}

export const SELECTABLE_PRESETS: readonly SelectablePermissionPreset[] = [
  "strict_control",
  "developer_velocity",
  "full_custody",
];

export const WORKSPACE_TIERS: readonly WorkspaceTier[] = ["ask_every_time", "auto_edit", "full_access"];
export const PERSONAL_SUBDOMAINS: readonly OutwardSubDomain[] = ["money_spending", "health_privacy", "speaking_as_owner"];
export const PERSONAL_TIERS: readonly PersonalTier[] = ["disabled", "ask_every_time", "auto_within_scope", "full_delegation"];
export const CREDENTIAL_SUBDOMAINS: readonly CredentialSubDomain[] = [
  "passwords_login",
  "second_factor",
  "device_physical_lock",
  "policy_settings_mutation",
];
export const CREDENTIAL_TIERS: readonly CredentialTier[] = [
  "disabled",
  "owner_isolated_only",
  "managed_vault_auto_fill",
  "full_delegation",
];
export const AUTOMATION_TIERS: readonly AutomationTier[] = ["draft", "rule_allowlist", "full_delegation"];
export const EXTERNAL_TRIGGER_TIERS: readonly ExternalTriggerTier[] = [
  "ignore",
  "read_only_draft",
  "allowlisted",
  "full_delegation",
];

export function isSelectablePreset(value: unknown): value is SelectablePermissionPreset {
  return value === "strict_control" || value === "developer_velocity" || value === "full_custody";
}

export function isPermissionPreset(value: unknown): value is PermissionPreset {
  return isSelectablePreset(value) || value === "custom";
}

export function isPermissionPolicyProjection(value: unknown): value is PermissionPolicyProjection {
  if (!value || typeof value !== "object") return false;
  const candidate = value as Partial<PermissionPolicyProjection>;
  return Boolean(
    candidate.workspace && typeof candidate.workspace === "object"
    && candidate.personal && typeof candidate.personal === "object"
    && candidate.credentials && typeof candidate.credentials === "object"
    && candidate.trigger && typeof candidate.trigger === "object"
    && isPermissionPreset(candidate.preset),
  );
}

function normalizeScope(scope: ScopeLimits | undefined): ScopeLimits {
  const out: ScopeLimits = {};
  if (scope?.per_transaction_cap_cents) out.per_transaction_cap_cents = scope.per_transaction_cap_cents;
  if (scope?.daily_cap_cents) out.daily_cap_cents = scope.daily_cap_cents;
  if (scope?.allowed_merchants?.length) out.allowed_merchants = [...scope.allowed_merchants];
  if (scope?.allowed_channels?.length) out.allowed_channels = [...scope.allowed_channels];
  if (scope?.allowed_recipients?.length) out.allowed_recipients = [...scope.allowed_recipients];
  return out;
}

function normalizePersonalDomain(domain: PersonalDomainPolicy | undefined): PersonalDomainPolicy {
  return {
    tier: domain?.tier ?? "ask_every_time",
    scope: normalizeScope(domain?.scope),
  };
}

function normalizeCredentialDomain(domain: CredentialDomainPolicy | undefined): CredentialDomainPolicy {
  return {
    tier: domain?.tier ?? "owner_isolated_only",
    allowed_vault_targets: domain?.allowed_vault_targets?.length ? [...domain.allowed_vault_targets] : undefined,
  };
}

function normalizeRules(rules: AutomationRuleSpec[] | undefined): AutomationRuleSpec[] {
  return (rules ?? []).map((rule) => ({
    id: rule.id,
    source: rule.source,
    allowed_actions: rule.allowed_actions?.length ? rule.allowed_actions.slice() : undefined,
    target_allowlist: rule.target_allowlist?.length ? [...rule.target_allowlist] : undefined,
  }));
}

/** Normalizes a received policy (or preset preview) so absent optional lists compare equally to empty ones. */
export function normalizePolicy(policy: PermissionPolicy): PermissionPolicy {
  return {
    trigger: {
      automation_tier: policy.trigger?.automation_tier ?? "rule_allowlist",
      external_tier: policy.trigger?.external_tier ?? "read_only_draft",
      automation_rules: normalizeRules(policy.trigger?.automation_rules),
      external_allowed_actions: policy.trigger?.external_allowed_actions?.length
        ? policy.trigger.external_allowed_actions.slice()
        : [],
    },
    workspace: {
      tier: policy.workspace?.tier ?? "ask_every_time",
      confirm_high_risk_changes: policy.workspace?.confirm_high_risk_changes !== false,
    },
    personal: {
      money_spending: normalizePersonalDomain(policy.personal?.money_spending),
      health_privacy: normalizePersonalDomain(policy.personal?.health_privacy),
      speaking_as_owner: normalizePersonalDomain(policy.personal?.speaking_as_owner),
    },
    credentials: {
      passwords_login: normalizeCredentialDomain(policy.credentials?.passwords_login),
      second_factor: normalizeCredentialDomain(policy.credentials?.second_factor),
      device_physical_lock: normalizeCredentialDomain(policy.credentials?.device_physical_lock),
      policy_settings_mutation: normalizeCredentialDomain(policy.credentials?.policy_settings_mutation),
    },
  };
}

/** Deep-copies a policy so drafts never mutate the authoritative projection. */
export function clonePolicy(policy: PermissionPolicy): PermissionPolicy {
  return normalizePolicy(policy);
}

/** Equal policy check using the same normalized shape for every block and list. */
export function permissionPolicyEqual(a: PermissionPolicy, b: PermissionPolicy): boolean {
  return JSON.stringify(normalizePolicy(a)) === JSON.stringify(normalizePolicy(b));
}

export function storedPreset(policy: PermissionPolicyProjection | undefined): PermissionPreset {
  return isPermissionPreset(policy?.preset) ? policy!.preset : "custom";
}

function scopePayload(scope: ScopeLimits | undefined) {
  const normalized = normalizeScope(scope);
  return {
    ...(normalized.per_transaction_cap_cents ? { per_transaction_cap_cents: normalized.per_transaction_cap_cents } : {}),
    ...(normalized.daily_cap_cents ? { daily_cap_cents: normalized.daily_cap_cents } : {}),
    ...(normalized.allowed_merchants ? { allowed_merchants: [...normalized.allowed_merchants] } : {}),
    ...(normalized.allowed_channels ? { allowed_channels: [...normalized.allowed_channels] } : {}),
    ...(normalized.allowed_recipients ? { allowed_recipients: [...normalized.allowed_recipients] } : {}),
  };
}

function personalDomainPayload(domain: PersonalDomainPolicy) {
  return { tier: domain.tier, scope: scopePayload(domain.scope) };
}

function credentialDomainPayload(domain: CredentialDomainPolicy) {
  return {
    tier: domain.tier,
    ...(domain.allowed_vault_targets?.length ? { allowed_vault_targets: [...domain.allowed_vault_targets] } : {}),
  };
}

/** Serializes a complete 3 + 1 policy document, matching every member the server's full-document path expects. */
export function permissionPolicyPayload(policy: PermissionPolicy) {
  const normalized = normalizePolicy(policy);
  return {
    trigger: {
      automation_tier: normalized.trigger.automation_tier,
      external_tier: normalized.trigger.external_tier,
      ...(normalized.trigger.automation_rules?.length ? {
        automation_rules: normalized.trigger.automation_rules.map((rule) => ({
          id: rule.id,
          source: rule.source,
          ...(rule.allowed_actions?.length ? { allowed_actions: rule.allowed_actions.slice() } : {}),
          ...(rule.target_allowlist?.length ? { target_allowlist: [...rule.target_allowlist] } : {}),
        })),
      } : {}),
      ...(normalized.trigger.external_allowed_actions?.length
        ? { external_allowed_actions: normalized.trigger.external_allowed_actions.slice() }
        : {}),
    },
    workspace: {
      tier: normalized.workspace.tier,
      confirm_high_risk_changes: normalized.workspace.confirm_high_risk_changes,
    },
    personal: {
      money_spending: personalDomainPayload(normalized.personal.money_spending),
      health_privacy: personalDomainPayload(normalized.personal.health_privacy),
      speaking_as_owner: personalDomainPayload(normalized.personal.speaking_as_owner),
    },
    credentials: {
      passwords_login: credentialDomainPayload(normalized.credentials.passwords_login),
      second_factor: credentialDomainPayload(normalized.credentials.second_factor),
      device_physical_lock: credentialDomainPayload(normalized.credentials.device_physical_lock),
      policy_settings_mutation: credentialDomainPayload(normalized.credentials.policy_settings_mutation),
    },
  };
}

function basePolicy(): PermissionPolicy {
  return {
    trigger: {
      automation_tier: "rule_allowlist",
      external_tier: "read_only_draft",
      automation_rules: [],
      external_allowed_actions: [],
    },
    workspace: { tier: "ask_every_time", confirm_high_risk_changes: true },
    personal: {
      money_spending: { tier: "ask_every_time", scope: {} },
      health_privacy: { tier: "ask_every_time", scope: {} },
      speaking_as_owner: { tier: "ask_every_time", scope: {} },
    },
    credentials: {
      passwords_login: { tier: "owner_isolated_only" },
      second_factor: { tier: "owner_isolated_only" },
      device_physical_lock: { tier: "owner_isolated_only" },
      policy_settings_mutation: { tier: "owner_isolated_only" },
    },
  };
}

/** UI-only preview of a preset for unsaved drafts. Saved state always comes from the server response. */
export function previewPresetPolicy(preset: SelectablePermissionPreset): PermissionPolicy {
  const policy = basePolicy();
  if (preset === "strict_control") {
    policy.trigger.automation_tier = "draft";
    policy.trigger.external_tier = "ignore";
    return policy;
  }
  if (preset === "developer_velocity") {
    policy.workspace = { tier: "full_access", confirm_high_risk_changes: true };
    return policy;
  }
  policy.trigger.automation_tier = "full_delegation";
  policy.trigger.external_tier = "full_delegation";
  policy.workspace = { tier: "full_access", confirm_high_risk_changes: false };
  policy.personal = {
    money_spending: { tier: "full_delegation", scope: {} },
    health_privacy: { tier: "full_delegation", scope: {} },
    speaking_as_owner: { tier: "full_delegation", scope: {} },
  };
  policy.credentials = {
    passwords_login: { tier: "full_delegation" },
    second_factor: { tier: "full_delegation" },
    device_physical_lock: { tier: "full_delegation" },
    policy_settings_mutation: { tier: "full_delegation" },
  };
  return policy;
}

function workspaceRank(tier: WorkspaceTier): number {
  if (tier === "auto_edit") return 1;
  if (tier === "full_access") return 2;
  return 0;
}

function automationRank(tier: AutomationTier): number {
  if (tier === "rule_allowlist") return 1;
  if (tier === "full_delegation") return 2;
  return 0;
}

function externalRank(tier: ExternalTriggerTier): number {
  if (tier === "read_only_draft") return 1;
  if (tier === "allowlisted") return 2;
  if (tier === "full_delegation") return 3;
  return 0;
}

function personalRank(tier: PersonalTier): number {
  if (tier === "ask_every_time") return 1;
  if (tier === "auto_within_scope") return 2;
  if (tier === "full_delegation") return 3;
  return 0;
}

function credentialRank(tier: CredentialTier): number {
  if (tier === "owner_isolated_only") return 1;
  if (tier === "managed_vault_auto_fill") return 2;
  if (tier === "full_delegation") return 3;
  return 0;
}

function addsStrings(current: readonly string[] | undefined, next: readonly string[] | undefined): boolean {
  const existing = current ?? [];
  return (next ?? []).some((value) => !existing.includes(value));
}

function sameStrings(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  const left = a ?? [];
  const right = b ?? [];
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

function addsRules(current: readonly AutomationRuleSpec[] | undefined, next: readonly AutomationRuleSpec[] | undefined): boolean {
  const existing = current ?? [];
  for (const candidate of next ?? []) {
    const found = existing.some((rule) =>
      candidate.id === rule.id && candidate.source === rule.source
      && sameStrings(candidate.allowed_actions, rule.allowed_actions)
      && sameStrings(candidate.target_allowlist, rule.target_allowlist));
    if (!found) return true;
  }
  return false;
}

type CapClass = "reject" | "zero" | "positive";

function capAcceptance(scope: ScopeLimits): CapClass {
  const per = scope.per_transaction_cap_cents ?? 0;
  const daily = scope.daily_cap_cents ?? 0;
  if (per > 0 && daily > 0) return "positive";
  if (per <= 0 && daily <= 0) return "zero";
  return "reject";
}

function capsWiden(current: ScopeLimits, next: ScopeLimits): boolean {
  const currentClass = capAcceptance(current);
  const nextClass = capAcceptance(next);
  if (currentClass === "reject") return nextClass !== "reject";
  if (currentClass === "zero") return nextClass === "positive";
  if (nextClass !== "positive") return false;
  return (next.per_transaction_cap_cents ?? 0) > (current.per_transaction_cap_cents ?? 0)
    || (next.daily_cap_cents ?? 0) > (current.daily_cap_cents ?? 0);
}

function allowlistWidens(
  sub: OutwardSubDomain,
  current: ScopeLimits,
  next: ScopeLimits,
): boolean {
  const dims = sub === "money_spending"
    ? [
        { current: current.allowed_merchants, next: next.allowed_merchants },
        { current: current.allowed_recipients, next: next.allowed_recipients },
      ]
    : [
        { current: current.allowed_channels, next: next.allowed_channels },
        { current: current.allowed_recipients, next: next.allowed_recipients },
      ];
  const otherConfiguredNext = dims.some((dim) => (dim.next?.length ?? 0) > 0);
  for (const dim of dims) {
    if (addsStrings(dim.current, dim.next)) return true;
    if ((dim.current?.length ?? 0) > 0 && (dim.next?.length ?? 0) === 0 && otherConfiguredNext) return true;
  }
  return false;
}

function personalEscalates(sub: OutwardSubDomain, current: PersonalDomainPolicy, next: PersonalDomainPolicy): boolean {
  if (personalRank(next.tier) > personalRank(current.tier)) return true;
  if (next.tier !== "auto_within_scope" || current.tier !== "auto_within_scope") return false;
  const currentScope = current.scope ?? {};
  const nextScope = next.scope ?? {};
  if (sub === "money_spending" && capsWiden(currentScope, nextScope)) return true;
  return allowlistWidens(sub, currentScope, nextScope);
}

function credentialEscalates(current: CredentialDomainPolicy, next: CredentialDomainPolicy): boolean {
  if (credentialRank(next.tier) > credentialRank(current.tier)) return true;
  if (next.tier !== "managed_vault_auto_fill" || current.tier !== "managed_vault_auto_fill") return false;
  return addsStrings(current.allowed_vault_targets, next.allowed_vault_targets);
}

/** Mirrors the server's conservative escalation check so broader authority asks before saving. */
export function permissionPolicyEscalates(current: PermissionPolicy, next: PermissionPolicy): boolean {
  const before = normalizePolicy(current);
  const after = normalizePolicy(next);
  if (workspaceRank(after.workspace.tier) > workspaceRank(before.workspace.tier)) return true;
  if (before.workspace.confirm_high_risk_changes && !after.workspace.confirm_high_risk_changes) return true;
  if (automationRank(after.trigger.automation_tier) > automationRank(before.trigger.automation_tier)) return true;
  if (externalRank(after.trigger.external_tier) > externalRank(before.trigger.external_tier)) return true;
  if (addsStrings(before.trigger.external_allowed_actions, after.trigger.external_allowed_actions)) return true;
  if (addsRules(before.trigger.automation_rules, after.trigger.automation_rules)) return true;
  if (personalEscalates("money_spending", before.personal.money_spending, after.personal.money_spending)
    || personalEscalates("health_privacy", before.personal.health_privacy, after.personal.health_privacy)
    || personalEscalates("speaking_as_owner", before.personal.speaking_as_owner, after.personal.speaking_as_owner)) {
    return true;
  }
  return credentialEscalates(before.credentials.passwords_login, after.credentials.passwords_login)
    || credentialEscalates(before.credentials.second_factor, after.credentials.second_factor)
    || credentialEscalates(before.credentials.device_physical_lock, after.credentials.device_physical_lock)
    || credentialEscalates(before.credentials.policy_settings_mutation, after.credentials.policy_settings_mutation);
}

/** Whether the server's migration projection still needs the owner's explicit reconfirmation. */
export function permissionMigrationNeedsAttention(migration: PermissionMigrationView | undefined): boolean {
  if (!migration) return false;
  return migration.source !== "explicit_policy" || migration.legacy_mixed === true || migration.reconciliation_required === true;
}

export function permissionPresetLabelKey(preset: PermissionPreset): string {
  switch (preset) {
    case "strict_control":
      return "settings-agent-permissions.preset_strict_control";
    case "developer_velocity":
      return "settings-agent-permissions.preset_developer_velocity";
    case "full_custody":
      return "settings-agent-permissions.preset_full_custody";
    default:
      return "settings-agent-permissions.preset_custom";
  }
}

export function workspaceBlockDirty(saved: PermissionPolicy, draft: PermissionPolicy): boolean {
  return JSON.stringify(normalizePolicy(saved).workspace) !== JSON.stringify(normalizePolicy(draft).workspace);
}

export function personalBlockDirty(saved: PermissionPolicy, draft: PermissionPolicy): boolean {
  return JSON.stringify(normalizePolicy(saved).personal) !== JSON.stringify(normalizePolicy(draft).personal);
}

export function credentialsBlockDirty(saved: PermissionPolicy, draft: PermissionPolicy): boolean {
  return JSON.stringify(normalizePolicy(saved).credentials) !== JSON.stringify(normalizePolicy(draft).credentials);
}

export function triggerBlockDirty(saved: PermissionPolicy, draft: PermissionPolicy): boolean {
  return JSON.stringify(normalizePolicy(saved).trigger) !== JSON.stringify(normalizePolicy(draft).trigger);
}

export function normalizePolicyProjection(projection: PermissionPolicyProjection | undefined): PermissionPolicy | null {
  if (!projection) return null;
  return normalizePolicy(projection);
}
