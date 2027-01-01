// Unified 3 + 1 Permissions home (RFC #51621 Phase 2): presets, Workspace & Device, Outward & Personal
// Domains, Credentials & Sovereignty, Trigger Trust & Automation, migration banner, hard boundaries.
// All server authority stays in the projection received from /assistant; writes go only through the single
// permission_policy endpoint and never paint an unsaved draft as saved.
import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import {
  AUTOMATION_TIERS,
  CREDENTIAL_SUBDOMAINS,
  CREDENTIAL_TIERS,
  EXTERNAL_TRIGGER_TIERS,
  PERSONAL_SUBDOMAINS,
  PERSONAL_TIERS,
  SELECTABLE_PRESETS,
  WORKSPACE_TIERS,
  clonePolicy,
  credentialsBlockDirty,
  isPermissionPolicyProjection,
  isSelectablePreset,
  normalizePolicy,
  permissionMigrationNeedsAttention,
  permissionPolicyEqual,
  permissionPolicyEscalates,
  permissionPolicyPayload,
  permissionPresetLabelKey,
  personalBlockDirty,
  previewPresetPolicy,
  storedPreset,
  triggerBlockDirty,
  workspaceBlockDirty,
  type AutomationTier,
  type CredentialSubDomain,
  type CredentialTier,
  type ExternalTriggerTier,
  type OutwardSubDomain,
  type PermissionMigrationView,
  type PermissionPolicy,
  type PermissionPolicyProjection,
  type PermissionPreset,
  type PersonalTier,
  type SelectablePermissionPreset,
  type WorkspaceTier,
} from "../../lib/permission-policy";
import { Button, Dialog, Pill, Switch, toast } from "../../ui/atoms";
import { Group, Row } from "../settings/SettingsParts";
import { plainErrorText } from "./plain-error-text";

export type ScopedPermissionApi = <T>(
  path: string,
  init?: RequestInit & { json?: unknown },
) => Promise<T>;

export interface PermissionsPolicyHomeProps {
  manager: string;
  profile: {
    manager?: string;
    permission_policy: PermissionPolicyProjection;
    permission_migration?: PermissionMigrationView;
    permission_tier_migration_hint?: string;
  };
  readOnly?: boolean;
  isCurrent: () => boolean;
  scopedApi: ScopedPermissionApi;
  onSaved: (response: Record<string, unknown>) => void;
}

interface DraftState {
  policy: PermissionPolicy;
  preset: SelectablePermissionPreset | null;
}

const PRESET_KEYS: Record<PermissionPreset, { title: string; desc: string }> = {
  strict_control: {
    title: "settings-agent-permissions.preset_strict_control",
    desc: "settings-agent-permissions.preset_strict_control_desc",
  },
  developer_velocity: {
    title: "settings-agent-permissions.preset_developer_velocity",
    desc: "settings-agent-permissions.preset_developer_velocity_desc",
  },
  full_custody: {
    title: "settings-agent-permissions.preset_full_custody",
    desc: "settings-agent-permissions.preset_full_custody_desc",
  },
  custom: {
    title: "settings-agent-permissions.preset_custom",
    desc: "settings-agent-permissions.preset_custom",
  },
};

const WORKSPACE_KEYS: Record<WorkspaceTier, { label: string; desc: string }> = {
  ask_every_time: {
    label: "settings-agent-permissions.workspace_ask_every_time",
    desc: "settings-agent-permissions.workspace_ask_every_time_desc",
  },
  auto_edit: {
    label: "settings-agent-permissions.workspace_auto_edit",
    desc: "settings-agent-permissions.workspace_auto_edit_desc",
  },
  full_access: {
    label: "settings-agent-permissions.workspace_full_access",
    desc: "settings-agent-permissions.workspace_full_access_desc",
  },
};

const PERSONAL_KEYS: Record<OutwardSubDomain, { label: string; hint: string }> = {
  money_spending: {
    label: "settings-agent-permissions.personal_money_spending",
    hint: "settings-agent-permissions.personal_money_hint",
  },
  health_privacy: {
    label: "settings-agent-permissions.personal_health_privacy",
    hint: "settings-agent-permissions.personal_health_hint",
  },
  speaking_as_owner: {
    label: "settings-agent-permissions.personal_speaking_as_owner",
    hint: "settings-agent-permissions.personal_owner_hint",
  },
};

const PERSONAL_TIER_KEYS: Record<PersonalTier, { label: string; desc: string }> = {
  disabled: {
    label: "settings-agent-permissions.personal_tier_disabled",
    desc: "settings-agent-permissions.personal_tier_disabled_desc",
  },
  ask_every_time: {
    label: "settings-agent-permissions.personal_tier_ask_every_time",
    desc: "settings-agent-permissions.personal_tier_ask_every_time_desc",
  },
  auto_within_scope: {
    label: "settings-agent-permissions.personal_tier_auto_within_scope",
    desc: "settings-agent-permissions.personal_tier_auto_within_scope_desc",
  },
  full_delegation: {
    label: "settings-agent-permissions.personal_tier_full_delegation",
    desc: "settings-agent-permissions.personal_tier_full_delegation_desc",
  },
};

const CREDENTIAL_KEYS: Record<CredentialSubDomain, { label: string; hint: string }> = {
  passwords_login: {
    label: "settings-agent-permissions.credential_passwords_login",
    hint: "settings-agent-permissions.credential_hint_passwords",
  },
  second_factor: {
    label: "settings-agent-permissions.credential_second_factor",
    hint: "settings-agent-permissions.credential_hint_second_factor",
  },
  device_physical_lock: {
    label: "settings-agent-permissions.credential_device_physical_lock",
    hint: "settings-agent-permissions.credential_hint_device",
  },
  policy_settings_mutation: {
    label: "settings-agent-permissions.credential_policy_settings_mutation",
    hint: "settings-agent-permissions.credential_hint_policy",
  },
};

const CREDENTIAL_TIER_KEYS: Record<CredentialTier, { label: string; desc: string }> = {
  disabled: {
    label: "settings-agent-permissions.credential_tier_disabled",
    desc: "settings-agent-permissions.credential_tier_disabled_desc",
  },
  owner_isolated_only: {
    label: "settings-agent-permissions.credential_tier_owner_isolated_only",
    desc: "settings-agent-permissions.credential_tier_owner_isolated_only_desc",
  },
  managed_vault_auto_fill: {
    label: "settings-agent-permissions.credential_tier_managed_vault_auto_fill",
    desc: "settings-agent-permissions.credential_tier_managed_vault_auto_fill_desc",
  },
  full_delegation: {
    label: "settings-agent-permissions.credential_tier_full_delegation",
    desc: "settings-agent-permissions.credential_tier_full_delegation_desc",
  },
};

const AUTOMATION_TIER_KEYS: Record<AutomationTier, { label: string; desc: string }> = {
  draft: {
    label: "settings-agent-permissions.automation_tier_draft",
    desc: "settings-agent-permissions.automation_tier_draft_desc",
  },
  rule_allowlist: {
    label: "settings-agent-permissions.automation_tier_rule_allowlist",
    desc: "settings-agent-permissions.automation_tier_rule_allowlist_desc",
  },
  full_delegation: {
    label: "settings-agent-permissions.automation_tier_full_delegation",
    desc: "settings-agent-permissions.automation_tier_full_delegation_desc",
  },
};

const EXTERNAL_TIER_KEYS: Record<ExternalTriggerTier, { label: string; desc: string }> = {
  ignore: {
    label: "settings-agent-permissions.external_tier_ignore",
    desc: "settings-agent-permissions.external_tier_ignore_desc",
  },
  read_only_draft: {
    label: "settings-agent-permissions.external_tier_read_only_draft",
    desc: "settings-agent-permissions.external_tier_read_only_draft_desc",
  },
  allowlisted: {
    label: "settings-agent-permissions.external_tier_allowlisted",
    desc: "settings-agent-permissions.external_tier_allowlisted_desc",
  },
  full_delegation: {
    label: "settings-agent-permissions.external_tier_full_delegation",
    desc: "settings-agent-permissions.external_tier_full_delegation_desc",
  },
};

const BOUNDARY_KEYS = [
  "settings-agent-permissions.boundary_read_only_promotion",
  "settings-agent-permissions.boundary_irreversible_plans",
  "settings-agent-permissions.boundary_passwords_login_2fa",
  "settings-agent-permissions.boundary_physical_locks",
  "settings-agent-permissions.boundary_privacy_space_outbound",
] as const;

function draftFromProjection(projection: PermissionPolicyProjection): DraftState {
  return {
    policy: normalizePolicy(projection),
    preset: isSelectablePreset(projection.preset) ? projection.preset : null,
  };
}

function migrationDescriptionKey(migration: PermissionMigrationView): string {
  if (migration.source === "invalid_stored_policy") return "settings-agent-permissions.migration_invalid_desc";
  if (migration.source === "legacy_mixed" || migration.legacy_mixed) return "settings-agent-permissions.migration_mixed_desc";
  return "settings-agent-permissions.migration_legacy_desc";
}

export function PermissionsPolicyHome({
  manager,
  profile,
  readOnly = false,
  isCurrent,
  scopedApi,
  onSaved,
}: PermissionsPolicyHomeProps) {
  const savedProjection = profile.permission_policy;
  const savedPolicy = useMemo(() => normalizePolicy(savedProjection), [savedProjection]);
  const savedPreset = storedPreset(savedProjection);
  const migration = profile.permission_migration;
  const savedSignature = useMemo(() => JSON.stringify(permissionPolicyPayload(savedPolicy)), [savedPolicy]);

  const [draft, setDraft] = useState<DraftState>(() => draftFromProjection(savedProjection));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [confirmTarget, setConfirmTarget] = useState<Record<string, unknown> | null>(null);
  const busyRef = useRef(false);
  const mountedRef = useRef(true);
  const previousSavedRef = useRef<PermissionPolicy>(savedPolicy);
  const lastSavedSignatureRef = useRef(savedSignature);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
    };
  }, []);

  // A refreshed server projection replaces the draft only when the owner had no unsaved edits.
  useEffect(() => {
    if (lastSavedSignatureRef.current === savedSignature) return;
    lastSavedSignatureRef.current = savedSignature;
    setDraft((current) => {
      if (permissionPolicyEqual(current.policy, previousSavedRef.current)) {
        return draftFromProjection(savedProjection);
      }
      return current;
    });
    previousSavedRef.current = savedPolicy;
  }, [savedProjection, savedPolicy, savedSignature]);

  const draftPresetDisplay: PermissionPreset = draft.preset ?? "custom";
  const dirty = !permissionPolicyEqual(savedPolicy, draft.policy);
  const disabled = busy || readOnly;
  const migrationAttention = permissionMigrationNeedsAttention(migration);

  const editPolicy = (update: (policy: PermissionPolicy) => PermissionPolicy) => {
    if (disabled) return;
    setError("");
    setDraft((current) => ({ policy: update(clonePolicy(current.policy)), preset: null }));
  };

  const selectPreset = (preset: SelectablePermissionPreset) => {
    if (disabled) return;
    setError("");
    setDraft({ policy: previewPresetPolicy(preset), preset });
  };

  const discard = () => {
    if (disabled) return;
    setError("");
    setDraft(draftFromProjection(savedProjection));
  };

  const performSave = async (body: Record<string, unknown>) => {
    if (busyRef.current || !isCurrent()) return;
    busyRef.current = true;
    setBusy(true);
    setError("");
    try {
      const response = await scopedApi<Record<string, unknown>>("/assistant", { method: "PUT", json: body });
      if (!mountedRef.current || !isCurrent()) return;
      if (typeof response?.manager === "string" && response.manager !== manager) {
        throw new Error(t("settings-agent-permissions.save_unconfirmed"));
      }
      const nextProjection = response.permission_policy;
      if (!isPermissionPolicyProjection(nextProjection)) {
        throw new Error(t("settings-agent-permissions.save_unconfirmed"));
      }
      const nextMigration: PermissionMigrationView = response.permission_migration && typeof response.permission_migration === "object"
        ? response.permission_migration as PermissionMigrationView
        : { source: "explicit_policy", legacy_mixed: false, reconciliation_required: false };
      const normalizedResponse = {
        ...response,
        permission_policy: nextProjection,
        permission_migration: nextMigration,
      };
      previousSavedRef.current = normalizePolicy(nextProjection);
      lastSavedSignatureRef.current = JSON.stringify(permissionPolicyPayload(previousSavedRef.current));
      setDraft(draftFromProjection(nextProjection));
      onSaved(normalizedResponse);
      toast(t("settings-agent-permissions.saved_toast"), "ok");
    } catch (e) {
      if (!mountedRef.current || !isCurrent()) return;
      if (e instanceof ApiError && e.code === "permission_policy_confirmation_required") {
        setConfirmTarget(body);
        return;
      }
      const message = plainErrorText(e);
      setError(message);
      toast(t("settings-assistantsettings.save_failed", { error: message }), "error");
    } finally {
      busyRef.current = false;
      if (mountedRef.current) setBusy(false);
    }
  };

  const saveDraft = () => {
    if (disabled || !dirty) return;
    let permissionPolicy: Record<string, unknown>;
    let nextPolicy: PermissionPolicy;
    if (draft.preset && isSelectablePreset(draft.preset)) {
      permissionPolicy = { preset: draft.preset };
      nextPolicy = previewPresetPolicy(draft.preset);
    } else {
      permissionPolicy = permissionPolicyPayload(draft.policy);
      nextPolicy = draft.policy;
    }
    // Escalation uses the client mirror only for the prompt; the server remains authoritative and can still ask.
    if (permissionPolicyEscalates(savedPolicy, nextPolicy)) {
      setConfirmTarget({ permission_policy: permissionPolicy });
      return;
    }
    void performSave({ permission_policy: permissionPolicy });
  };

  const reconfirmMigration = () => {
    if (disabled) return;
    const body = { permission_policy: permissionPolicyPayload(savedPolicy) };
    void performSave(body);
  };

  const downgradeStrict = () => {
    if (disabled) return;
    void performSave({ permission_policy: { preset: "strict_control" } });
  };

  const confirmPending = () => {
    const target = confirmTarget;
    if (!target) return;
    setConfirmTarget(null);
    void performSave({ ...target, confirm_autonomous: true });
  };

  const workspaceDirty = workspaceBlockDirty(savedPolicy, draft.policy);
  const personalDirty = personalBlockDirty(savedPolicy, draft.policy);
  const credentialsDirty = credentialsBlockDirty(savedPolicy, draft.policy);
  const triggerDirty = triggerBlockDirty(savedPolicy, draft.policy);

  return (
    <div
      id="permissions-home"
      data-testid="permissions-policy-home"
      data-permission-state={dirty ? "unsaved" : "saved"}
      data-permission-saved-preset={savedPreset}
      data-permission-draft-preset={draftPresetDisplay}
      className="mb-5"
    >
      <Group
        anchor="permission-presets"
        title={t("settings-agent-permissions.presets_title")}
        footer={t("settings-agent-permissions.presets_hint")}
        right={(
          <span
            data-testid="permission-save-status"
            role="status"
            className="text-submeta text-ink-3"
          >
            {busy
              ? t("settings-agent-permissions.saving")
              : dirty
                ? t("settings-agent-permissions.unsaved_changes")
                : t("settings-agent-permissions.all_changes_saved")}
          </span>
        )}
      >
        <div className="px-4 py-3">
          <p className="mb-3 text-label leading-relaxed text-ink-2">{t("settings-agent-permissions.home_intro")}</p>
          {migrationAttention && (
            <div
              data-testid="permission-migration-banner"
              className="mb-3 rounded-card border border-orange/40 bg-inset px-3.5 py-3"
            >
              <p className="text-meta font-medium text-ink">{t("settings-agent-permissions.migration_title")}</p>
              <p className="mt-1 text-submeta leading-relaxed text-ink-2">
                {t(migrationDescriptionKey(migration!))}
              </p>
              <div className="mt-3 flex flex-wrap items-center gap-2">
                <Button
                  tone="primary"
                  size="sm"
                  testId="permission-migration-reconfirm"
                  disabled={disabled}
                  busy={busy}
                  onClick={reconfirmMigration}
                >
                  {t("settings-agent-permissions.migration_reconfirm")}
                </Button>
                <Button
                  tone="secondary"
                  size="sm"
                  testId="permission-migration-downgrade"
                  disabled={disabled}
                  onClick={downgradeStrict}
                >
                  {t("settings-agent-permissions.migration_downgrade")}
                </Button>
              </div>
            </div>
          )}
          {readOnly && (
            <p data-testid="permission-read-only" className="mb-3 text-submeta text-orange">
              {t("settings-agent-permissions.read_only")}
            </p>
          )}
          {error && (
            <p data-testid="permission-save-error" role="alert" className="mb-3 break-words text-label text-red">
              {error}
            </p>
          )}
          <div className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-submeta text-ink-2">
            <span data-testid="permission-saved-summary">
              {t("settings-agent-permissions.saved_preset", { preset: t(permissionPresetLabelKey(savedPreset)) })}
            </span>
            {dirty && (
              <span data-testid="permission-draft-summary" className="text-orange">
                {t("settings-agent-permissions.draft_preset", { preset: t(permissionPresetLabelKey(draftPresetDisplay)) })}
              </span>
            )}
          </div>
          <fieldset className="grid min-w-0 gap-2 sm:grid-cols-3" disabled={disabled}>
            <legend className="sr-only">{t("settings-agent-permissions.presets_title")}</legend>
            {SELECTABLE_PRESETS.map((preset) => {
              const selected = draft.preset === preset;
              const saved = savedPreset === preset;
              return (
                <label
                  key={preset}
                  data-testid={`permission-preset-${preset}`}
                  data-preset-selected={selected}
                  data-preset-saved={saved}
                  data-preset-unsaved={selected && !saved}
                  className={`flex min-w-0 cursor-pointer items-start gap-2.5 rounded-control border px-3 py-2.5 transition-colors hover:bg-hover has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent ${selected ? "border-accent bg-accent-tint" : "border-line bg-surface"}`}
                >
                  <input
                    type="radio"
                    name={`permission-preset-${manager}`}
                    value={preset}
                    checked={selected}
                    disabled={disabled}
                    onChange={() => selectPreset(preset)}
                    className="mt-0.5 size-4 shrink-0 accent-[var(--accent)]"
                  />
                  <span className="min-w-0 flex-1">
                    <span className="flex flex-wrap items-center gap-1.5">
                      <span className="text-label font-semibold text-ink">{t(PRESET_KEYS[preset].title)}</span>
                      {preset === "developer_velocity" && (
                        <Pill tone="accent">{t("settings-agent-permissions.preset_recommended")}</Pill>
                      )}
                      {saved && (
                        <Pill tone="green" data-testid={`permission-preset-saved-${preset}`}>
                          {t("settings-agent-permissions.saved")}
                        </Pill>
                      )}
                      {selected && !saved && (
                        <Pill tone="orange" data-testid={`permission-preset-unsaved-${preset}`}>
                          {t("settings-agent-permissions.unsaved")}
                        </Pill>
                      )}
                    </span>
                    <span className="mt-0.5 block text-submeta leading-snug text-ink-2">{t(PRESET_KEYS[preset].desc)}</span>
                  </span>
                </label>
              );
            })}
          </fieldset>
          <div className="mt-3 flex flex-wrap items-center gap-2">
            <Button
              tone="primary"
              size="sm"
              testId="permission-save"
              disabled={disabled || !dirty}
              busy={busy}
              onClick={saveDraft}
            >
              {t("settings-agent-permissions.save_changes")}
            </Button>
            <Button
              tone="quiet"
              size="sm"
              testId="permission-discard"
              disabled={disabled || !dirty}
              onClick={discard}
            >
              {t("settings-agent-permissions.discard_changes")}
            </Button>
          </div>
        </div>
      </Group>

      {/* Block 1: Workspace & Device */}
      <Group
        anchor="workspace-device"
        id="coding-agent-permission"
        title={t("settings-agent-permissions.workspace_title")}
        footer={t("settings-agent-permissions.workspace_hint")}
        right={workspaceDirty ? <Pill tone="orange" data-permission-block-unsaved="workspace">{t("settings-agent-permissions.unsaved")}</Pill> : undefined}
      >
        <div className="px-4 py-3">
          <fieldset className="min-w-0 space-y-2" disabled={disabled}>
            <legend className="sr-only">{t("settings-agent-permissions.workspace_title")}</legend>
            {WORKSPACE_TIERS.map((tier) => {
              const checked = draft.policy.workspace.tier === tier;
              return (
                <label
                  key={tier}
                  data-testid={`permission-workspace-tier-${tier}`}
                  className={`flex min-w-0 cursor-pointer items-start gap-2.5 rounded-control border px-3 py-2.5 transition-colors hover:bg-hover has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent ${checked ? "border-accent bg-accent-tint" : "border-line bg-surface"}`}
                >
                  <input
                    type="radio"
                    name={`permission-workspace-tier-${manager}`}
                    value={tier}
                    checked={checked}
                    disabled={disabled}
                    onChange={() => editPolicy((policy) => {
                      policy.workspace.tier = tier;
                      policy.workspace.confirm_high_risk_changes = tier === "full_access"
                        ? (draft.policy.workspace.confirm_high_risk_changes || draft.policy.workspace.tier !== "full_access")
                        : true;
                      return policy;
                    })}
                    className="mt-0.5 size-4 shrink-0 accent-[var(--accent)]"
                  />
                  <span className="min-w-0">
                    <span className="block text-label font-semibold text-ink">{t(WORKSPACE_KEYS[tier].label)}</span>
                    <span className="mt-0.5 block text-submeta leading-snug text-ink-2">{t(WORKSPACE_KEYS[tier].desc)}</span>
                  </span>
                </label>
              );
            })}
          </fieldset>
          {draft.policy.workspace.tier === "full_access" && (
            <div className="mt-3 rounded-control border border-line bg-inset">
              <Row
                label={t("settings-agent-permissions.confirm_high_risk")}
                hint={t("settings-agent-permissions.confirm_high_risk_hint")}
                wrapHint
                wrapLabel
              >
                <Switch
                  on={draft.policy.workspace.confirm_high_risk_changes}
                  disabled={disabled}
                  onChange={(on) => editPolicy((policy) => {
                    policy.workspace.confirm_high_risk_changes = on;
                    return policy;
                  })}
                  label={t("settings-agent-permissions.confirm_high_risk")}
                  testId="permission-confirm-high-risk"
                />
              </Row>
            </div>
          )}
        </div>
      </Group>

      {/* Block 2: Outward & Personal Domains */}
      <Group
        anchor="outward-personal"
        title={t("settings-agent-permissions.personal_title")}
        footer={t("settings-agent-permissions.personal_hint")}
        right={personalDirty ? <Pill tone="orange" data-permission-block-unsaved="personal">{t("settings-agent-permissions.unsaved")}</Pill> : undefined}
      >
        {PERSONAL_SUBDOMAINS.map((domain) => {
          const item = draft.policy.personal[domain];
          const keys = PERSONAL_KEYS[domain];
          return (
            <div key={domain} data-testid={`permission-personal-${domain}`} className="px-4 py-3">
              <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0">
                  <label htmlFor={`permission-personal-${domain}-select`} className="block text-meta font-medium text-ink">
                    {t(keys.label)}
                  </label>
                  <p className="mt-0.5 text-submeta leading-snug text-ink-3">{t(keys.hint)}</p>
                </div>
                <select
                  id={`permission-personal-${domain}-select`}
                  data-testid={`permission-personal-${domain}-tier`}
                  aria-label={t(keys.label)}
                  value={item.tier}
                  disabled={disabled}
                  onChange={(event) => editPolicy((policy) => {
                    policy.personal[domain].tier = event.target.value as PersonalTier;
                    return policy;
                  })}
                  className="h-8 min-w-48 max-w-full rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent disabled:opacity-60 pointer-coarse:min-h-11"
                >
                  {PERSONAL_TIERS.map((tier) => (
                    <option key={tier} value={tier}>{t(PERSONAL_TIER_KEYS[tier].label)}</option>
                  ))}
                </select>
              </div>
              <p data-testid={`permission-personal-${domain}-desc`} className="mt-1.5 text-submeta leading-snug text-ink-2">
                {t(PERSONAL_TIER_KEYS[item.tier].desc)}
              </p>
            </div>
          );
        })}
      </Group>

      {/* Block 3: Credentials & Sovereignty */}
      <Group
        anchor="credentials-sovereignty"
        title={t("settings-agent-permissions.credentials_title")}
        footer={t("settings-agent-permissions.credentials_hint")}
        right={credentialsDirty ? <Pill tone="orange" data-permission-block-unsaved="credentials">{t("settings-agent-permissions.unsaved")}</Pill> : undefined}
      >
        {CREDENTIAL_SUBDOMAINS.map((domain) => {
          const item = draft.policy.credentials[domain];
          const keys = CREDENTIAL_KEYS[domain];
          return (
            <div key={domain} data-testid={`permission-credential-${domain}`} className="px-4 py-3">
              <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0">
                  <label htmlFor={`permission-credential-${domain}-select`} className="block text-meta font-medium text-ink">
                    {t(keys.label)}
                  </label>
                  <p className="mt-0.5 text-submeta leading-snug text-ink-3">{t(keys.hint)}</p>
                </div>
                <select
                  id={`permission-credential-${domain}-select`}
                  data-testid={`permission-credential-${domain}-tier`}
                  aria-label={t(keys.label)}
                  value={item.tier}
                  disabled={disabled}
                  onChange={(event) => editPolicy((policy) => {
                    policy.credentials[domain].tier = event.target.value as CredentialTier;
                    return policy;
                  })}
                  className="h-8 min-w-48 max-w-full rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent disabled:opacity-60 pointer-coarse:min-h-11"
                >
                  {CREDENTIAL_TIERS.map((tier) => (
                    <option key={tier} value={tier}>{t(CREDENTIAL_TIER_KEYS[tier].label)}</option>
                  ))}
                </select>
              </div>
              <p data-testid={`permission-credential-${domain}-desc`} className="mt-1.5 text-submeta leading-snug text-ink-2">
                {t(CREDENTIAL_TIER_KEYS[item.tier].desc)}
              </p>
            </div>
          );
        })}
      </Group>

      {/* Block 4: Trigger Trust & Automation */}
      <Group
        anchor="trigger-trust"
        title={t("settings-agent-permissions.trigger_title")}
        footer={t("settings-agent-permissions.trigger_hint")}
        right={triggerDirty ? <Pill tone="orange" data-permission-block-unsaved="trigger">{t("settings-agent-permissions.unsaved")}</Pill> : undefined}
      >
        <div data-testid="permission-trigger-owner-direct" className="px-4 py-3">
          <p className="text-meta font-medium text-ink">{t("settings-agent-permissions.trigger_owner_direct")}</p>
          <p className="mt-0.5 text-submeta leading-snug text-ink-3">
            {t("settings-agent-permissions.trigger_owner_direct_desc")}
          </p>
        </div>
        <div className="px-4 py-3">
          <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
            <div className="min-w-0">
              <label htmlFor="permission-automation-tier-select" className="block text-meta font-medium text-ink">
                {t("settings-agent-permissions.trigger_automation_rules")}
              </label>
              <p className="mt-0.5 text-submeta leading-snug text-ink-3">
                {t("settings-agent-permissions.trigger_automation_rules_hint")}
              </p>
            </div>
            <select
              id="permission-automation-tier-select"
              data-testid="permission-automation-tier"
              aria-label={t("settings-agent-permissions.trigger_automation_rules")}
              value={draft.policy.trigger.automation_tier}
              disabled={disabled}
              onChange={(event) => editPolicy((policy) => {
                policy.trigger.automation_tier = event.target.value as AutomationTier;
                return policy;
              })}
              className="h-8 min-w-48 max-w-full rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent disabled:opacity-60 pointer-coarse:min-h-11"
            >
              {AUTOMATION_TIERS.map((tier) => (
                <option key={tier} value={tier}>{t(AUTOMATION_TIER_KEYS[tier].label)}</option>
              ))}
            </select>
          </div>
          <p className="mt-1.5 text-submeta leading-snug text-ink-2">
            {t(AUTOMATION_TIER_KEYS[draft.policy.trigger.automation_tier].desc)}
          </p>
        </div>
        <div className="px-4 py-3">
          <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
            <div className="min-w-0">
              <label htmlFor="permission-external-tier-select" className="block text-meta font-medium text-ink">
                {t("settings-agent-permissions.trigger_external_input")}
              </label>
              <p className="mt-0.5 text-submeta leading-snug text-ink-3">
                {t("settings-agent-permissions.trigger_external_input_hint")}
              </p>
            </div>
            <select
              id="permission-external-tier-select"
              data-testid="permission-external-tier"
              aria-label={t("settings-agent-permissions.trigger_external_input")}
              value={draft.policy.trigger.external_tier}
              disabled={disabled}
              onChange={(event) => editPolicy((policy) => {
                policy.trigger.external_tier = event.target.value as ExternalTriggerTier;
                return policy;
              })}
              className="h-8 min-w-48 max-w-full rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent disabled:opacity-60 pointer-coarse:min-h-11"
            >
              {EXTERNAL_TRIGGER_TIERS.map((tier) => (
                <option key={tier} value={tier}>{t(EXTERNAL_TIER_KEYS[tier].label)}</option>
              ))}
            </select>
          </div>
          <p className="mt-1.5 text-submeta leading-snug text-ink-2">
            {t(EXTERNAL_TIER_KEYS[draft.policy.trigger.external_tier].desc)}
          </p>
        </div>
      </Group>

      {/* Hard boundaries and copy-settings boundary */}
      <Group anchor="permission-boundaries" title={t("settings-agent-permissions.boundaries_title")}>
        <div className="space-y-2 px-4 py-3">
          {BOUNDARY_KEYS.map((key) => (
            <p key={key} data-testid={`permission-boundary-${key.split(".").slice(1)[0]}`} className="text-submeta leading-relaxed text-ink-2">
              {t(key)}
            </p>
          ))}
          <p data-testid="permission-boundary-copy" className="flex items-start gap-1.5 text-submeta leading-relaxed text-ink-2">
            {t("settings-agent-permissions.boundary_copy_settings")}
          </p>
        </div>
      </Group>

      <Dialog
        open={confirmTarget !== null}
        onClose={() => { if (!busy) setConfirmTarget(null); }}
        title={t("settings-agent-permissions.confirm_title")}
        width={480}
        footer={(
          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button tone="quiet" disabled={busy} testId="permission-confirm-cancel" onClick={() => setConfirmTarget(null)}>
              {t("common.cancel")}
            </Button>
            <Button tone="primary" busy={busy} disabled={busy} testId="permission-confirm-save" onClick={confirmPending}>
              {t("settings-agent-permissions.confirm_action")}
            </Button>
          </div>
        )}
      >
        <div className="space-y-3" data-permission-confirm-dialog="">
          <p className="text-meta leading-relaxed text-ink-2">
            {t("settings-agent-permissions.confirm_intro")}
          </p>
          <ul className="list-disc space-y-2 rounded-card border border-line bg-inset py-3 pr-3.5 pl-7 text-submeta leading-relaxed text-ink-2">
            <li>{t("settings-agent-permissions.confirm_boundary_secrets")}</li>
            <li>{t("settings-agent-permissions.confirm_boundary_copy")}</li>
          </ul>
        </div>
      </Dialog>
    </div>
  );
}
