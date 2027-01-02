package persona.core.designsystem

import android.content.res.Resources
import androidx.compose.runtime.Composable
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.PermissionAutomationRule
import persona.core.contracts.api.PermissionAutomationSummary
import persona.core.contracts.api.PermissionAutomationTier
import persona.core.contracts.api.PermissionCredentialDomain
import persona.core.contracts.api.PermissionCredentialTier
import persona.core.contracts.api.PermissionExternalTier
import persona.core.contracts.api.PermissionMigrationNotice
import persona.core.contracts.api.PermissionPersonalDomain
import persona.core.contracts.api.PermissionPersonalTier
import persona.core.contracts.api.PermissionPolicyProjection
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionScopeLimits
import persona.core.contracts.api.PermissionScopeSummary
import persona.core.contracts.api.PermissionWorkspaceTier
import persona.core.contracts.api.scopeSummary
import java.util.Locale

/**
 * Plain-language copy for the canonical 3+1 permission model (RFC #51621), shared by the Permissions home,
 * the read-only Automation summary and the Assistant settings managed card. One vocabulary in English,
 * Simplified Chinese and Japanese; wire tokens are never shown to owners.
 */
object PermissionPolicyCopy {
    // MARK: Presets

    @Composable
    fun presetTitle(preset: PermissionPreset): String = stringResource(presetTitleRes(preset))

    fun presetTitle(preset: PermissionPreset, res: Resources): String = res.getString(presetTitleRes(preset))

    fun presetTitleRes(preset: PermissionPreset): Int = when (preset) {
        PermissionPreset.StrictControl -> R.string.designsystem_perm_preset_strict_control
        PermissionPreset.DeveloperVelocity -> R.string.designsystem_perm_preset_developer_velocity
        PermissionPreset.FullCustody -> R.string.designsystem_perm_preset_full_custody
        else -> R.string.designsystem_perm_preset_custom
    }

    @Composable
    fun presetDetail(preset: PermissionPreset): String = stringResource(presetDetailRes(preset))

    fun presetDetail(preset: PermissionPreset, res: Resources): String = res.getString(presetDetailRes(preset))

    fun presetDetailRes(preset: PermissionPreset): Int = when (preset) {
        PermissionPreset.StrictControl -> R.string.designsystem_perm_preset_strict_control_desc
        PermissionPreset.DeveloperVelocity -> R.string.designsystem_perm_preset_developer_velocity_desc
        PermissionPreset.FullCustody -> R.string.designsystem_perm_preset_full_custody_desc
        else -> R.string.designsystem_perm_preset_custom
    }

    // MARK: Workspace & Device

    @Composable
    fun workspaceTierTitle(tier: PermissionWorkspaceTier): String = stringResource(workspaceTierTitleRes(tier))

    fun workspaceTierTitle(tier: PermissionWorkspaceTier, res: Resources): String = res.getString(workspaceTierTitleRes(tier))

    fun workspaceTierTitleRes(tier: PermissionWorkspaceTier): Int = when (tier) {
        PermissionWorkspaceTier.AskEveryTime -> R.string.designsystem_perm_workspace_ask_every_time
        PermissionWorkspaceTier.AutoEdit -> R.string.designsystem_perm_workspace_auto_edit
        PermissionWorkspaceTier.FullAccess -> R.string.designsystem_perm_workspace_full_access
        else -> R.string.designsystem_perm_unknown_tier
    }

    @Composable
    fun workspaceTierDetail(tier: PermissionWorkspaceTier): String = stringResource(workspaceTierDetailRes(tier))

    fun workspaceTierDetail(tier: PermissionWorkspaceTier, res: Resources): String = res.getString(workspaceTierDetailRes(tier))

    fun workspaceTierDetailRes(tier: PermissionWorkspaceTier): Int = when (tier) {
        PermissionWorkspaceTier.AskEveryTime -> R.string.designsystem_perm_workspace_ask_every_time_desc
        PermissionWorkspaceTier.AutoEdit -> R.string.designsystem_perm_workspace_auto_edit_desc
        PermissionWorkspaceTier.FullAccess -> R.string.designsystem_perm_workspace_full_access_desc
        else -> R.string.designsystem_perm_unknown_tier
    }

    // MARK: Outward & Personal Domains

    fun personalDomainTitleRes(domain: PermissionPersonalDomain): Int = when (domain) {
        PermissionPersonalDomain.MoneySpending -> R.string.designsystem_perm_personal_money_spending
        PermissionPersonalDomain.HealthPrivacy -> R.string.designsystem_perm_personal_health_privacy
        PermissionPersonalDomain.SpeakingAsOwner -> R.string.designsystem_perm_personal_speaking_as_owner
    }

    fun personalDomainHintRes(domain: PermissionPersonalDomain): Int = when (domain) {
        PermissionPersonalDomain.MoneySpending -> R.string.designsystem_perm_personal_money_hint
        PermissionPersonalDomain.HealthPrivacy -> R.string.designsystem_perm_personal_health_hint
        PermissionPersonalDomain.SpeakingAsOwner -> R.string.designsystem_perm_personal_owner_hint
    }

    @Composable
    fun personalTierTitle(tier: PermissionPersonalTier): String = stringResource(personalTierTitleRes(tier))

    fun personalTierTitle(tier: PermissionPersonalTier, res: Resources): String = res.getString(personalTierTitleRes(tier))

    fun personalTierTitleRes(tier: PermissionPersonalTier): Int = when (tier) {
        PermissionPersonalTier.Disabled -> R.string.designsystem_perm_personal_tier_disabled
        PermissionPersonalTier.AskEveryTime -> R.string.designsystem_perm_personal_tier_ask_every_time
        PermissionPersonalTier.AutoWithinScope -> R.string.designsystem_perm_personal_tier_auto_within_scope
        PermissionPersonalTier.FullDelegation -> R.string.designsystem_perm_personal_tier_full_delegation
        else -> R.string.designsystem_perm_unknown_tier
    }

    @Composable
    fun personalTierDetail(tier: PermissionPersonalTier): String = stringResource(personalTierDetailRes(tier))

    fun personalTierDetail(tier: PermissionPersonalTier, res: Resources): String = res.getString(personalTierDetailRes(tier))

    fun personalTierDetailRes(tier: PermissionPersonalTier): Int = when (tier) {
        PermissionPersonalTier.Disabled -> R.string.designsystem_perm_personal_tier_disabled_desc
        PermissionPersonalTier.AskEveryTime -> R.string.designsystem_perm_personal_tier_ask_every_time_desc
        PermissionPersonalTier.AutoWithinScope -> R.string.designsystem_perm_personal_tier_auto_within_scope_desc
        PermissionPersonalTier.FullDelegation -> R.string.designsystem_perm_personal_tier_full_delegation_desc
        else -> R.string.designsystem_perm_unknown_tier
    }

    /**
     * Scope limits shown for [domain], filtered to the dimensions the server evaluator enforces for that
     * domain. Never shows caps or merchants for health/speaking or channels for money.
     */
    fun personalScopeSummary(domain: PermissionPersonalDomain, scope: PermissionScopeLimits, res: Resources): String {
        val summary: PermissionScopeSummary = domain.scopeSummary(scope)
        if (summary.isEmpty) return res.getString(R.string.designsystem_perm_scope_empty)
        val parts = ArrayList<String>()
        summary.perTransactionCapCents?.let {
            parts += res.getString(R.string.designsystem_perm_scope_per_transaction_cap, amount(it))
        }
        summary.dailyCapCents?.let {
            parts += res.getString(R.string.designsystem_perm_scope_daily_cap, amount(it))
        }
        if (summary.allowedMerchants.isNotEmpty()) {
            parts += res.getString(R.string.designsystem_perm_scope_allowed_merchants, summary.allowedMerchants.joinToString(", "))
        }
        if (summary.allowedChannels.isNotEmpty()) {
            parts += res.getString(R.string.designsystem_perm_scope_allowed_channels, summary.allowedChannels.joinToString(", "))
        }
        if (summary.allowedRecipients.isNotEmpty()) {
            parts += res.getString(R.string.designsystem_perm_scope_allowed_recipients, summary.allowedRecipients.joinToString(", "))
        }
        return parts.joinToString(", ")
    }

    private fun amount(cents: Long): String = String.format(Locale.getDefault(), "%.2f", cents / 100.0)

    // MARK: Credentials & Sovereignty

    fun credentialDomainTitleRes(domain: PermissionCredentialDomain): Int = when (domain) {
        PermissionCredentialDomain.PasswordsLogin -> R.string.designsystem_perm_credential_passwords_login
        PermissionCredentialDomain.SecondFactor -> R.string.designsystem_perm_credential_second_factor
        PermissionCredentialDomain.DevicePhysicalLock -> R.string.designsystem_perm_credential_device_physical_lock
        PermissionCredentialDomain.PolicySettingsMutation -> R.string.designsystem_perm_credential_policy_settings_mutation
    }

    fun credentialDomainHintRes(domain: PermissionCredentialDomain): Int = when (domain) {
        PermissionCredentialDomain.PasswordsLogin -> R.string.designsystem_perm_credential_hint_passwords
        PermissionCredentialDomain.SecondFactor -> R.string.designsystem_perm_credential_hint_second_factor
        PermissionCredentialDomain.DevicePhysicalLock -> R.string.designsystem_perm_credential_hint_device
        PermissionCredentialDomain.PolicySettingsMutation -> R.string.designsystem_perm_credential_hint_policy
    }

    @Composable
    fun credentialTierTitle(tier: PermissionCredentialTier): String = stringResource(credentialTierTitleRes(tier))

    fun credentialTierTitle(tier: PermissionCredentialTier, res: Resources): String = res.getString(credentialTierTitleRes(tier))

    fun credentialTierTitleRes(tier: PermissionCredentialTier): Int = when (tier) {
        PermissionCredentialTier.Disabled -> R.string.designsystem_perm_credential_tier_disabled
        PermissionCredentialTier.OwnerIsolatedOnly -> R.string.designsystem_perm_credential_tier_owner_isolated_only
        PermissionCredentialTier.ManagedVaultAutoFill -> R.string.designsystem_perm_credential_tier_managed_vault_auto_fill
        PermissionCredentialTier.FullDelegation -> R.string.designsystem_perm_credential_tier_full_delegation
        else -> R.string.designsystem_perm_unknown_tier
    }

    @Composable
    fun credentialTierDetail(tier: PermissionCredentialTier): String = stringResource(credentialTierDetailRes(tier))

    fun credentialTierDetail(tier: PermissionCredentialTier, res: Resources): String = res.getString(credentialTierDetailRes(tier))

    fun credentialTierDetailRes(tier: PermissionCredentialTier): Int = when (tier) {
        PermissionCredentialTier.Disabled -> R.string.designsystem_perm_credential_tier_disabled_desc
        PermissionCredentialTier.OwnerIsolatedOnly -> R.string.designsystem_perm_credential_tier_owner_isolated_only_desc
        PermissionCredentialTier.ManagedVaultAutoFill -> R.string.designsystem_perm_credential_tier_managed_vault_auto_fill_desc
        PermissionCredentialTier.FullDelegation -> R.string.designsystem_perm_credential_tier_full_delegation_desc
        else -> R.string.designsystem_perm_unknown_tier
    }

    fun vaultTargetsSummary(targets: List<String>, res: Resources): String =
        if (targets.isEmpty()) res.getString(R.string.designsystem_perm_vault_targets_empty)
        else res.getString(R.string.designsystem_perm_vault_targets, targets.joinToString(", "))

    // MARK: Trigger Trust & Automation

    @Composable
    fun automationTierTitle(tier: PermissionAutomationTier): String = stringResource(automationTierTitleRes(tier))

    fun automationTierTitle(tier: PermissionAutomationTier, res: Resources): String = res.getString(automationTierTitleRes(tier))

    fun automationTierTitleRes(tier: PermissionAutomationTier): Int = when (tier) {
        PermissionAutomationTier.Draft -> R.string.designsystem_perm_automation_tier_draft
        PermissionAutomationTier.RuleAllowlist -> R.string.designsystem_perm_automation_tier_rule_allowlist
        PermissionAutomationTier.FullDelegation -> R.string.designsystem_perm_automation_tier_full_delegation
        else -> R.string.designsystem_perm_unknown_tier
    }

    @Composable
    fun automationTierDetail(tier: PermissionAutomationTier): String = stringResource(automationTierDetailRes(tier))

    fun automationTierDetail(tier: PermissionAutomationTier, res: Resources): String = res.getString(automationTierDetailRes(tier))

    fun automationTierDetailRes(tier: PermissionAutomationTier): Int = when (tier) {
        PermissionAutomationTier.Draft -> R.string.designsystem_perm_automation_tier_draft_desc
        PermissionAutomationTier.RuleAllowlist -> R.string.designsystem_perm_automation_tier_rule_allowlist_desc
        PermissionAutomationTier.FullDelegation -> R.string.designsystem_perm_automation_tier_full_delegation_desc
        else -> R.string.designsystem_perm_unknown_tier
    }

    @Composable
    fun externalTierTitle(tier: PermissionExternalTier): String = stringResource(externalTierTitleRes(tier))

    fun externalTierTitle(tier: PermissionExternalTier, res: Resources): String = res.getString(externalTierTitleRes(tier))

    fun externalTierTitleRes(tier: PermissionExternalTier): Int = when (tier) {
        PermissionExternalTier.Ignore -> R.string.designsystem_perm_external_tier_ignore
        PermissionExternalTier.ReadOnlyDraft -> R.string.designsystem_perm_external_tier_read_only_draft
        PermissionExternalTier.Allowlisted -> R.string.designsystem_perm_external_tier_allowlisted
        PermissionExternalTier.FullDelegation -> R.string.designsystem_perm_external_tier_full_delegation
        else -> R.string.designsystem_perm_unknown_tier
    }

    @Composable
    fun externalTierDetail(tier: PermissionExternalTier): String = stringResource(externalTierDetailRes(tier))

    fun externalTierDetail(tier: PermissionExternalTier, res: Resources): String = res.getString(externalTierDetailRes(tier))

    fun externalTierDetailRes(tier: PermissionExternalTier): Int = when (tier) {
        PermissionExternalTier.Ignore -> R.string.designsystem_perm_external_tier_ignore_desc
        PermissionExternalTier.ReadOnlyDraft -> R.string.designsystem_perm_external_tier_read_only_draft_desc
        PermissionExternalTier.Allowlisted -> R.string.designsystem_perm_external_tier_allowlisted_desc
        PermissionExternalTier.FullDelegation -> R.string.designsystem_perm_external_tier_full_delegation_desc
        else -> R.string.designsystem_perm_unknown_tier
    }

    fun automationRulesSummary(rules: List<PermissionAutomationRule>, res: Resources): String =
        if (rules.isEmpty()) res.getString(R.string.designsystem_perm_automation_rules_empty)
        else res.getString(R.string.designsystem_perm_automation_rules_configured, rules.size)

    fun externalAllowedActionsSummary(actions: List<String>, res: Resources): String =
        if (actions.isEmpty()) res.getString(R.string.designsystem_perm_external_actions_empty)
        else res.getString(R.string.designsystem_perm_external_actions_allowed, actions.joinToString(", "))

    // MARK: Hard boundaries, scopes and the copy boundary

    /** Hard-boundary explanation lines, in canonical order. */
    val hardBoundaryResources: List<Int> = listOf(
        R.string.designsystem_perm_boundary_read_only_promotion,
        R.string.designsystem_perm_boundary_irreversible_plans,
        R.string.designsystem_perm_boundary_passwords_login_2fa,
        R.string.designsystem_perm_boundary_physical_locks,
        R.string.designsystem_perm_boundary_privacy_space_outbound,
    )

    /** The five-boolean copy-settings boundary note; permission tiers are never copied between assistants. */
    val copyBoundaryResource: Int = R.string.designsystem_perm_boundary_copy_settings

    /** Scope hierarchy notes as (title, detail) resource pairs: global, session, launcher/role, legacy default. */
    val scopeNoteResources: List<Pair<Int, Int>> = listOf(
        R.string.designsystem_perm_scope_global_title to R.string.designsystem_perm_scope_global_detail,
        R.string.designsystem_perm_scope_session_title to R.string.designsystem_perm_scope_session_detail,
        R.string.designsystem_perm_scope_launcher_title to R.string.designsystem_perm_scope_launcher_detail,
        R.string.designsystem_perm_scope_legacy_title to R.string.designsystem_perm_scope_legacy_detail,
    )

    // MARK: Migration notices (plain language; raw server diagnostics are never rendered)

    @Composable
    fun migrationTitle(notice: PermissionMigrationNotice): String = stringResource(migrationTitleRes(notice))

    fun migrationTitleRes(notice: PermissionMigrationNotice): Int = R.string.designsystem_perm_migration_title

    @Composable
    fun migrationMessage(notice: PermissionMigrationNotice): String = stringResource(migrationMessageRes(notice))

    fun migrationMessageRes(notice: PermissionMigrationNotice): Int = when (notice) {
        PermissionMigrationNotice.InvalidStoredPolicy -> R.string.designsystem_perm_migration_invalid_desc
        PermissionMigrationNotice.LegacyMixed -> R.string.designsystem_perm_migration_mixed_desc
        PermissionMigrationNotice.ReconciliationRequired -> R.string.designsystem_perm_migration_mixed_desc
        PermissionMigrationNotice.LegacyMigration -> R.string.designsystem_perm_migration_legacy_desc
        PermissionMigrationNotice.None -> R.string.designsystem_perm_migration_legacy_desc
    }

    // MARK: Read-only Automation summary

    fun automationPresetLabel(summary: PermissionAutomationSummary, res: Resources): String {
        val preset = summary.preset
        val legacy = summary.legacyOrchestration
        return when {
            preset != null -> presetTitle(preset, res)
            legacy != null -> legacyOrchestrationLabel(legacy, res)
            else -> res.getString(R.string.designsystem_perm_summary_not_set)
        }
    }

    fun legacyOrchestrationLabel(raw: String, res: Resources): String = when (raw.trim().lowercase(Locale.ROOT)) {
        "autonomous" -> res.getString(R.string.designsystem_perm_legacy_full_autonomy)
        "guided", "model_led" -> res.getString(R.string.designsystem_perm_legacy_guided)
        else -> res.getString(R.string.designsystem_perm_preset_custom)
    }

    /** Plain-language policy label for a projection, used by the Assistant settings managed card. */
    fun projectionLabel(projection: PermissionPolicyProjection, res: Resources): String =
        presetTitle(projection.preset, res)
}
