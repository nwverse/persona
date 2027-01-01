package persona.core.contracts.api

import kotlinx.serialization.KSerializer
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.nullable
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonDecoder
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonEncoder
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonObjectBuilder
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put

/**
 * Typed, forward-compatible client view of Persona's canonical 3+1 permission policy wire contract
 * (RFC #51621, server Phase 1B projection in `server/internal/permissionmodel/modelwire` and
 * `server/internal/assistantwire/permission_tier_state.go`).
 *
 * The server owns the policy: `GET /api/v1/assistant` and `GET /api/v1/model-config` project
 * `permission_policy` (a preset plus the four blocks) and `permission_migration` (the migration state),
 * and `PUT /api/v1/assistant` accepts `permission_policy` as one preset or one complete policy document.
 * This file only decodes that projection, preserves unknown fields and unknown tokens from a newer
 * server verbatim, prepares complete policy documents for explicit writes, mirrors the server's
 * conservative escalation check for the confirmation prompt, and derives the read-only summaries the
 * Automation and Permissions screens show. It has no UI dependency (headless core).
 *
 * Older hubs that omit `permission_policy` / `permission_migration` decode to null so every caller
 * falls back to its existing legacy behavior without inventing a policy.
 */

/** The preset profile a projected policy matches, or `custom` when it matches none. */
sealed interface PermissionPreset {
    val wire: String

    data object StrictControl : PermissionPreset { override val wire: String = "strict_control" }
    data object DeveloperVelocity : PermissionPreset { override val wire: String = "developer_velocity" }
    data object FullCustody : PermissionPreset { override val wire: String = "full_custody" }

    /** Server projection only: an explicit policy that matches none of the three presets. Never a write. */
    data object Custom : PermissionPreset { override val wire: String = "custom" }

    /** A preset token from a newer server, kept verbatim. */
    data class Unknown(override val wire: String) : PermissionPreset

    /** True for the three presets a write may choose. */
    val selectable: Boolean get() = this == StrictControl || this == DeveloperVelocity || this == FullCustody

    companion object {
        /**
         * The three presets a write may choose, in canonical order. A getter, not a static initializer:
         * a companion field referencing the nested objects would initialize before them when a nested
         * object is the first class loaded, leaving null entries.
         */
        val SELECTABLE: List<PermissionPreset> get() = listOf(StrictControl, DeveloperVelocity, FullCustody)

        fun fromWire(raw: String): PermissionPreset = when (raw) {
            StrictControl.wire -> StrictControl
            DeveloperVelocity.wire -> DeveloperVelocity
            FullCustody.wire -> FullCustody
            Custom.wire -> Custom
            else -> Unknown(raw)
        }
    }
}

/** Bounds what an owner-configured automation rule may do (Axis 1). */
sealed interface PermissionAutomationTier {
    val wire: String

    data object Draft : PermissionAutomationTier { override val wire: String = "draft" }
    data object RuleAllowlist : PermissionAutomationTier { override val wire: String = "rule_allowlist" }
    data object FullDelegation : PermissionAutomationTier { override val wire: String = "full_delegation" }
    data class Unknown(override val wire: String) : PermissionAutomationTier

    companion object {
        val ALL: List<PermissionAutomationTier> get() = listOf(Draft, RuleAllowlist, FullDelegation)
        fun fromWire(raw: String): PermissionAutomationTier = ALL.firstOrNull { it.wire == raw } ?: Unknown(raw)
    }
}

/** Bounds what an untrusted external input may do (Axis 1). */
sealed interface PermissionExternalTier {
    val wire: String

    data object Ignore : PermissionExternalTier { override val wire: String = "ignore" }
    data object ReadOnlyDraft : PermissionExternalTier { override val wire: String = "read_only_draft" }
    data object Allowlisted : PermissionExternalTier { override val wire: String = "allowlisted" }
    data object FullDelegation : PermissionExternalTier { override val wire: String = "full_delegation" }
    data class Unknown(override val wire: String) : PermissionExternalTier

    companion object {
        val ALL: List<PermissionExternalTier> get() = listOf(Ignore, ReadOnlyDraft, Allowlisted, FullDelegation)
        fun fromWire(raw: String): PermissionExternalTier = ALL.firstOrNull { it.wire == raw } ?: Unknown(raw)
    }
}

/** Track 1's three-tier workspace and device authority. */
sealed interface PermissionWorkspaceTier {
    val wire: String

    data object AskEveryTime : PermissionWorkspaceTier { override val wire: String = "ask_every_time" }
    data object AutoEdit : PermissionWorkspaceTier { override val wire: String = "auto_edit" }
    data object FullAccess : PermissionWorkspaceTier { override val wire: String = "full_access" }
    data class Unknown(override val wire: String) : PermissionWorkspaceTier

    companion object {
        val ALL: List<PermissionWorkspaceTier> get() = listOf(AskEveryTime, AutoEdit, FullAccess)
        fun fromWire(raw: String): PermissionWorkspaceTier = ALL.firstOrNull { it.wire == raw } ?: Unknown(raw)
    }
}

/** Track 2's uniform four-tier personal authority. */
sealed interface PermissionPersonalTier {
    val wire: String

    data object Disabled : PermissionPersonalTier { override val wire: String = "disabled" }
    data object AskEveryTime : PermissionPersonalTier { override val wire: String = "ask_every_time" }
    data object AutoWithinScope : PermissionPersonalTier { override val wire: String = "auto_within_scope" }
    data object FullDelegation : PermissionPersonalTier { override val wire: String = "full_delegation" }
    data class Unknown(override val wire: String) : PermissionPersonalTier

    companion object {
        val ALL: List<PermissionPersonalTier> get() = listOf(Disabled, AskEveryTime, AutoWithinScope, FullDelegation)
        fun fromWire(raw: String): PermissionPersonalTier = ALL.firstOrNull { it.wire == raw } ?: Unknown(raw)
    }
}

/** Track 3's uniform four-tier credential authority. */
sealed interface PermissionCredentialTier {
    val wire: String

    data object Disabled : PermissionCredentialTier { override val wire: String = "disabled" }
    data object OwnerIsolatedOnly : PermissionCredentialTier { override val wire: String = "owner_isolated_only" }
    data object ManagedVaultAutoFill : PermissionCredentialTier { override val wire: String = "managed_vault_auto_fill" }
    data object FullDelegation : PermissionCredentialTier { override val wire: String = "full_delegation" }
    data class Unknown(override val wire: String) : PermissionCredentialTier

    companion object {
        val ALL: List<PermissionCredentialTier> get() = listOf(Disabled, OwnerIsolatedOnly, ManagedVaultAutoFill, FullDelegation)
        fun fromWire(raw: String): PermissionCredentialTier = ALL.firstOrNull { it.wire == raw } ?: Unknown(raw)
    }
}

/** Where a projected 3+1 policy came from. */
sealed interface PermissionMigrationSource {
    val wire: String

    data object ExplicitPolicy : PermissionMigrationSource { override val wire: String = "explicit_policy" }
    data object LegacyMigration : PermissionMigrationSource { override val wire: String = "legacy_migration" }
    data object LegacyMixed : PermissionMigrationSource { override val wire: String = "legacy_mixed" }
    data object InvalidStoredPolicy : PermissionMigrationSource { override val wire: String = "invalid_stored_policy" }
    data class Unknown(override val wire: String) : PermissionMigrationSource

    companion object {
        fun fromWire(raw: String): PermissionMigrationSource = when (raw) {
            ExplicitPolicy.wire -> ExplicitPolicy
            LegacyMigration.wire -> LegacyMigration
            LegacyMixed.wire -> LegacyMixed
            InvalidStoredPolicy.wire -> InvalidStoredPolicy
            else -> Unknown(raw)
        }
    }
}

/** One independent Track 2 personal domain. */
enum class PermissionPersonalDomain(val wire: String) {
    MoneySpending("money_spending"),
    HealthPrivacy("health_privacy"),
    SpeakingAsOwner("speaking_as_owner");

    fun policyIn(policy: PermissionPolicy): PermissionPersonalDomainPolicy = when (this) {
        MoneySpending -> policy.personal.moneySpending
        HealthPrivacy -> policy.personal.healthPrivacy
        SpeakingAsOwner -> policy.personal.speakingAsOwner
    }

    fun withTier(policy: PermissionPolicy, tier: PermissionPersonalTier): PermissionPolicy = when (this) {
        MoneySpending -> policy.copy(personal = policy.personal.copy(moneySpending = policy.personal.moneySpending.copy(tier = tier)))
        HealthPrivacy -> policy.copy(personal = policy.personal.copy(healthPrivacy = policy.personal.healthPrivacy.copy(tier = tier)))
        SpeakingAsOwner -> policy.copy(personal = policy.personal.copy(speakingAsOwner = policy.personal.speakingAsOwner.copy(tier = tier)))
    }

    companion object {
        val ALL: List<PermissionPersonalDomain> get() = listOf(MoneySpending, HealthPrivacy, SpeakingAsOwner)
    }
}

/** One independent Track 3 credentials and sovereignty domain. */
enum class PermissionCredentialDomain(val wire: String) {
    PasswordsLogin("passwords_login"),
    SecondFactor("second_factor"),
    DevicePhysicalLock("device_physical_lock"),
    PolicySettingsMutation("policy_settings_mutation");

    fun policyIn(policy: PermissionPolicy): PermissionCredentialDomainPolicy = when (this) {
        PasswordsLogin -> policy.credentials.passwordsLogin
        SecondFactor -> policy.credentials.secondFactor
        DevicePhysicalLock -> policy.credentials.devicePhysicalLock
        PolicySettingsMutation -> policy.credentials.policySettingsMutation
    }

    fun withTier(policy: PermissionPolicy, tier: PermissionCredentialTier): PermissionPolicy = when (this) {
        PasswordsLogin -> policy.copy(credentials = policy.credentials.copy(passwordsLogin = policy.credentials.passwordsLogin.copy(tier = tier)))
        SecondFactor -> policy.copy(credentials = policy.credentials.copy(secondFactor = policy.credentials.secondFactor.copy(tier = tier)))
        DevicePhysicalLock -> policy.copy(credentials = policy.credentials.copy(devicePhysicalLock = policy.credentials.devicePhysicalLock.copy(tier = tier)))
        PolicySettingsMutation -> policy.copy(credentials = policy.credentials.copy(policySettingsMutation = policy.credentials.policySettingsMutation.copy(tier = tier)))
    }

    companion object {
        val ALL: List<PermissionCredentialDomain> get() = listOf(
            PasswordsLogin, SecondFactor, DevicePhysicalLock, PolicySettingsMutation,
        )
    }
}

/** One explicit automation allowlist: a declared source, the actions it may run, and the targets it may reach. */
data class PermissionAutomationRule(
    val id: String,
    val source: String,
    val allowedActions: List<String> = emptyList(),
    val targetAllowlist: List<String> = emptyList(),
    /** Unknown members from a newer server, kept so a round trip never erases them. */
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** Axis 1's configuration. */
data class PermissionTriggerPolicy(
    val automationTier: PermissionAutomationTier,
    val externalTier: PermissionExternalTier,
    val automationRules: List<PermissionAutomationRule> = emptyList(),
    val externalAllowedActions: List<String> = emptyList(),
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** Track 1's configuration. `confirmHighRiskChanges` may be off only under Full access. */
data class PermissionWorkspacePolicy(
    val tier: PermissionWorkspaceTier,
    val confirmHighRiskChanges: Boolean,
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** Bounds one auto-within-scope personal domain. Amounts are in minor currency units. */
data class PermissionScopeLimits(
    val perTransactionCapCents: Long? = null,
    val dailyCapCents: Long? = null,
    val allowedMerchants: List<String> = emptyList(),
    val allowedChannels: List<String> = emptyList(),
    val allowedRecipients: List<String> = emptyList(),
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** One Track 2 sub-domain's tier and scope. */
data class PermissionPersonalDomainPolicy(
    val tier: PermissionPersonalTier,
    val scope: PermissionScopeLimits = PermissionScopeLimits(),
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** The three independent Track 2 sub-domains. */
data class PermissionPersonalPolicies(
    val moneySpending: PermissionPersonalDomainPolicy,
    val healthPrivacy: PermissionPersonalDomainPolicy,
    val speakingAsOwner: PermissionPersonalDomainPolicy,
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** One Track 3 sub-domain's tier and allowed vault targets. */
data class PermissionCredentialDomainPolicy(
    val tier: PermissionCredentialTier,
    val allowedVaultTargets: List<String> = emptyList(),
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** The four independent Track 3 sub-domains. */
data class PermissionCredentialPolicies(
    val passwordsLogin: PermissionCredentialDomainPolicy,
    val secondFactor: PermissionCredentialDomainPolicy,
    val devicePhysicalLock: PermissionCredentialDomainPolicy,
    val policySettingsMutation: PermissionCredentialDomainPolicy,
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** The complete canonical 3+1 permission policy. [extra] holds unknown top-level members from a newer server. */
data class PermissionPolicy(
    val trigger: PermissionTriggerPolicy,
    val workspace: PermissionWorkspacePolicy,
    val personal: PermissionPersonalPolicies,
    val credentials: PermissionCredentialPolicies,
    val extra: Map<String, JsonElement> = emptyMap(),
)

/** One canonical 3+1 policy and the preset it matches, flattened as the server projects it. */
data class PermissionPolicyProjection(
    val preset: PermissionPreset,
    val policy: PermissionPolicy,
)

/** Migration state projected beside the 3+1 policy on `/api/v1/assistant` and `/api/v1/model-config`. */
data class PermissionMigrationView(
    val source: PermissionMigrationSource,
    val legacyMixed: Boolean,
    val reconciliationRequired: Boolean,
) {
    val notice: PermissionMigrationNotice get() = permissionMigrationNotice(this)
    val needsAttention: Boolean get() = notice != PermissionMigrationNotice.None
}

/**
 * Plain-language kind of migration notice the Permissions home shows; raw server diagnostics are never shown.
 * The server owns the needs-user state: a clean legacy projection (`source=legacy_migration`,
 * `legacy_mixed=false`, `reconciliation_required=false`) needs no banner, so only a migration that the
 * server marks as needing reconciliation (or as mixed) produces a notice.
 */
enum class PermissionMigrationNotice { None, LegacyMigration, LegacyMixed, ReconciliationRequired, InvalidStoredPolicy }

/** The migration notice for [migration]; null and clean projections need no notice. */
fun permissionMigrationNotice(migration: PermissionMigrationView?): PermissionMigrationNotice {
    if (migration == null) return PermissionMigrationNotice.None
    if (!migration.reconciliationRequired && !migration.legacyMixed) return PermissionMigrationNotice.None
    return when {
        migration.source == PermissionMigrationSource.InvalidStoredPolicy -> PermissionMigrationNotice.InvalidStoredPolicy
        migration.legacyMixed || migration.source == PermissionMigrationSource.LegacyMixed -> PermissionMigrationNotice.LegacyMixed
        migration.source == PermissionMigrationSource.LegacyMigration -> PermissionMigrationNotice.LegacyMigration
        else -> PermissionMigrationNotice.ReconciliationRequired
    }
}

/** One write to the canonical 3+1 policy: a preset, or a complete policy document. */
sealed interface PermissionPolicyWrite {
    val json: JsonObject

    data class Preset(val preset: PermissionPreset) : PermissionPolicyWrite {
        init {
            require(preset.selectable) { "A preset write must be one of the three selectable presets" }
        }

        override val json: JsonObject get() = buildJsonObject { put("preset", preset.wire) }
    }

    /**
     * A complete policy document: every block and domain, so the server replaces the stored policy
     * instead of merging stale members. Unknown members from a newer server travel back unchanged.
     */
    data class Document(val policy: PermissionPolicy) : PermissionPolicyWrite {
        override val json: JsonObject get() = policy.toJsonObject()
    }
}

/**
 * Decodes one `permission_policy` write payload: a selectable preset object (`{"preset":"..."}`)
 * or a complete policy document. The preset and document forms are mutually exclusive, so a payload
 * mixing `preset` with blocks, naming a non-selectable or unknown preset, or missing any required
 * block decodes to null instead of producing a malformed write.
 */
fun decodePermissionPolicyWrite(element: JsonElement?): PermissionPolicyWrite? {
    val root = element as? JsonObject ?: return null
    if ("preset" in root) {
        if (root.size != 1) return null
        val raw = (root["preset"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
        val preset = PermissionPreset.fromWire(raw)
        return if (preset.selectable) PermissionPolicyWrite.Preset(preset) else null
    }
    val policy = decodePermissionPolicyDocument(root) ?: return null
    return PermissionPolicyWrite.Document(policy)
}

/** The safe zero-setup policy the server's `DefaultPolicy` projects (matches none of the three presets). */
fun defaultPermissionPolicy(): PermissionPolicy = PermissionPolicy(
    trigger = PermissionTriggerPolicy(
        automationTier = PermissionAutomationTier.RuleAllowlist,
        externalTier = PermissionExternalTier.ReadOnlyDraft,
    ),
    workspace = PermissionWorkspacePolicy(
        tier = PermissionWorkspaceTier.AskEveryTime,
        confirmHighRiskChanges = true,
    ),
    personal = PermissionPersonalPolicies(
        moneySpending = PermissionPersonalDomainPolicy(PermissionPersonalTier.AskEveryTime),
        healthPrivacy = PermissionPersonalDomainPolicy(PermissionPersonalTier.AskEveryTime),
        speakingAsOwner = PermissionPersonalDomainPolicy(PermissionPersonalTier.AskEveryTime),
    ),
    credentials = PermissionCredentialPolicies(
        passwordsLogin = PermissionCredentialDomainPolicy(PermissionCredentialTier.OwnerIsolatedOnly),
        secondFactor = PermissionCredentialDomainPolicy(PermissionCredentialTier.OwnerIsolatedOnly),
        devicePhysicalLock = PermissionCredentialDomainPolicy(PermissionCredentialTier.OwnerIsolatedOnly),
        policySettingsMutation = PermissionCredentialDomainPolicy(PermissionCredentialTier.OwnerIsolatedOnly),
    ),
)

/**
 * The policy a selectable preset stands for, matching the server's `permissionmodel/presets.go`.
 * Used only to preview an unsaved draft; the server echo remains authoritative. Null for non-selectable tokens.
 */
fun permissionPresetPolicy(preset: PermissionPreset): PermissionPolicy? = when (preset) {
    PermissionPreset.StrictControl -> defaultPermissionPolicy().let {
        it.copy(trigger = it.trigger.copy(
            automationTier = PermissionAutomationTier.Draft,
            externalTier = PermissionExternalTier.Ignore,
        ))
    }
    PermissionPreset.DeveloperVelocity -> defaultPermissionPolicy().let {
        it.copy(workspace = it.workspace.copy(
            tier = PermissionWorkspaceTier.FullAccess,
            confirmHighRiskChanges = true,
        ))
    }
    PermissionPreset.FullCustody -> PermissionPolicy(
        trigger = PermissionTriggerPolicy(
            automationTier = PermissionAutomationTier.FullDelegation,
            externalTier = PermissionExternalTier.FullDelegation,
        ),
        workspace = PermissionWorkspacePolicy(
            tier = PermissionWorkspaceTier.FullAccess,
            confirmHighRiskChanges = false,
        ),
        personal = PermissionPersonalPolicies(
            moneySpending = PermissionPersonalDomainPolicy(PermissionPersonalTier.FullDelegation),
            healthPrivacy = PermissionPersonalDomainPolicy(PermissionPersonalTier.FullDelegation),
            speakingAsOwner = PermissionPersonalDomainPolicy(PermissionPersonalTier.FullDelegation),
        ),
        credentials = PermissionCredentialPolicies(
            passwordsLogin = PermissionCredentialDomainPolicy(PermissionCredentialTier.FullDelegation),
            secondFactor = PermissionCredentialDomainPolicy(PermissionCredentialTier.FullDelegation),
            devicePhysicalLock = PermissionCredentialDomainPolicy(PermissionCredentialTier.FullDelegation),
            policySettingsMutation = PermissionCredentialDomainPolicy(PermissionCredentialTier.FullDelegation),
        ),
    )
    else -> null
}

/** The preset [policy] equals, or [PermissionPreset.Custom] when none matches (unknown members ignored). */
fun permissionMatchingPreset(policy: PermissionPolicy): PermissionPreset {
    val stripped = policy.withoutExtras()
    return PermissionPreset.SELECTABLE.firstOrNull { permissionPresetPolicy(it) == stripped } ?: PermissionPreset.Custom
}

// ---------------------------------------------------------------------------------------------------------------
// Encoding
// ---------------------------------------------------------------------------------------------------------------

private val TOP_LEVEL_KEYS = setOf("preset", "trigger", "workspace", "personal", "credentials")
private val TRIGGER_KEYS = setOf("automation_tier", "external_tier", "automation_rules", "external_allowed_actions")
private val RULE_KEYS = setOf("id", "source", "allowed_actions", "target_allowlist")
private val WORKSPACE_KEYS = setOf("tier", "confirm_high_risk_changes")
private val SCOPE_KEYS = setOf("per_transaction_cap_cents", "daily_cap_cents", "allowed_merchants", "allowed_channels", "allowed_recipients")
private val PERSONAL_KEYS = setOf("money_spending", "health_privacy", "speaking_as_owner")
private val PERSONAL_DOMAIN_KEYS = setOf("tier", "scope")
private val CREDENTIAL_KEYS = setOf("passwords_login", "second_factor", "device_physical_lock", "policy_settings_mutation")
private val CREDENTIAL_DOMAIN_KEYS = setOf("tier", "allowed_vault_targets")

private fun JsonObjectBuilder.putExtra(extra: Map<String, JsonElement>) {
    for ((key, value) in extra) put(key, value)
}

/** Encodes the complete policy document (blocks only, no `preset`) for a full-document write. */
fun PermissionPolicy.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("trigger", trigger.toJsonObject())
    put("workspace", workspace.toJsonObject())
    put("personal", personal.toJsonObject())
    put("credentials", credentials.toJsonObject())
}

/** Encodes the projection as the server sends it: `preset` beside the four blocks and any unknown members. */
fun PermissionPolicyProjection.toJsonObject(): JsonObject = buildJsonObject {
    put("preset", preset.wire)
    putExtra(policy.extra)
    put("trigger", policy.trigger.toJsonObject())
    put("workspace", policy.workspace.toJsonObject())
    put("personal", policy.personal.toJsonObject())
    put("credentials", policy.credentials.toJsonObject())
}

/** Encodes the migration state with the members owners' clients read; server diagnostics are not re-sent. */
fun PermissionMigrationView.toJsonObject(): JsonObject = buildJsonObject {
    put("source", source.wire)
    put("legacy_mixed", legacyMixed)
    put("reconciliation_required", reconciliationRequired)
}

private fun PermissionTriggerPolicy.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("automation_tier", automationTier.wire)
    put("external_tier", externalTier.wire)
    if (automationRules.isNotEmpty()) {
        put("automation_rules", buildJsonArray { automationRules.forEach { add(it.toJsonObject()) } })
    }
    if (externalAllowedActions.isNotEmpty()) {
        put("external_allowed_actions", buildJsonArray { externalAllowedActions.forEach { add(JsonPrimitive(it)) } })
    }
}

private fun PermissionAutomationRule.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("id", id)
    put("source", source)
    if (allowedActions.isNotEmpty()) {
        put("allowed_actions", buildJsonArray { allowedActions.forEach { add(JsonPrimitive(it)) } })
    }
    if (targetAllowlist.isNotEmpty()) {
        put("target_allowlist", buildJsonArray { targetAllowlist.forEach { add(JsonPrimitive(it)) } })
    }
}

private fun PermissionWorkspacePolicy.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("tier", tier.wire)
    put("confirm_high_risk_changes", confirmHighRiskChanges)
}

private fun PermissionScopeLimits.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    perTransactionCapCents?.takeIf { it > 0 }?.let { put("per_transaction_cap_cents", it) }
    dailyCapCents?.takeIf { it > 0 }?.let { put("daily_cap_cents", it) }
    if (allowedMerchants.isNotEmpty()) put("allowed_merchants", buildJsonArray { allowedMerchants.forEach { add(JsonPrimitive(it)) } })
    if (allowedChannels.isNotEmpty()) put("allowed_channels", buildJsonArray { allowedChannels.forEach { add(JsonPrimitive(it)) } })
    if (allowedRecipients.isNotEmpty()) put("allowed_recipients", buildJsonArray { allowedRecipients.forEach { add(JsonPrimitive(it)) } })
}

private fun PermissionPersonalDomainPolicy.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("tier", tier.wire)
    // The server's full-document path requires every personal domain's scope object, even when empty.
    put("scope", scope.toJsonObject())
}

private fun PermissionPersonalPolicies.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("money_spending", moneySpending.toJsonObject())
    put("health_privacy", healthPrivacy.toJsonObject())
    put("speaking_as_owner", speakingAsOwner.toJsonObject())
}

private fun PermissionCredentialDomainPolicy.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("tier", tier.wire)
    if (allowedVaultTargets.isNotEmpty()) {
        put("allowed_vault_targets", buildJsonArray { allowedVaultTargets.forEach { add(JsonPrimitive(it)) } })
    }
}

private fun PermissionCredentialPolicies.toJsonObject(): JsonObject = buildJsonObject {
    putExtra(extra)
    put("passwords_login", passwordsLogin.toJsonObject())
    put("second_factor", secondFactor.toJsonObject())
    put("device_physical_lock", devicePhysicalLock.toJsonObject())
    put("policy_settings_mutation", policySettingsMutation.toJsonObject())
}

// ---------------------------------------------------------------------------------------------------------------
// Decoding
// ---------------------------------------------------------------------------------------------------------------

private class PermissionPolicyDecodeFailure : Exception()

private fun failDecode(): Nothing = throw PermissionPolicyDecodeFailure()

private fun JsonObject.requireString(key: String): String {
    val primitive = this[key] as? JsonPrimitive ?: failDecode()
    if (!primitive.isString) failDecode()
    return primitive.content
}

private fun JsonObject.requireBool(key: String): Boolean {
    val primitive = this[key] as? JsonPrimitive ?: failDecode()
    if (primitive.isString) failDecode()
    return primitive.booleanOrNull ?: failDecode()
}

private fun JsonObject.requireObject(key: String): JsonObject = this[key] as? JsonObject ?: failDecode()

private fun JsonObject.optionalObject(key: String): JsonObject? {
    val element = this[key] ?: return null
    if (element is JsonNull) return null
    return element as? JsonObject ?: failDecode()
}

private fun JsonObject.optionalStringList(key: String): List<String> {
    val element = this[key] ?: return emptyList()
    if (element is JsonNull) return emptyList()
    val array = element as? JsonArray ?: failDecode()
    val out = ArrayList<String>(array.size)
    for (item in array) {
        val primitive = item as? JsonPrimitive ?: failDecode()
        if (!primitive.isString) failDecode()
        out += primitive.content
    }
    return out
}

private fun JsonObject.optionalCap(key: String): Long? {
    val element = this[key] ?: return null
    if (element is JsonNull) return null
    val primitive = element as? JsonPrimitive ?: failDecode()
    if (primitive.isString) failDecode()
    val value = primitive.longOrNull ?: failDecode()
    if (value < 0) failDecode()
    return value.takeIf { it > 0 }
}

private fun JsonObject.extraOf(known: Set<String>): Map<String, JsonElement> {
    var out: LinkedHashMap<String, JsonElement>? = null
    for ((key, value) in this) {
        if (key !in known) {
            if (out == null) out = LinkedHashMap()
            out[key] = value
        }
    }
    return out ?: emptyMap()
}

/**
 * Decodes the server's `permission_policy` projection. Returns null when the value is absent, not an
 * object, or missing/mistyping a required member so callers fall back to their legacy behavior
 * instead of inventing a policy. Unknown members and unknown tokens from a newer server are kept.
 */
fun decodePermissionPolicyProjection(element: JsonElement?): PermissionPolicyProjection? {
    val root = element as? JsonObject ?: return null
    return try {
        val presetRaw = root.requireString("preset")
        if (presetRaw.isBlank()) return null
        PermissionPolicyProjection(PermissionPreset.fromWire(presetRaw), decodePolicyBlocks(root))
    } catch (_: PermissionPolicyDecodeFailure) {
        null
    }
}

/** Decodes a complete policy document (blocks only, no `preset`). Returns null on malformed input. */
fun decodePermissionPolicyDocument(element: JsonElement?): PermissionPolicy? {
    val root = element as? JsonObject ?: return null
    return try {
        decodePolicyBlocks(root)
    } catch (_: PermissionPolicyDecodeFailure) {
        null
    }
}

private fun decodePolicyBlocks(root: JsonObject): PermissionPolicy {
    val trigger = decodeTrigger(root.requireObject("trigger"))
    val workspace = decodeWorkspace(root.requireObject("workspace"))
    val personal = decodePersonal(root.requireObject("personal"))
    val credentials = decodeCredentials(root.requireObject("credentials"))
    return PermissionPolicy(trigger, workspace, personal, credentials, root.extraOf(TOP_LEVEL_KEYS))
}

private fun decodeTrigger(obj: JsonObject): PermissionTriggerPolicy {
    val automation = PermissionAutomationTier.fromWire(obj.requireString("automation_tier"))
    val external = PermissionExternalTier.fromWire(obj.requireString("external_tier"))
    val rulesElement = obj["automation_rules"]
    val rules = when {
        rulesElement == null || rulesElement is JsonNull -> emptyList()
        else -> {
            val array = rulesElement as? JsonArray ?: failDecode()
            array.map { item -> decodeRule(item as? JsonObject ?: failDecode()) }
        }
    }
    return PermissionTriggerPolicy(
        automationTier = automation,
        externalTier = external,
        automationRules = rules,
        externalAllowedActions = obj.optionalStringList("external_allowed_actions"),
        extra = obj.extraOf(TRIGGER_KEYS),
    )
}

private fun decodeRule(obj: JsonObject): PermissionAutomationRule = PermissionAutomationRule(
    id = obj.requireString("id"),
    source = obj.requireString("source"),
    allowedActions = obj.optionalStringList("allowed_actions"),
    targetAllowlist = obj.optionalStringList("target_allowlist"),
    extra = obj.extraOf(RULE_KEYS),
)

private fun decodeWorkspace(obj: JsonObject): PermissionWorkspacePolicy = PermissionWorkspacePolicy(
    tier = PermissionWorkspaceTier.fromWire(obj.requireString("tier")),
    confirmHighRiskChanges = obj.requireBool("confirm_high_risk_changes"),
    extra = obj.extraOf(WORKSPACE_KEYS),
)

private fun decodePersonal(obj: JsonObject): PermissionPersonalPolicies = PermissionPersonalPolicies(
    moneySpending = decodePersonalDomain(obj.requireObject("money_spending")),
    healthPrivacy = decodePersonalDomain(obj.requireObject("health_privacy")),
    speakingAsOwner = decodePersonalDomain(obj.requireObject("speaking_as_owner")),
    extra = obj.extraOf(PERSONAL_KEYS),
)

private fun decodePersonalDomain(obj: JsonObject): PermissionPersonalDomainPolicy = PermissionPersonalDomainPolicy(
    tier = PermissionPersonalTier.fromWire(obj.requireString("tier")),
    scope = obj.optionalObject("scope")?.let(::decodeScope) ?: PermissionScopeLimits(),
    extra = obj.extraOf(PERSONAL_DOMAIN_KEYS),
)

private fun decodeScope(obj: JsonObject): PermissionScopeLimits = PermissionScopeLimits(
    perTransactionCapCents = obj.optionalCap("per_transaction_cap_cents"),
    dailyCapCents = obj.optionalCap("daily_cap_cents"),
    allowedMerchants = obj.optionalStringList("allowed_merchants"),
    allowedChannels = obj.optionalStringList("allowed_channels"),
    allowedRecipients = obj.optionalStringList("allowed_recipients"),
    extra = obj.extraOf(SCOPE_KEYS),
)

private fun decodeCredentials(obj: JsonObject): PermissionCredentialPolicies = PermissionCredentialPolicies(
    passwordsLogin = decodeCredentialDomain(obj.requireObject("passwords_login")),
    secondFactor = decodeCredentialDomain(obj.requireObject("second_factor")),
    devicePhysicalLock = decodeCredentialDomain(obj.requireObject("device_physical_lock")),
    policySettingsMutation = decodeCredentialDomain(obj.requireObject("policy_settings_mutation")),
    extra = obj.extraOf(CREDENTIAL_KEYS),
)

private fun decodeCredentialDomain(obj: JsonObject): PermissionCredentialDomainPolicy = PermissionCredentialDomainPolicy(
    tier = PermissionCredentialTier.fromWire(obj.requireString("tier")),
    allowedVaultTargets = obj.optionalStringList("allowed_vault_targets"),
    extra = obj.extraOf(CREDENTIAL_DOMAIN_KEYS),
)

/**
 * Decodes the server's `permission_migration` view. Returns null when absent or malformed. Server
 * diagnostics (`reasons`, `warnings`) carry internal field names and are deliberately not retained.
 */
fun decodePermissionMigrationView(element: JsonElement?): PermissionMigrationView? {
    val root = element as? JsonObject ?: return null
    return try {
        PermissionMigrationView(
            source = PermissionMigrationSource.fromWire(root.requireString("source")),
            legacyMixed = root.requireBool("legacy_mixed"),
            reconciliationRequired = root.requireBool("reconciliation_required"),
        )
    } catch (_: PermissionPolicyDecodeFailure) {
        null
    }
}

/** Strips unknown members from every block so a policy compares equal to a preset preview. */
fun PermissionPolicy.withoutExtras(): PermissionPolicy = PermissionPolicy(
    trigger = trigger.copy(
        automationRules = trigger.automationRules.map { it.copy(extra = emptyMap()) },
        extra = emptyMap(),
    ),
    workspace = workspace.copy(extra = emptyMap()),
    personal = personal.copy(
        moneySpending = personal.moneySpending.copy(scope = personal.moneySpending.scope.copy(extra = emptyMap()), extra = emptyMap()),
        healthPrivacy = personal.healthPrivacy.copy(scope = personal.healthPrivacy.scope.copy(extra = emptyMap()), extra = emptyMap()),
        speakingAsOwner = personal.speakingAsOwner.copy(scope = personal.speakingAsOwner.scope.copy(extra = emptyMap()), extra = emptyMap()),
        extra = emptyMap(),
    ),
    credentials = credentials.copy(
        passwordsLogin = credentials.passwordsLogin.copy(extra = emptyMap()),
        secondFactor = credentials.secondFactor.copy(extra = emptyMap()),
        devicePhysicalLock = credentials.devicePhysicalLock.copy(extra = emptyMap()),
        policySettingsMutation = credentials.policySettingsMutation.copy(extra = emptyMap()),
        extra = emptyMap(),
    ),
    extra = emptyMap(),
)

// ---------------------------------------------------------------------------------------------------------------
// Conservative escalation check (mirror of server PermissionPolicyEscalates)
// ---------------------------------------------------------------------------------------------------------------

private fun workspaceRank(tier: PermissionWorkspaceTier): Int = when (tier) {
    PermissionWorkspaceTier.AutoEdit -> 1
    PermissionWorkspaceTier.FullAccess -> 2
    else -> 0
}

private fun automationRank(tier: PermissionAutomationTier): Int = when (tier) {
    PermissionAutomationTier.RuleAllowlist -> 1
    PermissionAutomationTier.FullDelegation -> 2
    else -> 0
}

private fun externalRank(tier: PermissionExternalTier): Int = when (tier) {
    PermissionExternalTier.ReadOnlyDraft -> 1
    PermissionExternalTier.Allowlisted -> 2
    PermissionExternalTier.FullDelegation -> 3
    else -> 0
}

private fun personalRank(tier: PermissionPersonalTier): Int = when (tier) {
    PermissionPersonalTier.AskEveryTime -> 1
    PermissionPersonalTier.AutoWithinScope -> 2
    PermissionPersonalTier.FullDelegation -> 3
    else -> 0
}

private fun credentialRank(tier: PermissionCredentialTier): Int = when (tier) {
    PermissionCredentialTier.OwnerIsolatedOnly -> 1
    PermissionCredentialTier.ManagedVaultAutoFill -> 2
    PermissionCredentialTier.FullDelegation -> 3
    else -> 0
}

private fun addsStrings(current: List<String>, next: List<String>): Boolean = next.any { it !in current }

private fun addsRules(current: List<PermissionAutomationRule>, next: List<PermissionAutomationRule>): Boolean =
    next.any { candidate ->
        current.none { existing ->
            candidate.id == existing.id && candidate.source == existing.source &&
                candidate.allowedActions == existing.allowedActions &&
                candidate.targetAllowlist == existing.targetAllowlist
        }
    }

private fun capAcceptance(scope: PermissionScopeLimits): Int {
    val per = scope.perTransactionCapCents ?: 0L
    val daily = scope.dailyCapCents ?: 0L
    return when {
        per > 0 && daily > 0 -> CAP_POSITIVE
        per <= 0 && daily <= 0 -> CAP_ZERO
        else -> CAP_REJECT
    }
}

private const val CAP_REJECT = 0
private const val CAP_ZERO = 1
private const val CAP_POSITIVE = 2

private fun capsWiden(current: PermissionScopeLimits, next: PermissionScopeLimits): Boolean {
    return when (capAcceptance(current)) {
        CAP_REJECT -> capAcceptance(next) != CAP_REJECT
        CAP_ZERO -> capAcceptance(next) == CAP_POSITIVE
        else -> {
            if (capAcceptance(next) != CAP_POSITIVE) return false
            (next.perTransactionCapCents ?: 0L) > (current.perTransactionCapCents ?: 0L) ||
                (next.dailyCapCents ?: 0L) > (current.dailyCapCents ?: 0L)
        }
    }
}

private fun allowlistWidens(sub: PermissionPersonalDomain, current: PermissionScopeLimits, next: PermissionScopeLimits): Boolean {
    val dims: List<Pair<List<String>, List<String>>> = when (sub) {
        PermissionPersonalDomain.MoneySpending -> listOf(
            current.allowedMerchants to next.allowedMerchants,
            current.allowedRecipients to next.allowedRecipients,
        )
        PermissionPersonalDomain.HealthPrivacy, PermissionPersonalDomain.SpeakingAsOwner -> listOf(
            current.allowedChannels to next.allowedChannels,
            current.allowedRecipients to next.allowedRecipients,
        )
    }
    val otherConfiguredNext = dims.any { it.second.isNotEmpty() }
    for ((cur, nxt) in dims) {
        if (addsStrings(cur, nxt)) return true
        if (cur.isNotEmpty() && nxt.isEmpty() && otherConfiguredNext) return true
    }
    return false
}

private fun personalEscalates(
    sub: PermissionPersonalDomain,
    current: PermissionPersonalDomainPolicy,
    next: PermissionPersonalDomainPolicy,
): Boolean {
    if (personalRank(next.tier) > personalRank(current.tier)) return true
    if (next.tier != PermissionPersonalTier.AutoWithinScope || current.tier != PermissionPersonalTier.AutoWithinScope) return false
    if (sub == PermissionPersonalDomain.MoneySpending && capsWiden(current.scope, next.scope)) return true
    return allowlistWidens(sub, current.scope, next.scope)
}

private fun credentialEscalates(current: PermissionCredentialDomainPolicy, next: PermissionCredentialDomainPolicy): Boolean {
    if (credentialRank(next.tier) > credentialRank(current.tier)) return true
    if (next.tier != PermissionCredentialTier.ManagedVaultAutoFill || current.tier != PermissionCredentialTier.ManagedVaultAutoFill) return false
    return addsStrings(current.allowedVaultTargets, next.allowedVaultTargets)
}

/**
 * Whether [next] grants any authority beyond [current]. Conservative: widening a scope allowlist,
 * adding a cap, adding or changing an automation rule, or lowering a tier never passes as a downgrade.
 * Mirrors the server's `PermissionPolicyEscalates`; the server stays authoritative and can still ask.
 */
fun permissionPolicyEscalates(current: PermissionPolicy, next: PermissionPolicy): Boolean {
    if (workspaceRank(next.workspace.tier) > workspaceRank(current.workspace.tier)) return true
    if (current.workspace.confirmHighRiskChanges && !next.workspace.confirmHighRiskChanges) return true
    if (automationRank(next.trigger.automationTier) > automationRank(current.trigger.automationTier)) return true
    if (externalRank(next.trigger.externalTier) > externalRank(current.trigger.externalTier)) return true
    if (addsStrings(current.trigger.externalAllowedActions, next.trigger.externalAllowedActions)) return true
    if (addsRules(current.trigger.automationRules, next.trigger.automationRules)) return true
    if (personalEscalates(PermissionPersonalDomain.MoneySpending, current.personal.moneySpending, next.personal.moneySpending) ||
        personalEscalates(PermissionPersonalDomain.HealthPrivacy, current.personal.healthPrivacy, next.personal.healthPrivacy) ||
        personalEscalates(PermissionPersonalDomain.SpeakingAsOwner, current.personal.speakingAsOwner, next.personal.speakingAsOwner)
    ) return true
    return credentialEscalates(current.credentials.passwordsLogin, next.credentials.passwordsLogin) ||
        credentialEscalates(current.credentials.secondFactor, next.credentials.secondFactor) ||
        credentialEscalates(current.credentials.devicePhysicalLock, next.credentials.devicePhysicalLock) ||
        credentialEscalates(current.credentials.policySettingsMutation, next.credentials.policySettingsMutation)
}

/** Whether this policy grants more authority than [current]. */
fun PermissionPolicy.grantsMoreThan(current: PermissionPolicy): Boolean = permissionPolicyEscalates(current, this)

// ---------------------------------------------------------------------------------------------------------------
// Derived read-only summaries
// ---------------------------------------------------------------------------------------------------------------

/**
 * One personal domain's enforced scope limits, filtered strictly to the dimensions the server
 * evaluator reads for that domain (`server/internal/permissionmodel/evaluate.go` `scopeWithin`):
 * money uses caps, merchants and recipients; health and speaking use channels and recipients.
 * Dimensions the evaluator ignores for a domain are never shown for it.
 */
data class PermissionScopeSummary(
    val perTransactionCapCents: Long? = null,
    val dailyCapCents: Long? = null,
    val allowedMerchants: List<String> = emptyList(),
    val allowedChannels: List<String> = emptyList(),
    val allowedRecipients: List<String> = emptyList(),
) {
    val isEmpty: Boolean
        get() = perTransactionCapCents == null && dailyCapCents == null &&
            allowedMerchants.isEmpty() && allowedChannels.isEmpty() && allowedRecipients.isEmpty()
}

/** The scope limits [domain] actually enforces, never the dimensions the server evaluator ignores. */
fun PermissionPersonalDomain.scopeSummary(scope: PermissionScopeLimits): PermissionScopeSummary = when (this) {
    PermissionPersonalDomain.MoneySpending -> PermissionScopeSummary(
        perTransactionCapCents = scope.perTransactionCapCents,
        dailyCapCents = scope.dailyCapCents,
        allowedMerchants = scope.allowedMerchants,
        allowedRecipients = scope.allowedRecipients,
    )
    PermissionPersonalDomain.HealthPrivacy, PermissionPersonalDomain.SpeakingAsOwner -> PermissionScopeSummary(
        allowedChannels = scope.allowedChannels,
        allowedRecipients = scope.allowedRecipients,
    )
}

/**
 * Read-only Automation view state derived directly from the server's 3+1 projection and migration
 * state. Automation never writes a policy of its own: it shows what Permissions already decided and
 * links to the Permissions home. Older hubs without a 3+1 projection fall back to their server-reported
 * legacy orchestration value.
 */
data class PermissionAutomationSummary(
    val preset: PermissionPreset?,
    val automationTier: PermissionAutomationTier?,
    val externalTier: PermissionExternalTier?,
    val automationRules: List<PermissionAutomationRule> = emptyList(),
    val externalAllowedActions: List<String> = emptyList(),
    val legacyOrchestration: String? = null,
    val migrationNotice: PermissionMigrationNotice = PermissionMigrationNotice.None,
) {
    /** Automation is a read-only projection: it offers no write control of its own. */
    val isReadOnly: Boolean get() = true
    val hasPolicy: Boolean get() = preset != null

    companion object {
        fun of(
            projection: PermissionPolicyProjection?,
            migration: PermissionMigrationView?,
            legacyOrchestrationPolicy: String?,
        ): PermissionAutomationSummary {
            val notice = permissionMigrationNotice(migration)
            if (projection != null) {
                return PermissionAutomationSummary(
                    preset = projection.preset,
                    automationTier = projection.policy.trigger.automationTier,
                    externalTier = projection.policy.trigger.externalTier,
                    automationRules = projection.policy.trigger.automationRules,
                    externalAllowedActions = projection.policy.trigger.externalAllowedActions,
                    migrationNotice = notice,
                )
            }
            return PermissionAutomationSummary(
                preset = null,
                automationTier = null,
                externalTier = null,
                legacyOrchestration = legacyOrchestrationPolicy?.trim()?.takeIf { it.isNotEmpty() },
                migrationNotice = notice,
            )
        }
    }
}

/**
 * Decodes `permission_policy` on the assistant and model-config wire. Any malformed payload decodes to
 * null (the field's default) so an older or unexpected hub never breaks the rest of the config read.
 */
object PermissionPolicyProjectionSerializer : KSerializer<PermissionPolicyProjection?> {
    override val descriptor: SerialDescriptor = JsonElement.serializer().descriptor.nullable

    override fun deserialize(decoder: Decoder): PermissionPolicyProjection? {
        val input = decoder as? JsonDecoder ?: return null
        val element = try {
            input.decodeJsonElement()
        } catch (_: Throwable) {
            return null
        }
        return decodePermissionPolicyProjection(element)
    }

    override fun serialize(encoder: Encoder, value: PermissionPolicyProjection?) {
        val output = encoder as? JsonEncoder ?: return
        output.encodeJsonElement(value?.toJsonObject() ?: JsonNull)
    }
}

/** Decodes `permission_migration` on the assistant and model-config wire; malformed input decodes to null. */
object PermissionMigrationViewSerializer : KSerializer<PermissionMigrationView?> {
    override val descriptor: SerialDescriptor = JsonElement.serializer().descriptor.nullable

    override fun deserialize(decoder: Decoder): PermissionMigrationView? {
        val input = decoder as? JsonDecoder ?: return null
        val element = try {
            input.decodeJsonElement()
        } catch (_: Throwable) {
            return null
        }
        return decodePermissionMigrationView(element)
    }

    override fun serialize(encoder: Encoder, value: PermissionMigrationView?) {
        val output = encoder as? JsonEncoder ?: return
        output.encodeJsonElement(value?.toJsonObject() ?: JsonNull)
    }
}

/**
 * Wire serializer for [PermissionPolicyWrite] on `AssistantConfigUpdate.permission_policy`: encodes the
 * typed preset/document union as the server's policy object and decodes only a valid preset or complete
 * document, keeping preset/document mutual exclusion in the type layer.
 */
object PermissionPolicyWriteSerializer : KSerializer<PermissionPolicyWrite?> {
    override val descriptor: SerialDescriptor = JsonElement.serializer().descriptor.nullable

    override fun deserialize(decoder: Decoder): PermissionPolicyWrite? {
        val input = decoder as? JsonDecoder ?: return null
        val element = try {
            input.decodeJsonElement()
        } catch (_: Throwable) {
            return null
        }
        return decodePermissionPolicyWrite(element)
    }

    override fun serialize(encoder: Encoder, value: PermissionPolicyWrite?) {
        val output = encoder as? JsonEncoder ?: return
        output.encodeJsonElement(value?.json ?: JsonNull)
    }
}
