package persona.core.contracts

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantConfigUpdateSerializer
import persona.core.contracts.api.PermissionAutomationRule
import persona.core.contracts.api.PermissionAutomationSummary
import persona.core.contracts.api.PermissionAutomationTier
import persona.core.contracts.api.PermissionCredentialDomain
import persona.core.contracts.api.PermissionCredentialTier
import persona.core.contracts.api.PermissionExternalTier
import persona.core.contracts.api.PermissionMigrationNotice
import persona.core.contracts.api.PermissionMigrationSource
import persona.core.contracts.api.PermissionMigrationView
import persona.core.contracts.api.PermissionPersonalDomain
import persona.core.contracts.api.PermissionPersonalTier
import persona.core.contracts.api.PermissionPolicyProjection
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionScopeLimits
import persona.core.contracts.api.PermissionWorkspaceTier
import persona.core.contracts.api.decodePermissionMigrationView
import persona.core.contracts.api.decodePermissionPolicyDocument
import persona.core.contracts.api.decodePermissionPolicyProjection
import persona.core.contracts.api.decodePermissionPolicyWrite
import persona.core.contracts.api.defaultPermissionPolicy
import persona.core.contracts.api.permissionMatchingPreset
import persona.core.contracts.api.permissionMigrationNotice
import persona.core.contracts.api.permissionPolicyEscalates
import persona.core.contracts.api.permissionPresetPolicy
import persona.core.contracts.api.scopeSummary
import persona.core.contracts.api.toJsonObject

/**
 * Wire contract for the canonical 3+1 permission policy and migration projection (RFC #51621):
 * decode, forward-compatible round trips, N-1 fallback, presets, escalation mirror, and read-only summaries.
 */
class PermissionPolicyWireTest {
    private val projectionJson = """
        {
          "preset": "custom",
          "future_top": {"keep": true},
          "trigger": {
            "automation_tier": "rule_allowlist",
            "external_tier": "read_only_draft",
            "automation_rules": [{"id": "r1", "source": "webhook", "allowed_actions": ["read"], "target_allowlist": ["#ops"], "future_rule": 7}],
            "external_allowed_actions": ["summarize"],
            "future_trigger": "x"
          },
          "workspace": {"tier": "auto_edit", "confirm_high_risk_changes": true, "future_workspace": 1},
          "personal": {
            "future_personal": true,
            "money_spending": {
              "tier": "auto_within_scope",
              "scope": {"per_transaction_cap_cents": 500, "daily_cap_cents": 2000, "allowed_merchants": ["shop"], "allowed_channels": ["email"], "allowed_recipients": ["alice"], "future_scope": "s"},
              "future_domain": 2
            },
            "health_privacy": {"tier": "ask_every_time", "scope": {}},
            "speaking_as_owner": {"tier": "disabled", "scope": {}}
          },
          "credentials": {
            "future_credentials": 3,
            "passwords_login": {"tier": "owner_isolated_only", "future_credential": 4},
            "second_factor": {"tier": "disabled"},
            "device_physical_lock": {"tier": "managed_vault_auto_fill", "allowed_vault_targets": ["bank.example"]},
            "policy_settings_mutation": {"tier": "full_delegation"}
          }
        }
    """.trimIndent()

    @Test fun decodesProjectionAndPreservesUnknownFieldsAtEveryLevel() {
        val projection = decodePermissionPolicyProjection(JsonCodec.parseToJsonElement(projectionJson))
        assertNotNull(projection)
        projection!!
        assertEquals(PermissionPreset.Custom, projection.preset)
        val policy = projection.policy
        assertEquals(PermissionAutomationTier.RuleAllowlist, policy.trigger.automationTier)
        assertEquals(PermissionExternalTier.ReadOnlyDraft, policy.trigger.externalTier)
        assertEquals(listOf("summarize"), policy.trigger.externalAllowedActions)
        assertEquals(1, policy.trigger.automationRules.size)
        assertEquals("r1", policy.trigger.automationRules[0].id)
        assertEquals(listOf("read"), policy.trigger.automationRules[0].allowedActions)
        assertEquals(PermissionWorkspaceTier.AutoEdit, policy.workspace.tier)
        assertTrue(policy.workspace.confirmHighRiskChanges)
        assertEquals(PermissionPersonalTier.AutoWithinScope, policy.personal.moneySpending.tier)
        assertEquals(500L, policy.personal.moneySpending.scope.perTransactionCapCents)
        assertEquals(2000L, policy.personal.moneySpending.scope.dailyCapCents)
        assertEquals(listOf("shop"), policy.personal.moneySpending.scope.allowedMerchants)
        assertEquals(listOf("email"), policy.personal.moneySpending.scope.allowedChannels)
        assertEquals(listOf("alice"), policy.personal.moneySpending.scope.allowedRecipients)
        assertEquals(PermissionCredentialTier.ManagedVaultAutoFill, policy.credentials.devicePhysicalLock.tier)
        assertEquals(listOf("bank.example"), policy.credentials.devicePhysicalLock.allowedVaultTargets)
        assertEquals(PermissionCredentialTier.FullDelegation, policy.credentials.policySettingsMutation.tier)

        // Unknown members survive at every nesting level of a projection round trip.
        val encoded = projection.toJsonObject()
        assertEquals(true, encoded.getValue("future_top").jsonObject.getValue("keep").jsonPrimitive.content.toBoolean())
        assertEquals("x", encoded.getValue("trigger").jsonObject.getValue("future_trigger").jsonPrimitive.content)
        assertEquals(1, encoded.getValue("workspace").jsonObject.getValue("future_workspace").jsonPrimitive.content.toInt())
        val personal = encoded.getValue("personal").jsonObject
        assertEquals(true, personal.getValue("future_personal").jsonPrimitive.content.toBoolean())
        val money = personal.getValue("money_spending").jsonObject
        assertEquals(2, money.getValue("future_domain").jsonPrimitive.content.toInt())
        assertEquals("s", money.getValue("scope").jsonObject.getValue("future_scope").jsonPrimitive.content)
        assertEquals(7, encoded.getValue("trigger").jsonObject.getValue("automation_rules").jsonArray[0].jsonObject.getValue("future_rule").jsonPrimitive.content.toInt())
        val credentials = encoded.getValue("credentials").jsonObject
        assertEquals(3, credentials.getValue("future_credentials").jsonPrimitive.content.toInt())
        assertEquals(4, credentials.getValue("passwords_login").jsonObject.getValue("future_credential").jsonPrimitive.content.toInt())
        assertEquals(projection, decodePermissionPolicyProjection(encoded))
    }

    @Test fun fullDocumentWriteRoundTripsAndKeepsUnknownFieldsWithoutPreset() {
        val projection = decodePermissionPolicyProjection(JsonCodec.parseToJsonElement(projectionJson))!!
        val document = PermissionPolicyWrite.Document(projection.policy).json
        assertFalse("a full document write must not name a preset", document.containsKey("preset"))
        assertTrue(document.containsKey("future_top"))
        assertEquals("x", document.getValue("trigger").jsonObject.getValue("future_trigger").jsonPrimitive.content)
        // The server's full-document path requires a scope object for every personal domain.
        for (domain in listOf("money_spending", "health_privacy", "speaking_as_owner")) {
            assertTrue(document.getValue("personal").jsonObject.getValue(domain).jsonObject.containsKey("scope"))
        }
        // Editing one tier keeps every unknown member and every other stored scope member intact.
        val edited = PermissionPersonalDomain.HealthPrivacy.withTier(projection.policy, PermissionPersonalTier.FullDelegation)
        val editedJson = PermissionPolicyWrite.Document(edited).json
        assertEquals("s", editedJson.getValue("personal").jsonObject.getValue("money_spending").jsonObject
            .getValue("scope").jsonObject.getValue("future_scope").jsonPrimitive.content)
        assertEquals("full_delegation", editedJson.getValue("personal").jsonObject
            .getValue("health_privacy").jsonObject.getValue("tier").jsonPrimitive.content)
        assertEquals(edited, decodePermissionPolicyDocument(editedJson))
    }

    @Test fun olderHubOmittingPolicyFallsBackToLegacyWithoutInventingState() {
        val legacy = JsonCodec.decodeFromJsonElement<AssistantConfig>(JsonCodec.parseToJsonElement("""
            {"manager":"assistant","permission_tier":"auto","permission_tier_explicit":true,
             "orchestration_policy":"guided","default_permission_mode":"auto"}
        """.trimIndent()))
        assertNull(legacy.permissionPolicy)
        assertNull(legacy.permissionMigration)
        assertFalse(legacy.supportsPermissionPolicy)
        assertEquals("auto", legacy.effectivePermissionTier?.wire)
        val summary = legacy.permissionAutomationSummary
        assertTrue(summary.isReadOnly)
        assertFalse(summary.hasPolicy)
        assertEquals("guided", summary.legacyOrchestration)

        // A malformed policy or migration never breaks the rest of the config read.
        val malformed = JsonCodec.decodeFromJsonElement<AssistantConfig>(JsonCodec.parseToJsonElement("""
            {"manager":"assistant","permission_tier":"auto",
             "permission_policy":{"preset":"strict_control","workspace":{"tier":"ask_every_time"}},
             "permission_migration":"not-an-object"}
        """.trimIndent()))
        assertNull(malformed.permissionPolicy)
        assertNull(malformed.permissionMigration)
        assertEquals("auto", malformed.effectivePermissionTier?.wire)
        assertNull(decodePermissionPolicyProjection(JsonNull))
        assertNull(decodePermissionPolicyProjection(JsonPrimitive("x")))
        assertNull(decodePermissionMigrationView(buildJsonObject { put("source", "explicit_policy") }))
    }

    @Test fun derivedSummaryFieldsDecodeBesideThePolicy() {
        val config = JsonCodec.decodeFromJsonElement<AssistantConfig>(JsonCodec.parseToJsonElement("""
            {"manager":"assistant",
             "permission_tier":"default",
             "legacy_mixed":true,
             "reconciliation_required":true,
             "permission_tier_migration_hint":"Review your settings",
             "permission_policy":$projectionJson,
             "permission_migration":{"source":"legacy_mixed","legacy_mixed":true,"reconciliation_required":true,
               "reasons":["internal_enum_word"],"warnings":["legacy permission_tier"]}}
        """.trimIndent()))
        assertTrue(config.supportsPermissionPolicy)
        assertEquals(PermissionPreset.Custom, config.permissionPolicy?.preset)
        assertEquals(true, config.legacyMixed)
        assertEquals(true, config.reconciliationRequired)
        assertEquals("Review your settings", config.permissionTierMigrationHint)
        val migration = config.permissionMigration!!
        assertEquals(PermissionMigrationSource.LegacyMixed, migration.source)
        assertEquals(PermissionMigrationNotice.LegacyMixed, migration.notice)
        assertTrue(migration.needsAttention)
        assertTrue(config.permissionAutomationSummary.hasPolicy)
        assertEquals(PermissionAutomationTier.RuleAllowlist, config.permissionAutomationSummary.automationTier)
    }

    @Test fun presetsMatchTheServerShapesAndOnlyThreeAreSelectable() {
        val strict = permissionPresetPolicy(PermissionPreset.StrictControl)!!
        assertEquals(PermissionAutomationTier.Draft, strict.trigger.automationTier)
        assertEquals(PermissionExternalTier.Ignore, strict.trigger.externalTier)
        assertEquals(PermissionWorkspaceTier.AskEveryTime, strict.workspace.tier)
        assertTrue(strict.workspace.confirmHighRiskChanges)
        assertEquals(PermissionPersonalTier.AskEveryTime, strict.personal.moneySpending.tier)
        assertEquals(PermissionCredentialTier.OwnerIsolatedOnly, strict.credentials.secondFactor.tier)

        val velocity = permissionPresetPolicy(PermissionPreset.DeveloperVelocity)!!
        assertEquals(PermissionWorkspaceTier.FullAccess, velocity.workspace.tier)
        assertTrue(velocity.workspace.confirmHighRiskChanges)
        assertEquals(PermissionAutomationTier.RuleAllowlist, velocity.trigger.automationTier)
        assertEquals(PermissionExternalTier.ReadOnlyDraft, velocity.trigger.externalTier)
        assertEquals(PermissionPersonalTier.AskEveryTime, velocity.personal.speakingAsOwner.tier)

        val custody = permissionPresetPolicy(PermissionPreset.FullCustody)!!
        assertEquals(PermissionWorkspaceTier.FullAccess, custody.workspace.tier)
        assertFalse(custody.workspace.confirmHighRiskChanges)
        assertEquals(PermissionAutomationTier.FullDelegation, custody.trigger.automationTier)
        assertEquals(PermissionExternalTier.FullDelegation, custody.trigger.externalTier)
        assertEquals(PermissionPersonalTier.FullDelegation, custody.personal.healthPrivacy.tier)
        assertEquals(PermissionCredentialTier.FullDelegation, custody.credentials.policySettingsMutation.tier)

        assertEquals(PermissionPreset.StrictControl, permissionMatchingPreset(strict))
        assertEquals(PermissionPreset.DeveloperVelocity, permissionMatchingPreset(velocity))
        assertEquals(PermissionPreset.FullCustody, permissionMatchingPreset(custody))
        assertEquals(PermissionPreset.Custom, permissionMatchingPreset(defaultPermissionPolicy()))
        assertNull(permissionPresetPolicy(PermissionPreset.Custom))
        assertNull(permissionPresetPolicy(PermissionPreset.Unknown("future")))
        assertEquals("""{"preset":"developer_velocity"}""", PermissionPolicyWrite.Preset(PermissionPreset.DeveloperVelocity).json.toString())
        try {
            PermissionPolicyWrite.Preset(PermissionPreset.Custom)
            fail("custom is a projection state and never a preset write")
        } catch (_: IllegalArgumentException) {
        }
    }

    @Test fun escalationMirrorMatchesTheServerConservativeRules() {
        val base = defaultPermissionPolicy()
        assertFalse(permissionPolicyEscalates(base, base))
        assertTrue(permissionPolicyEscalates(base, base.copy(workspace = base.workspace.copy(tier = PermissionWorkspaceTier.AutoEdit))))
        assertTrue(permissionPolicyEscalates(base, base.copy(workspace = base.workspace.copy(tier = PermissionWorkspaceTier.FullAccess))))
        val full = base.copy(workspace = base.workspace.copy(tier = PermissionWorkspaceTier.FullAccess))
        assertTrue("turning high-risk confirmation off widens authority",
            permissionPolicyEscalates(full, full.copy(workspace = full.workspace.copy(confirmHighRiskChanges = false))))
        assertFalse(permissionPolicyEscalates(full, base))
        assertTrue(permissionPolicyEscalates(base, base.copy(trigger = base.trigger.copy(automationTier = PermissionAutomationTier.FullDelegation))))
        assertTrue(permissionPolicyEscalates(base, base.copy(trigger = base.trigger.copy(externalTier = PermissionExternalTier.Allowlisted))))
        assertTrue(permissionPolicyEscalates(base, base.copy(trigger = base.trigger.copy(externalAllowedActions = listOf("summarize")))))
        assertTrue(permissionPolicyEscalates(base, base.copy(trigger = base.trigger.copy(
            automationRules = listOf(PermissionAutomationRule("r1", "webhook")),
        ))))
        assertFalse("an identical rule is not an escalation", permissionPolicyEscalates(
            base.copy(trigger = base.trigger.copy(automationRules = listOf(PermissionAutomationRule("r1", "webhook")))),
            base.copy(trigger = base.trigger.copy(automationRules = listOf(PermissionAutomationRule("r1", "webhook")))),
        ))
        val scoped = base.copy(personal = base.personal.copy(
            moneySpending = base.personal.moneySpending.copy(
                tier = PermissionPersonalTier.AutoWithinScope,
                scope = PermissionScopeLimits(perTransactionCapCents = 500, dailyCapCents = 2000, allowedMerchants = listOf("shop")),
            ),
        ))
        assertTrue("raising a cap widens scope", permissionPolicyEscalates(scoped, scoped.copy(
            personal = scoped.personal.copy(moneySpending = scoped.personal.moneySpending.copy(
                scope = scoped.personal.moneySpending.scope.copy(perTransactionCapCents = 600),
            )),
        )))
        assertTrue("adding an allowed merchant widens scope", permissionPolicyEscalates(scoped, scoped.copy(
            personal = scoped.personal.copy(moneySpending = scoped.personal.moneySpending.copy(
                scope = scoped.personal.moneySpending.scope.copy(allowedMerchants = listOf("shop", "other")),
            )),
        )))
        assertFalse("narrowing a cap is not an escalation", permissionPolicyEscalates(scoped, scoped.copy(
            personal = scoped.personal.copy(moneySpending = scoped.personal.moneySpending.copy(
                scope = scoped.personal.moneySpending.scope.copy(dailyCapCents = 1000),
            )),
        )))
        assertTrue(permissionPolicyEscalates(base, base.copy(personal = base.personal.copy(
            speakingAsOwner = base.personal.speakingAsOwner.copy(tier = PermissionPersonalTier.FullDelegation),
        ))))
        assertTrue(permissionPolicyEscalates(base, base.copy(credentials = base.credentials.copy(
            secondFactor = base.credentials.secondFactor.copy(tier = PermissionCredentialTier.FullDelegation),
        ))))
        val vault = base.copy(credentials = base.credentials.copy(
            passwordsLogin = base.credentials.passwordsLogin.copy(
                tier = PermissionCredentialTier.ManagedVaultAutoFill,
                allowedVaultTargets = listOf("bank.example"),
            ),
        ))
        assertTrue(permissionPolicyEscalates(vault, vault.copy(credentials = vault.credentials.copy(
            passwordsLogin = vault.credentials.passwordsLogin.copy(allowedVaultTargets = listOf("bank.example", "mail.example")),
        ))))
        assertFalse(permissionPolicyEscalates(vault, base))
    }

    @Test fun migrationNoticesStayPlainLanguageAndConservative() {
        assertEquals(PermissionMigrationNotice.None, permissionMigrationNotice(null))
        assertEquals(PermissionMigrationNotice.None, permissionMigrationNotice(
            PermissionMigrationView(PermissionMigrationSource.ExplicitPolicy, legacyMixed = false, reconciliationRequired = false),
        ))
        // A fresh or clean legacy profile (source=legacy_migration, legacy_mixed=false,
        // reconciliation_required=false) needs no banner and never enables Reconfirm.
        val cleanLegacy = PermissionMigrationView(
            PermissionMigrationSource.LegacyMigration,
            legacyMixed = false,
            reconciliationRequired = false,
        )
        assertEquals(PermissionMigrationNotice.None, permissionMigrationNotice(cleanLegacy))
        assertFalse(cleanLegacy.needsAttention)
        assertEquals(PermissionMigrationNotice.LegacyMigration, permissionMigrationNotice(
            PermissionMigrationView(PermissionMigrationSource.LegacyMigration, legacyMixed = false, reconciliationRequired = true),
        ))
        assertEquals(PermissionMigrationNotice.LegacyMixed, permissionMigrationNotice(
            PermissionMigrationView(PermissionMigrationSource.LegacyMixed, legacyMixed = true, reconciliationRequired = true),
        ))
        assertEquals(PermissionMigrationNotice.ReconciliationRequired, permissionMigrationNotice(
            PermissionMigrationView(PermissionMigrationSource.ExplicitPolicy, legacyMixed = false, reconciliationRequired = true),
        ))
        assertEquals(PermissionMigrationNotice.InvalidStoredPolicy, permissionMigrationNotice(
            PermissionMigrationView(PermissionMigrationSource.InvalidStoredPolicy, legacyMixed = false, reconciliationRequired = true),
        ))
        // The server's reconciliation state is authoritative: an unknown source needs no banner when the
        // server says no reconciliation is required, and shows one when it does.
        val unknownClean = PermissionMigrationView(
            PermissionMigrationSource.Unknown("future_source"),
            legacyMixed = false,
            reconciliationRequired = false,
        )
        assertEquals(PermissionMigrationNotice.None, unknownClean.notice)
        assertFalse(unknownClean.needsAttention)
        val unknownNeedsReconciliation = PermissionMigrationView(
            PermissionMigrationSource.Unknown("future_source"),
            legacyMixed = false,
            reconciliationRequired = true,
        )
        assertEquals(PermissionMigrationNotice.ReconciliationRequired, unknownNeedsReconciliation.notice)
        assertTrue(unknownNeedsReconciliation.needsAttention)
    }

    @Test fun personalScopeSummaryFiltersStrictlyByEnforcedDimensions() {
        val full = PermissionScopeLimits(
            perTransactionCapCents = 500,
            dailyCapCents = 2000,
            allowedMerchants = listOf("shop"),
            allowedChannels = listOf("email"),
            allowedRecipients = listOf("alice"),
        )
        val money = PermissionPersonalDomain.MoneySpending.scopeSummary(full)
        assertEquals(500L, money.perTransactionCapCents)
        assertEquals(2000L, money.dailyCapCents)
        assertEquals(listOf("shop"), money.allowedMerchants)
        assertEquals(listOf("alice"), money.allowedRecipients)
        assertTrue("money never enforces channels", money.allowedChannels.isEmpty())

        val health = PermissionPersonalDomain.HealthPrivacy.scopeSummary(full)
        assertNull("health never enforces caps", health.perTransactionCapCents)
        assertNull(health.dailyCapCents)
        assertTrue("health never enforces merchants", health.allowedMerchants.isEmpty())
        assertEquals(listOf("email"), health.allowedChannels)
        assertEquals(listOf("alice"), health.allowedRecipients)

        val speaking = PermissionPersonalDomain.SpeakingAsOwner.scopeSummary(full)
        assertNull(speaking.perTransactionCapCents)
        assertNull(speaking.dailyCapCents)
        assertTrue(speaking.allowedMerchants.isEmpty())
        assertEquals(listOf("email"), speaking.allowedChannels)
        assertEquals(listOf("alice"), speaking.allowedRecipients)

        // A domain whose enforced dimensions are empty reports empty even when ignored fields are set.
        val channelsOnly = PermissionScopeLimits(allowedChannels = listOf("email"))
        assertTrue("money ignores channels", PermissionPersonalDomain.MoneySpending.scopeSummary(channelsOnly).isEmpty)
        assertFalse(PermissionPersonalDomain.HealthPrivacy.scopeSummary(channelsOnly).isEmpty)
        val merchantsOnly = PermissionScopeLimits(allowedMerchants = listOf("shop"))
        assertFalse(PermissionPersonalDomain.MoneySpending.scopeSummary(merchantsOnly).isEmpty)
        assertTrue("health ignores merchants", PermissionPersonalDomain.HealthPrivacy.scopeSummary(merchantsOnly).isEmpty)
        assertTrue("speaking ignores merchants", PermissionPersonalDomain.SpeakingAsOwner.scopeSummary(merchantsOnly).isEmpty)
        assertTrue(PermissionPersonalDomain.SpeakingAsOwner.scopeSummary(PermissionScopeLimits()).isEmpty)
    }

    @Test fun automationSummaryIsReadOnlyAndDerivesFromTheSavedProjection() {
        val projection = PermissionPolicyProjection(
            preset = PermissionPreset.DeveloperVelocity,
            policy = permissionPresetPolicy(PermissionPreset.DeveloperVelocity)!!,
        )
        val summary = PermissionAutomationSummary.of(
            projection = projection,
            migration = PermissionMigrationView(PermissionMigrationSource.ExplicitPolicy, false, false),
            legacyOrchestrationPolicy = "autonomous",
        )
        assertTrue(summary.isReadOnly)
        assertTrue(summary.hasPolicy)
        assertEquals(PermissionPreset.DeveloperVelocity, summary.preset)
        assertEquals(PermissionAutomationTier.RuleAllowlist, summary.automationTier)
        assertEquals(PermissionExternalTier.ReadOnlyDraft, summary.externalTier)
        assertNull("the legacy value is not shown beside a canonical policy", summary.legacyOrchestration)
        assertEquals(PermissionMigrationNotice.None, summary.migrationNotice)

        val legacy = PermissionAutomationSummary.of(null, null, " autonomous ")
        assertTrue(legacy.isReadOnly)
        assertFalse(legacy.hasPolicy)
        assertEquals("autonomous", legacy.legacyOrchestration)
        assertNull(legacy.automationTier)

        val empty = PermissionAutomationSummary.of(null, null, "  ")
        assertFalse(empty.hasPolicy)
        assertNull(empty.legacyOrchestration)
    }

    @Test fun unknownTokensFromANewerServerAreKeptVerbatim() {
        val json = JsonCodec.parseToJsonElement("""
            {"preset":"future_preset",
             "trigger":{"automation_tier":"future_automation","external_tier":"future_external"},
             "workspace":{"tier":"future_workspace","confirm_high_risk_changes":true},
             "personal":{
               "money_spending":{"tier":"future_personal","scope":{}},
               "health_privacy":{"tier":"ask_every_time","scope":{}},
               "speaking_as_owner":{"tier":"ask_every_time","scope":{}}},
             "credentials":{
               "passwords_login":{"tier":"future_credential"},
               "second_factor":{"tier":"owner_isolated_only"},
               "device_physical_lock":{"tier":"owner_isolated_only"},
               "policy_settings_mutation":{"tier":"owner_isolated_only"}}}
        """.trimIndent())
        val projection = decodePermissionPolicyProjection(json)!!
        assertEquals(PermissionPreset.Unknown("future_preset"), projection.preset)
        assertEquals(PermissionAutomationTier.Unknown("future_automation"), projection.policy.trigger.automationTier)
        assertEquals(PermissionExternalTier.Unknown("future_external"), projection.policy.trigger.externalTier)
        assertEquals(PermissionWorkspaceTier.Unknown("future_workspace"), projection.policy.workspace.tier)
        assertEquals(PermissionPersonalTier.Unknown("future_personal"), projection.policy.personal.moneySpending.tier)
        assertEquals(PermissionCredentialTier.Unknown("future_credential"), projection.policy.credentials.passwordsLogin.tier)
        val encoded = projection.toJsonObject()
        assertEquals("future_preset", encoded.getValue("preset").jsonPrimitive.content)
        assertEquals("future_workspace", encoded.getValue("workspace").jsonObject.getValue("tier").jsonPrimitive.content)
        assertEquals(projection, decodePermissionPolicyProjection(encoded))
    }

    @Test fun permissionPolicyUpdateWritesOnlyItsOwnField() {
        val update = AssistantConfigUpdate(permissionPolicy = PermissionPolicyWrite.Preset(PermissionPreset.FullCustody))
        val written = JsonCodec.encodeToJsonElement(AssistantConfigUpdateSerializer, update).jsonObject
        assertEquals(setOf("permission_policy"), written.keys)
        assertEquals("full_custody", written.getValue("permission_policy").jsonObject.getValue("preset").jsonPrimitive.content)
        assertFalse("legacy permission fields are never mixed with a policy write",
            written.containsKey("permission_tier") || written.containsKey("default_permission_mode") || written.containsKey("orchestration_policy"))

        val confirmed = AssistantConfigUpdate(
            permissionPolicy = PermissionPolicyWrite.Preset(PermissionPreset.FullCustody),
            confirmAutonomous = true,
        )
        val confirmedJson = JsonCodec.encodeToJsonElement(AssistantConfigUpdateSerializer, confirmed).jsonObject
        assertEquals(setOf("permission_policy", "confirm_autonomous"), confirmedJson.keys)
    }

    @Test fun permissionPolicyWriteIsTypedAndRejectsMixedPresetAndDocument() {
        val preset = PermissionPolicyWrite.Preset(PermissionPreset.DeveloperVelocity)
        assertEquals("""{"preset":"developer_velocity"}""", preset.json.toString())
        assertEquals(preset, decodePermissionPolicyWrite(preset.json))

        val document = PermissionPolicyWrite.Document(defaultPermissionPolicy())
        assertEquals(document, decodePermissionPolicyWrite(document.json))

        // A payload mixing a preset with blocks is rejected by the typed decoder.
        val mixed = buildJsonObject {
            put("preset", "developer_velocity")
            put("workspace", buildJsonObject {
                put("tier", "full_access")
                put("confirm_high_risk_changes", true)
            })
        }
        assertNull(decodePermissionPolicyWrite(mixed))
        // Only the three selectable presets are valid writes; custom and unknown tokens are rejected.
        assertNull(decodePermissionPolicyWrite(buildJsonObject { put("preset", "custom") }))
        assertNull(decodePermissionPolicyWrite(buildJsonObject { put("preset", "future_preset") }))
        assertNull(decodePermissionPolicyWrite(buildJsonObject { put("preset", "developer_velocity"); put("extra", true) }))
        // An incomplete document is rejected as well.
        assertNull(decodePermissionPolicyWrite(buildJsonObject {
            put("workspace", buildJsonObject {
                put("tier", "ask_every_time")
                put("confirm_high_risk_changes", true)
            })
        }))

        // The update wire round-trips both write forms through the typed property.
        val update = AssistantConfigUpdate(permissionPolicy = document, confirmAutonomous = true)
        val encoded = JsonCodec.encodeToJsonElement(AssistantConfigUpdateSerializer, update).jsonObject
        assertEquals(document.json, encoded.getValue("permission_policy"))
        val decoded = JsonCodec.decodeFromJsonElement(AssistantConfigUpdateSerializer, encoded)
        assertEquals(document, decoded.permissionPolicy)
        assertEquals(true, decoded.confirmAutonomous)

        val presetUpdate = AssistantConfigUpdate(permissionPolicy = preset)
        val presetJson = JsonCodec.encodeToJsonElement(AssistantConfigUpdateSerializer, presetUpdate).jsonObject
        assertEquals("""{"preset":"developer_velocity"}""", presetJson.getValue("permission_policy").toString())
        assertEquals(preset, JsonCodec.decodeFromJsonElement(AssistantConfigUpdateSerializer, presetJson).permissionPolicy)
    }
}
