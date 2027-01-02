package persona.feature.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory
import kotlin.random.Random
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentTriage
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.OrchestrationPolicy
import persona.core.contracts.api.PermissionAutomationTier
import persona.core.contracts.api.PermissionCredentialDomain
import persona.core.contracts.api.PermissionCredentialTier
import persona.core.contracts.api.PermissionExternalTier
import persona.core.contracts.api.PermissionMigrationNotice
import persona.core.contracts.api.PermissionMigrationSource
import persona.core.contracts.api.PermissionMigrationView
import persona.core.contracts.api.PermissionPersonalDomain
import persona.core.contracts.api.PermissionPersonalTier
import persona.core.contracts.api.PermissionPolicy
import persona.core.contracts.api.PermissionPolicyProjection
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionTier
import persona.core.contracts.api.PermissionWorkspaceTier
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.TriageSwitches
import persona.core.contracts.api.defaultPermissionPolicy
import persona.core.contracts.api.permissionMatchingPreset
import persona.core.contracts.api.permissionPolicyEscalates
import persona.core.contracts.api.permissionPresetPolicy
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.R as DsR

private class CodedFailure(override val code: String, override val status: Int = 400) : Exception(code), HubCodedFailure

private class FakePermissionAssistant(
    var config: AssistantConfig,
    var configError: Throwable? = null,
) : AssistantManagement {
    val updates = mutableListOf<AssistantConfigUpdate>()
    var configCalls = 0
    var gate: CompletableDeferred<Unit>? = null
    var requested: CompletableDeferred<Unit>? = null
    var updateHandler: ((AssistantConfigUpdate) -> AssistantConfig)? = null

    override suspend fun config(): AssistantConfig {
        configCalls++
        val currentGate = gate
        if (currentGate != null) {
            gate = null
            requested?.complete(Unit)
            currentGate.await()
        }
        configError?.let { throw it }
        return config
    }

    override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
        updates += update
        val handler = updateHandler ?: error("unexpected updateConfig")
        val answer = handler(update)
        config = answer
        return answer
    }

    override suspend fun warm() = Unit
    override suspend fun endConversation(session: SessionKey) = Unit
    override suspend fun tasks(): List<ScheduledTask> = emptyList()
    override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
    override suspend fun deleteTask(id: String) = Unit
    override suspend fun runTask(id: String): SessionKey = error("unused")
    override suspend fun freshTask(id: String): ScheduledTask = error("unused")
    override suspend fun runs(): List<Run> = emptyList()
    override suspend fun notes(): AssistantNotes = error("unused")
    override suspend fun setNotes(text: String) = Unit
    override suspend fun memory(): List<MemoryFile> = emptyList()
    override suspend fun saveMemory(name: String, content: String) = Unit
    override suspend fun modelRoles(): ModelRolesView = error("unused")
    override suspend fun saveModelRole(id: String, input: ModelRoleSaveInput): ModelRoleSave = error("unused")
    override suspend fun memoryCards(): List<MemoryFile> = emptyList()
    override suspend fun deleteMemory(name: String) = Unit
}

private fun explicitMigration() = PermissionMigrationView(
    source = PermissionMigrationSource.ExplicitPolicy,
    legacyMixed = false,
    reconciliationRequired = false,
)

private fun legacyMixedMigration() = PermissionMigrationView(
    source = PermissionMigrationSource.LegacyMixed,
    legacyMixed = true,
    reconciliationRequired = true,
)

private fun customPolicy(): PermissionPolicy = defaultPermissionPolicy().let {
    it.copy(workspace = it.workspace.copy(tier = PermissionWorkspaceTier.AutoEdit))
}

private fun policyConfig(
    preset: PermissionPreset,
    migration: PermissionMigrationView? = explicitMigration(),
    policy: PermissionPolicy? = null,
    orchestrationPolicy: OrchestrationPolicy? = null,
    manager: String = "assistant",
): AssistantConfig {
    val resolved = policy ?: permissionPresetPolicy(preset) ?: defaultPermissionPolicy()
    return AssistantConfig(
        manager = manager,
        orchestrationPolicy = orchestrationPolicy,
        permissionPolicy = PermissionPolicyProjection(preset, resolved),
        permissionMigration = migration,
    )
}

private fun echoUpdate(
    base: AssistantConfig,
    update: AssistantConfigUpdate,
    migration: PermissionMigrationView? = null,
): AssistantConfig {
    val written = update.permissionPolicy ?: error("write must carry permission_policy")
    val projection = when (written) {
        is PermissionPolicyWrite.Preset -> PermissionPolicyProjection(
            written.preset,
            permissionPresetPolicy(written.preset) ?: error("unknown preset"),
        )
        is PermissionPolicyWrite.Document -> PermissionPolicyProjection(
            permissionMatchingPreset(written.policy),
            written.policy,
        )
    }
    return base.copy(
        permissionPolicy = projection,
        permissionMigration = migration ?: explicitMigration(),
    )
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PermissionPolicyModelTest {
    @Test fun presetSelectionMarksDraftUnsavedAndKeepsSavedServerState() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        val model = PermissionPolicyModel(fake)
        model.load()
        val loaded = model.state.value
        assertTrue(loaded.supported)
        assertFalse(loaded.dirty)
        assertEquals(PermissionPolicySaveStatus.Saved, loaded.status)
        assertEquals(PermissionPreset.StrictControl, loaded.savedPreset)
        assertEquals(PermissionPreset.StrictControl, loaded.selectedPreset)
        assertFalse(loaded.saveEnabled)

        model.selectPreset(PermissionPreset.DeveloperVelocity)
        val edited = model.state.value
        assertTrue(edited.dirty)
        assertEquals(PermissionPolicySaveStatus.Unsaved, edited.status)
        // The saved server state stays the strict preset until the hub echoes a write.
        assertEquals(PermissionPreset.StrictControl, edited.savedPreset)
        assertEquals(PermissionPreset.DeveloperVelocity, edited.selectedPreset)
        assertEquals(permissionPresetPolicy(PermissionPreset.DeveloperVelocity), edited.draft)
        assertTrue(edited.saveEnabled)
        assertTrue(edited.discardEnabled)
        assertTrue("selecting a preset never writes", fake.updates.isEmpty())

        model.discard()
        val discarded = model.state.value
        assertFalse(discarded.dirty)
        assertEquals(PermissionPreset.StrictControl, discarded.selectedPreset)
        assertEquals(discarded.savedPolicy, discarded.draft)
    }

    @Test fun axisUpdatesDeriveCustomPresetAndConfirmHighRiskOnlyAppliesUnderFullAccess() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.DeveloperVelocity))
        val model = PermissionPolicyModel(fake)
        model.load()
        // Under Full access the high-risk confirmation can be turned off and derives the custom preset.
        model.setConfirmHighRisk(false)
        val custom = model.state.value
        assertTrue(custom.dirty)
        assertEquals(PermissionPreset.Custom, custom.selectedPreset)
        assertFalse(custom.draft!!.workspace.confirmHighRiskChanges)
        assertEquals(PermissionPreset.DeveloperVelocity, custom.savedPreset)

        // Leaving Full access restores the high-risk confirmation.
        model.setWorkspaceTier(PermissionWorkspaceTier.AutoEdit)
        assertTrue(model.state.value.draft!!.workspace.confirmHighRiskChanges)
        assertEquals(PermissionWorkspaceTier.AutoEdit, model.state.value.draft!!.workspace.tier)
        // The confirmation switch is ignored outside Full access.
        model.setConfirmHighRisk(false)
        assertTrue(model.state.value.draft!!.workspace.confirmHighRiskChanges)

        // Personal, credential and trigger axes update independently.
        model.setPersonalTier(PermissionPersonalDomain.HealthPrivacy, PermissionPersonalTier.Disabled)
        model.setCredentialTier(PermissionCredentialDomain.SecondFactor, PermissionCredentialTier.Disabled)
        model.setAutomationTier(PermissionAutomationTier.Draft)
        model.setExternalTier(PermissionExternalTier.Ignore)
        val draft = model.state.value.draft!!
        assertEquals(PermissionPersonalTier.Disabled, draft.personal.healthPrivacy.tier)
        assertEquals(PermissionPersonalTier.AskEveryTime, draft.personal.moneySpending.tier)
        assertEquals(PermissionCredentialTier.Disabled, draft.credentials.secondFactor.tier)
        assertEquals(PermissionCredentialTier.OwnerIsolatedOnly, draft.credentials.passwordsLogin.tier)
        assertEquals(PermissionAutomationTier.Draft, draft.trigger.automationTier)
        assertEquals(PermissionExternalTier.Ignore, draft.trigger.externalTier)
        assertEquals(PermissionPreset.Custom, model.state.value.selectedPreset)
        assertTrue(fake.updates.isEmpty())
    }

    @Test fun escalatingSaveAsksForConfirmationThenWritesConfirmAutonomousAndResyncsStore() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        fake.updateHandler = { update -> echoUpdate(fake.config, update) }
        val model = PermissionPolicyModel(fake)
        model.load()
        assertEquals(1, fake.configCalls)

        model.selectPreset(PermissionPreset.FullCustody)
        model.save()
        val pending = model.state.value
        assertTrue(pending.confirming)
        assertEquals(PermissionPolicyWrite.Preset(PermissionPreset.FullCustody), pending.pendingConfirmation)
        assertTrue("an escalation must not write before confirmation", fake.updates.isEmpty())
        assertTrue(pending.dirty)

        model.confirmEscalation()
        assertEquals(1, fake.updates.size)
        val write = fake.updates.single()
        assertEquals(PermissionPolicyWrite.Preset(PermissionPreset.FullCustody), write.permissionPolicy)
        assertEquals(true, write.confirmAutonomous)

        val saved = model.state.value
        assertFalse(saved.confirming)
        assertFalse(saved.dirty)
        assertEquals(PermissionPreset.FullCustody, saved.savedPreset)
        assertEquals(PermissionPolicySaveStatus.Saved, saved.status)
        assertEquals(DsR.string.designsystem_perm_saved_toast, saved.notice?.id)
        // The echo was adopted and the full store was refreshed once more after the save.
        assertEquals(2, fake.configCalls)
        assertEquals(fake.config.permissionPolicy, saved.saved)
    }

    @Test fun serverConfirmationRequiredOpensConfirmationAndConfirmedRetrySaves() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        var refuseOnce = true
        fake.updateHandler = { update ->
            if (refuseOnce && update.confirmAutonomous != true) {
                refuseOnce = false
                throw CodedFailure("permission_policy_confirmation_required")
            }
            echoUpdate(fake.config, update)
        }
        val model = PermissionPolicyModel(fake)
        model.load()
        model.setWorkspaceTier(PermissionWorkspaceTier.FullAccess)
        // AskEveryTime -> FullAccess widens authority; the client mirror opens the dialog first.
        model.save()
        assertTrue(model.state.value.confirming)
        assertTrue(fake.updates.isEmpty())

        // Simulate a write that the client mirror thought safe but the server refused.
        model.cancelEscalation()
        assertFalse(model.state.value.confirming)
        model.setPersonalTier(PermissionPersonalDomain.MoneySpending, PermissionPersonalTier.FullDelegation)
        model.save()
        // The client mirror also catches the personal escalation and opens the dialog.
        assertTrue(model.state.value.confirming)
        assertTrue(fake.updates.isEmpty())

        // A server-only confirmation requirement is surfaced the same way.
        val serverRefusal = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        serverRefusal.updateHandler = { update ->
            if (serverRefusal.updates.size == 1) throw CodedFailure("permission_policy_confirmation_required")
            echoUpdate(serverRefusal.config, update)
        }
        val second = PermissionPolicyModel(serverRefusal)
        second.load()
        second.setPersonalTier(PermissionPersonalDomain.MoneySpending, PermissionPersonalTier.Disabled)
        second.save()
        assertEquals(1, serverRefusal.updates.size)
        assertNull(serverRefusal.updates.single().confirmAutonomous)
        assertTrue(second.state.value.confirming)

        second.confirmEscalation()
        assertEquals(2, serverRefusal.updates.size)
        assertEquals(true, serverRefusal.updates.last().confirmAutonomous)
        assertFalse(second.state.value.confirming)
        assertFalse(second.state.value.dirty)
    }

    @Test fun untouchedLegacyMixedStateNeedsConfirmationNotModifiedAndUnchangedSaveWritesCompleteDocument() = runBlocking {
        val policy = customPolicy()
        val fake = FakePermissionAssistant(
            policyConfig(PermissionPreset.Custom, migration = legacyMixedMigration(), policy = policy),
        )
        fake.updateHandler = { update -> echoUpdate(fake.config, update) }
        val model = PermissionPolicyModel(fake)
        model.load()
        val loaded = model.state.value
        assertTrue(loaded.supported)
        assertFalse("untouched legacy state must not look modified", loaded.dirty)
        assertEquals(PermissionPolicySaveStatus.NeedsConfirmation, loaded.status)
        assertTrue(loaded.reconciliationPending)
        assertTrue(loaded.saveEnabled)
        assertFalse(loaded.discardEnabled)
        assertEquals(PermissionPreset.Custom, loaded.savedPreset)

        // Direct unchanged Save reconciles by writing the complete projected document.
        model.save()
        assertEquals(1, fake.updates.size)
        val write = fake.updates.single()
        assertEquals(PermissionPolicyWrite.Document(policy), write.permissionPolicy)
        assertNull("reconciliation never escalates", write.confirmAutonomous)
        val after = model.state.value
        assertFalse(after.dirty)
        assertFalse(after.reconciliationPending)
        assertEquals(PermissionPolicySaveStatus.Saved, after.status)
        assertEquals(2, fake.configCalls)
    }

    @Test fun modifiedLegacyStateSavesDraftAndReconfirmDoesNothing() = runBlocking {
        val policy = customPolicy()
        val fake = FakePermissionAssistant(
            policyConfig(PermissionPreset.Custom, migration = legacyMixedMigration(), policy = policy),
        )
        fake.updateHandler = { update -> echoUpdate(fake.config, update) }
        val model = PermissionPolicyModel(fake)
        model.load()
        model.setAutomationTier(PermissionAutomationTier.Draft)
        val edited = model.state.value
        assertTrue(edited.dirty)
        assertEquals(PermissionPolicySaveStatus.Unsaved, edited.status)
        assertTrue(edited.reconciliationPending)

        model.reconfirmMigration()
        assertTrue("reconfirm must not discard a modified draft", fake.updates.isEmpty())

        model.save()
        assertEquals(1, fake.updates.size)
        val write = fake.updates.single()
        val document = write.permissionPolicy as? PermissionPolicyWrite.Document
            ?: error("a modified legacy draft writes a complete document")
        val sent = document.policy
        assertEquals(PermissionAutomationTier.Draft, sent.trigger.automationTier)
        assertEquals(policy.workspace, sent.workspace)
        assertFalse(model.state.value.dirty)
    }

    @Test fun reconfirmAndDowngradeOneTapActionsWriteExpectedPayloads() = runBlocking {
        val policy = customPolicy()
        val reconfirmFake = FakePermissionAssistant(
            policyConfig(PermissionPreset.Custom, migration = legacyMixedMigration(), policy = policy),
        )
        reconfirmFake.updateHandler = { update -> echoUpdate(reconfirmFake.config, update) }
        val reconfirmModel = PermissionPolicyModel(reconfirmFake)
        reconfirmModel.load()
        reconfirmModel.reconfirmMigration()
        assertEquals(1, reconfirmFake.updates.size)
        assertEquals(PermissionPolicyWrite.Document(policy), reconfirmFake.updates.single().permissionPolicy)
        assertNull(reconfirmFake.updates.single().confirmAutonomous)
        assertEquals(PermissionPolicySaveStatus.Saved, reconfirmModel.state.value.status)

        val downgradeFake = FakePermissionAssistant(
            policyConfig(PermissionPreset.Custom, migration = legacyMixedMigration(), policy = policy),
        )
        downgradeFake.updateHandler = { update -> echoUpdate(downgradeFake.config, update) }
        val downgradeModel = PermissionPolicyModel(downgradeFake)
        downgradeModel.load()
        downgradeModel.downgradeToStrictControl()
        assertEquals(1, downgradeFake.updates.size)
        assertEquals(
            PermissionPolicyWrite.Preset(PermissionPreset.StrictControl),
            downgradeFake.updates.single().permissionPolicy,
        )
        assertNull(downgradeFake.updates.single().confirmAutonomous)
        val after = downgradeModel.state.value
        assertEquals(PermissionPreset.StrictControl, after.savedPreset)
        assertEquals(PermissionPolicySaveStatus.Saved, after.status)
        assertFalse(after.reconciliationPending)
    }

    @Test fun cleanLegacyMigrationNeedsNoReconciliationOrBanner() = runBlocking {
        val fake = FakePermissionAssistant(
            policyConfig(
                PermissionPreset.Custom,
                migration = PermissionMigrationView(
                    PermissionMigrationSource.LegacyMigration,
                    legacyMixed = false,
                    reconciliationRequired = false,
                ),
                policy = customPolicy(),
            ),
        )
        val model = PermissionPolicyModel(fake)
        model.load()
        val state = model.state.value
        assertEquals(PermissionMigrationNotice.None, state.migrationNotice)
        assertFalse(state.reconciliationPending)
        assertFalse(state.dirty)
        assertEquals(PermissionPolicySaveStatus.Saved, state.status)
        assertFalse("a clean legacy profile must not enable Save or Reconfirm", state.saveEnabled)
        model.reconfirmMigration()
        model.save()
        assertTrue("clean legacy state must not write on reconfirm or unchanged save", fake.updates.isEmpty())
    }

    @Test fun legacyMigrationNeedingReconciliationEnablesReconfirm() = runBlocking {
        val policy = customPolicy()
        val fake = FakePermissionAssistant(
            policyConfig(
                PermissionPreset.Custom,
                migration = PermissionMigrationView(
                    PermissionMigrationSource.LegacyMigration,
                    legacyMixed = false,
                    reconciliationRequired = true,
                ),
                policy = policy,
            ),
        )
        fake.updateHandler = { update -> echoUpdate(fake.config, update) }
        val model = PermissionPolicyModel(fake)
        model.load()
        val loaded = model.state.value
        assertEquals(PermissionMigrationNotice.LegacyMigration, loaded.migrationNotice)
        assertTrue(loaded.reconciliationPending)
        assertEquals(PermissionPolicySaveStatus.NeedsConfirmation, loaded.status)
        assertTrue(loaded.saveEnabled)

        model.reconfirmMigration()
        assertEquals(1, fake.updates.size)
        assertEquals(PermissionPolicyWrite.Document(policy), fake.updates.single().permissionPolicy)
        assertFalse(model.state.value.reconciliationPending)
        assertEquals(PermissionPolicySaveStatus.Saved, model.state.value.status)
    }

    @Test fun failedRefreshPreservesCachedSavedAndDraftAndReloadRecovers() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        val model = PermissionPolicyModel(fake)
        model.load()
        model.selectPreset(PermissionPreset.DeveloperVelocity)
        val before = model.state.value

        fake.configError = RuntimeException("offline")
        model.load()
        val failed = model.state.value
        assertEquals(DsR.string.designsystem_perm_refresh_failed, failed.loadError?.id)
        assertEquals(before.saved, failed.saved)
        assertEquals(before.draft, failed.draft)
        assertEquals(before.selectedPreset, failed.selectedPreset)
        assertTrue("draft edits survive a failed refresh", failed.dirty)
        assertTrue(failed.supported)

        fake.configError = null
        fake.config = policyConfig(PermissionPreset.StrictControl)
        model.load()
        val recovered = model.state.value
        assertNull(recovered.loadError)
        assertEquals(PermissionPreset.StrictControl, recovered.savedPreset)
        // The dirty draft from before the failure is still preserved after Reload.
        assertEquals(PermissionPreset.DeveloperVelocity, recovered.selectedPreset)
        assertTrue(recovered.dirty)
    }

    @Test fun firstLoadFailureShowsErrorAndReloadRecovers() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl), configError = RuntimeException("offline"))
        val model = PermissionPolicyModel(fake)
        model.load()
        val failed = model.state.value
        assertFalse(failed.supported)
        assertFalse(failed.loaded)
        assertNotNull(failed.loadError)

        fake.configError = null
        model.load()
        val recovered = model.state.value
        assertTrue(recovered.supported)
        assertNull(recovered.loadError)
        assertEquals(PermissionPreset.StrictControl, recovered.savedPreset)
    }

    @Test fun inFlightEditDuringRefreshIsNotOverwritten() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        val model = PermissionPolicyModel(fake)
        model.load()
        assertFalse(model.state.value.dirty)

        // The server now reports a different saved policy; the refresh read is held open.
        fake.config = policyConfig(PermissionPreset.DeveloperVelocity)
        val gate = CompletableDeferred<Unit>()
        val requested = CompletableDeferred<Unit>()
        fake.gate = gate
        fake.requested = requested
        val job = launch { model.load() }
        requested.await()

        // The owner edits the draft while the refresh is in flight.
        model.selectPreset(PermissionPreset.FullCustody)
        gate.complete(Unit)
        job.join()

        val state = model.state.value
        assertEquals("new server projection is adopted", PermissionPreset.DeveloperVelocity, state.savedPreset)
        assertEquals(
            "the in-flight edit must not be overwritten by the refresh",
            permissionPresetPolicy(PermissionPreset.FullCustody),
            state.draft,
        )
        assertEquals(PermissionPreset.FullCustody, state.selectedPreset)
        assertTrue(state.dirty)
        assertNull(state.loadError)
    }

    @Test fun discardDuringRefreshAdoptsNewerHubPolicyForSavedAndDraft() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        val model = PermissionPolicyModel(fake)
        model.load()
        assertFalse(model.state.value.dirty)

        // The server now reports a newer saved policy; the refresh read is held open.
        fake.config = policyConfig(PermissionPreset.DeveloperVelocity)
        val gate = CompletableDeferred<Unit>()
        val requested = CompletableDeferred<Unit>()
        fake.gate = gate
        fake.requested = requested
        val job = launch { model.load() }
        requested.await()

        // The owner edits, then discards, while the refresh is still in flight.
        model.selectPreset(PermissionPreset.FullCustody)
        assertTrue(model.state.value.dirty)
        model.discard()
        assertFalse(model.state.value.dirty)
        gate.complete(Unit)
        job.join()

        val state = model.state.value
        assertEquals("newer server projection becomes saved", PermissionPreset.DeveloperVelocity, state.savedPreset)
        assertEquals(
            "a discarded draft must not survive the refresh",
            permissionPresetPolicy(PermissionPreset.DeveloperVelocity),
            state.draft,
        )
        assertEquals(PermissionPreset.DeveloperVelocity, state.selectedPreset)
        assertFalse("discarded draft must not leave the page dirty", state.dirty)
        assertFalse(state.saveEnabled)
        assertFalse(state.discardEnabled)
    }

    @Test fun editAfterDiscardDuringRefreshIsPreserved() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        val model = PermissionPolicyModel(fake)
        model.load()
        assertFalse(model.state.value.dirty)

        // The server now reports a newer saved policy; the refresh read is held open.
        fake.config = policyConfig(PermissionPreset.DeveloperVelocity)
        val gate = CompletableDeferred<Unit>()
        val requested = CompletableDeferred<Unit>()
        fake.gate = gate
        fake.requested = requested
        val job = launch { model.load() }
        requested.await()

        // The owner edits, discards, then makes a new edit while the refresh is in flight.
        model.selectPreset(PermissionPreset.FullCustody)
        model.discard()
        model.selectPreset(PermissionPreset.FullCustody)
        gate.complete(Unit)
        job.join()

        val state = model.state.value
        assertEquals("newer server projection becomes saved", PermissionPreset.DeveloperVelocity, state.savedPreset)
        assertEquals(
            "the post-discard edit must not be overwritten by the refresh",
            permissionPresetPolicy(PermissionPreset.FullCustody),
            state.draft,
        )
        assertEquals(PermissionPreset.FullCustody, state.selectedPreset)
        assertTrue(state.dirty)
        assertTrue(state.saveEnabled)
        assertTrue(state.discardEnabled)
    }

    /**
     * Bounded seeded model-based test: a small reference machine for the load/edit/discard/save/
     * escalation transitions must match the real PermissionPolicyModel state after every step.
     */
    @Test fun boundedSeededModelBasedTestMatchesPermissionPolicyReferenceTransitions() = runBlocking {
        val presets = PermissionPreset.SELECTABLE
        val allPresets = presets + PermissionPreset.Custom
        repeat(48) { seed ->
            val random = Random(seed)
            val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
            fake.updateHandler = { update -> echoUpdate(fake.config, update) }
            val model = PermissionPolicyModel(fake)
            model.load()
            var saved: PermissionPreset = PermissionPreset.StrictControl
            var draft: PermissionPreset = PermissionPreset.StrictControl
            var pending = false
            repeat(30) { step ->
                when (random.nextInt(6)) {
                    0 -> {
                        val next = allPresets[random.nextInt(allPresets.size)]
                        model.selectPreset(next)
                        if (next.selectable && draft != next) {
                            draft = next
                            pending = false
                        }
                    }
                    1 -> {
                        model.discard()
                        if (draft != saved) {
                            draft = saved
                            pending = false
                        }
                    }
                    2 -> {
                        val newer = presets[random.nextInt(presets.size)]
                        fake.config = policyConfig(newer)
                        model.load()
                        val cleanBefore = draft == saved
                        saved = newer
                        if (cleanBefore) draft = newer
                    }
                    3 -> {
                        model.save()
                        if (draft != saved) {
                            val escalates = permissionPolicyEscalates(
                                permissionPresetPolicy(saved)!!,
                                permissionPresetPolicy(draft)!!,
                            )
                            if (escalates) {
                                pending = true
                            } else {
                                saved = draft
                                pending = false
                            }
                        }
                    }
                    4 -> {
                        model.confirmEscalation()
                        if (pending) {
                            saved = draft
                            pending = false
                        }
                    }
                    else -> {
                        model.cancelEscalation()
                        pending = false
                    }
                }
                val state = model.state.value
                val where = "seed=$seed step=$step"
                assertTrue(where, state.supported)
                assertEquals(where, saved, state.savedPreset)
                assertEquals(where, permissionPresetPolicy(draft), state.draft)
                assertEquals(where, draft, state.selectedPreset)
                assertEquals(where, draft != saved, state.dirty)
                assertEquals(where, pending, state.pendingConfirmation != null)
                assertEquals(where, state.dirty || state.reconciliationPending, state.saveEnabled)
                assertEquals(where, state.dirty, state.discardEnabled)
                if (!state.dirty) assertEquals(where, saved, state.selectedPreset)
            }
        }
    }

    /**
     * Bounded seeded property test over in-flight refresh interleavings: a draft that is still
     * dirty when the refresh completes is preserved, while a discarded draft, or one made for another
     * assistant than the refresh read, adopts the newer hub policy for both saved and draft and leaves
     * the page clean.
     */
    @Test fun boundedSeededPropertyTestInFlightRefreshPreservesOnlyLiveEdits() = runBlocking {
        val presets = PermissionPreset.SELECTABLE
        repeat(32) { seed ->
            val random = Random(seed)
            val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
            val model = PermissionPolicyModel(fake)
            model.load()
            val newer = presets.filter { it != PermissionPreset.StrictControl }[random.nextInt(presets.size - 1)]
            val owner = listOf("assistant", "work", null)[random.nextInt(3)]
            fake.config = policyConfig(newer).copy(manager = owner)
            val gate = CompletableDeferred<Unit>()
            val requested = CompletableDeferred<Unit>()
            fake.gate = gate
            fake.requested = requested
            val job = launch { model.load() }
            requested.await()
            val savedBefore: PermissionPreset = PermissionPreset.StrictControl
            var draft: PermissionPreset = savedBefore
            repeat(1 + random.nextInt(6)) {
                when (random.nextInt(3)) {
                    0 -> {
                        val next = presets[random.nextInt(presets.size)]
                        model.selectPreset(next)
                        draft = next
                    }
                    1 -> {
                        model.discard()
                        draft = savedBefore
                    }
                    else -> {
                        model.discard()
                        val next = presets[random.nextInt(presets.size)]
                        model.selectPreset(next)
                        draft = next
                    }
                }
            }
            gate.complete(Unit)
            job.join()

            val state = model.state.value
            val where = "seed=$seed draft=$draft newer=$newer owner=$owner"
            assertEquals(where, newer, state.savedPreset)
            val expectedDraft = if (owner == "assistant" && draft != savedBefore) draft else newer
            assertEquals(where, permissionPresetPolicy(expectedDraft), state.draft)
            assertEquals(where, expectedDraft, state.selectedPreset)
            assertEquals(where, expectedDraft != newer, state.dirty)
            assertEquals(where, state.draft != state.savedPolicy, state.dirty)
            assertEquals(where, state.dirty, state.discardEnabled)
            assertEquals(where, state.dirty, state.saveEnabled)
        }
    }

    @Test fun cleanRefreshAdoptsNewServerProjectionIntoDraft() = runBlocking {
        val fake = FakePermissionAssistant(policyConfig(PermissionPreset.StrictControl))
        val model = PermissionPolicyModel(fake)
        model.load()
        fake.config = policyConfig(PermissionPreset.DeveloperVelocity)
        model.load()
        val state = model.state.value
        assertEquals(PermissionPreset.DeveloperVelocity, state.savedPreset)
        assertEquals(PermissionPreset.DeveloperVelocity, state.selectedPreset)
        assertEquals(state.savedPolicy, state.draft)
        assertFalse(state.dirty)
    }

    @Test fun olderHubWithoutProjectionFallsBackToLegacyState() = runBlocking {
        val fake = FakePermissionAssistant(
            AssistantConfig(manager = "assistant", orchestrationPolicy = OrchestrationPolicy.Guided),
        )
        val model = PermissionPolicyModel(fake)
        model.load()
        val state = model.state.value
        assertTrue(state.loaded)
        assertFalse(state.supported)
        assertNull(state.saved)
        assertNull(state.loadError)
        // Automation summary falls back to the legacy server value and stays read-only.
        val summary = fake.config.permissionAutomationSummary
        assertTrue(summary.isReadOnly)
        assertFalse(summary.hasPolicy)
        assertEquals("guided", summary.legacyOrchestration)
    }

    @Test fun automationSummaryIsReadOnlyAndDerivedFromProjection() = runBlocking {
        val config = policyConfig(
            PermissionPreset.DeveloperVelocity,
            orchestrationPolicy = OrchestrationPolicy.Autonomous,
        )
        val summary = config.permissionAutomationSummary
        assertTrue(summary.isReadOnly)
        assertTrue(summary.hasPolicy)
        assertEquals(PermissionPreset.DeveloperVelocity, summary.preset)
        assertEquals(PermissionAutomationTier.RuleAllowlist, summary.automationTier)
        assertEquals(PermissionExternalTier.ReadOnlyDraft, summary.externalTier)
        assertNull("legacy orchestration is ignored when the 3+1 projection exists", summary.legacyOrchestration)
    }
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class AgentPermissionsCanonicalPolicyGuardTest {
    @get:Rule val rule = createComposeRule()

    @Test fun unifiedTierSaveIsSuppressedWhenConfigCarriesCanonicalPolicy() = runBlocking {
        val writes = mutableListOf<AssistantConfigUpdate>()
        val config = AssistantConfig(
            manager = "assistant",
            permissionTier = PermissionTier.Default,
            permissionTierExplicit = true,
            permissionTiers = PermissionTier.ALL,
            agentCardSupervision = "main_only",
            permissionPolicy = PermissionPolicyProjection(
                PermissionPreset.StrictControl,
                permissionPresetPolicy(PermissionPreset.StrictControl)!!,
            ),
        )
        val assistant = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: SessionKey) = Unit
            override suspend fun tasks(): List<ScheduledTask> = emptyList()
            override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): SessionKey = error("unused")
            override suspend fun freshTask(id: String): ScheduledTask = error("unused")
            override suspend fun runs(): List<Run> = emptyList()
            override suspend fun notes(): AssistantNotes = error("unused")
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun config() = config
            override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
                writes += update
                return config
            }
            override suspend fun memoryCards() = error("unused")
            override suspend fun deleteMemory(name: String) = error("unused")
        }
        val model = AgentPermissionsModel(models = null, assistant = assistant)
        model.load()
        assertTrue(model.state.value.unifiedTierSupported)
        model.saveUnifiedTier(PermissionTier.AcceptEdits, confirmFullAccess = false)
        assertTrue("legacy tier writes must be suppressed when the config carries a 3+1 policy", writes.isEmpty())
    }

    @Test fun canonicalPolicyLoadFailureShowsPolicyErrorInsteadOfLegacyTierControls() {
        val state = AgentPermissionsUiState(
            config = AssistantConfig(
                manager = "assistant",
                permissionTier = PermissionTier.Default,
                permissionTierExplicit = true,
                permissionTiers = PermissionTier.ALL,
                agentCardSupervision = "main_only",
                permissionPolicy = PermissionPolicyProjection(
                    PermissionPreset.StrictControl,
                    permissionPresetPolicy(PermissionPreset.StrictControl)!!,
                ),
            ),
        )
        val policyState = PermissionPolicyUiState(
            loaded = true,
            loadError = ResText.of(DsR.string.designsystem_perm_refresh_failed),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    LazyColumn(Modifier.fillMaxSize()) {
                        agentPermissionsSections(
                            state = state,
                            personaExpanded = false,
                            onTogglePersonaExpanded = {},
                            onPickAgentDefault = {},
                            onPickSupervision = {},
                            onPickRole = {},
                            onResetRole = {},
                            onPickPersonaDefault = {},
                            policyState = policyState,
                        )
                    }
                }
            }
        }
        rule.onNodeWithTag("permission-policy-refresh-error").assertIsDisplayed()
        rule.onAllNodesWithTag("unified-permission-tier").assertCountEquals(0)
        rule.onAllNodesWithTag("agent-perm-default").assertCountEquals(0)
        rule.onNodeWithTag("agent-perm-supervision").assertIsDisplayed()
    }
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h6000dp-xhdpi")
class PermissionPolicyUiTest {
    @get:Rule val rule = createComposeRule()

    private fun loadedModel(config: AssistantConfig): PermissionPolicyModel = runBlocking {
        val fake = FakePermissionAssistant(config)
        fake.updateHandler = { update -> echoUpdate(fake.config, update) }
        val model = PermissionPolicyModel(fake)
        model.load()
        model
    }

    private fun showPolicy(
        model: PermissionPolicyModel,
        actions: PermissionPolicyActions = PermissionPolicyActions(),
    ) {
        rule.setContent {
            val state by model.state.collectAsState()
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                LazyColumn(Modifier.fillMaxSize()) {
                    agentPermissionsSections(
                        state = AgentPermissionsUiState(),
                        personaExpanded = false,
                        onTogglePersonaExpanded = {},
                        onPickAgentDefault = {},
                        onPickSupervision = {},
                        onPickRole = {},
                        onResetRole = {},
                        onPickPersonaDefault = {},
                        policyState = state,
                        policyActions = actions,
                    )
                }
            }
        }
        rule.waitForIdle()
    }

    private fun rowTexts(tag: String): List<String> =
        rule.onNodeWithTag(tag).fetchSemanticsNode().config.getOrNull(SemanticsProperties.Text)
            ?.map { it.text }.orEmpty()

    @Test fun unifiedHomeRendersFourBlocksPresetsHardBoundariesAndCopyBoundary() {
        val model = loadedModel(policyConfig(PermissionPreset.StrictControl))
        showPolicy(model)

        // Status names the saved server preset.
        rule.onNodeWithTag("permission-policy-status").assertIsDisplayed()
        rule.onNodeWithText("Saved on server").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-unsaved-banner").assertDoesNotExist()

        // Three presets and the four 3+1 blocks.
        PermissionPreset.SELECTABLE.forEach { preset ->
            rule.onNodeWithTag("permission-policy-preset-${preset.wire}").assertIsDisplayed()
        }
        PermissionWorkspaceTier.ALL.forEach { tier ->
            rule.onNodeWithTag("permission-policy-workspace-${tier.wire}").assertIsDisplayed()
        }
        rule.onNodeWithTag("permission-policy-confirm-high-risk").assertIsDisplayed().assertIsNotEnabled()
        PermissionPersonalDomain.ALL.forEach { domain ->
            rule.onNodeWithTag("permission-policy-personal-${domain.wire}").assertIsDisplayed()
        }
        PermissionCredentialDomain.ALL.forEach { domain ->
            rule.onNodeWithTag("permission-policy-credential-${domain.wire}").assertIsDisplayed()
        }
        rule.onNodeWithTag("permission-policy-automation-tier").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-external-tier").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-hard-boundaries").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-copy-boundary").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-scopes").assertIsDisplayed()

        // Legacy unified-tier and legacy default-permission controls are gone on a 3+1 hub.
        rule.onNodeWithTag("unified-permission-tier").assertDoesNotExist()
        rule.onNodeWithTag("agent-perm-default").assertDoesNotExist()

        // Hard boundaries and the five-boolean copy boundary are stated in plain language.
        rule.onNodeWithText("Read-only promotion", substring = true).assertIsDisplayed()
        rule.onNodeWithText("never copies permission tiers", substring = true).assertIsDisplayed()
        rule.onNodeWithText("Session permission").assertIsDisplayed()
        rule.onNodeWithText("Launcher and role exceptions").assertIsDisplayed()
    }

    @Test fun presetSelectionShowsUnsavedDraftWithoutMarkingItSaved() {
        val model = loadedModel(policyConfig(PermissionPreset.StrictControl))
        model.selectPreset(PermissionPreset.FullCustody)
        showPolicy(model)

        rule.onNodeWithTag("permission-policy-unsaved-banner").assertIsDisplayed()
        rule.onNodeWithText("Unsaved changes").assertIsDisplayed()
        rule.onNodeWithText("Selected: Full custody").assertIsDisplayed()
        rule.onNodeWithText("Saved: Strict control").assertIsDisplayed()
        rule.onNodeWithText("Unsaved").assertIsDisplayed()
        rule.onNodeWithText("Saved").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-save").assertIsEnabled()
        rule.onNodeWithTag("permission-policy-discard").assertIsEnabled()
    }

    @Test fun tappingPresetsAndDomainRowsInvokesActions() {
        val model = loadedModel(policyConfig(PermissionPreset.StrictControl))
        val selectedPresets = mutableListOf<PermissionPreset>()
        val openedSheets = mutableListOf<PermissionPolicySheet>()
        showPolicy(
            model,
            PermissionPolicyActions(
                onSelectPreset = { selectedPresets += it },
                onOpenSheet = { openedSheets += it },
            ),
        )

        rule.onNodeWithTag("permission-policy-preset-developer_velocity").performClick()
        rule.waitForIdle()
        assertEquals(listOf<PermissionPreset>(PermissionPreset.DeveloperVelocity), selectedPresets)

        rule.onNodeWithTag("permission-policy-personal-money_spending").performClick()
        rule.onNodeWithTag("permission-policy-credential-passwords_login").performClick()
        rule.onNodeWithTag("permission-policy-automation-tier").performClick()
        rule.onNodeWithTag("permission-policy-external-tier").performClick()
        rule.waitForIdle()
        assertEquals(
            listOf<PermissionPolicySheet>(
                PermissionPolicySheet.Personal(PermissionPersonalDomain.MoneySpending),
                PermissionPolicySheet.Credential(PermissionCredentialDomain.PasswordsLogin),
                PermissionPolicySheet.AutomationTier,
                PermissionPolicySheet.ExternalTier,
            ),
            openedSheets,
        )
    }

    @Test fun untouchedLegacyMixedStateShowsNeedsConfirmationNotModified() {
        val model = loadedModel(
            policyConfig(PermissionPreset.Custom, migration = legacyMixedMigration(), policy = customPolicy()),
        )
        showPolicy(model)

        rule.onNodeWithTag("permission-policy-migration").assertIsDisplayed()
        rule.onNodeWithText("Needs confirmation").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-reconfirm").assertIsEnabled()
        rule.onNodeWithTag("permission-policy-downgrade").assertIsEnabled()
        rule.onNodeWithTag("permission-policy-save").assertIsEnabled()
        rule.onNodeWithTag("permission-policy-discard").assertIsNotEnabled()
        rule.onNodeWithTag("permission-policy-unsaved-banner").assertDoesNotExist()
    }

    @Test fun recommendedTagMarksDeveloperVelocityNotStrictControl() {
        val model = loadedModel(policyConfig(PermissionPreset.StrictControl))
        showPolicy(model)

        assertTrue("Recommended" in rowTexts("permission-policy-preset-developer_velocity"))
        assertFalse("Recommended" in rowTexts("permission-policy-preset-strict_control"))
        assertFalse("Recommended" in rowTexts("permission-policy-preset-full_custody"))
        assertTrue("Saved" in rowTexts("permission-policy-preset-strict_control"))
        assertFalse("Saved" in rowTexts("permission-policy-preset-developer_velocity"))
    }

    @Test fun recommendedTagStaysVisibleAlongsideSavedAndUnsavedTags() {
        val model = loadedModel(policyConfig(PermissionPreset.DeveloperVelocity))
        model.selectPreset(PermissionPreset.FullCustody)
        showPolicy(model)

        val developer = rowTexts("permission-policy-preset-developer_velocity")
        assertTrue("Recommended" in developer)
        assertTrue("Saved" in developer)
        assertFalse("Unsaved" in developer)

        val custody = rowTexts("permission-policy-preset-full_custody")
        assertTrue("Unsaved" in custody)
        assertFalse("Recommended" in custody)
        assertFalse("Recommended" in rowTexts("permission-policy-preset-strict_control"))
    }

    @Test fun recommendedTagRemainsAfterEditingASavedDeveloperVelocityDraft() {
        val model = loadedModel(policyConfig(PermissionPreset.DeveloperVelocity))
        model.setConfirmHighRisk(false)
        showPolicy(model)

        val developer = rowTexts("permission-policy-preset-developer_velocity")
        assertTrue("Recommended" in developer)
        assertTrue("Saved" in developer)
        assertFalse("Unsaved" in developer)
        rule.onNodeWithTag("permission-policy-unsaved-banner").assertIsDisplayed()
    }

    @Test fun cleanLegacyMigrationShowsNoBannerAndDisablesReconfirm() {
        val model = loadedModel(
            policyConfig(
                PermissionPreset.Custom,
                migration = PermissionMigrationView(
                    PermissionMigrationSource.LegacyMigration,
                    legacyMixed = false,
                    reconciliationRequired = false,
                ),
                policy = customPolicy(),
            ),
        )
        showPolicy(model)

        rule.onNodeWithTag("permission-policy-migration").assertDoesNotExist()
        rule.onNodeWithTag("permission-policy-reconfirm").assertDoesNotExist()
        rule.onNodeWithTag("permission-policy-downgrade").assertDoesNotExist()
        rule.onNodeWithTag("permission-policy-unsaved-banner").assertDoesNotExist()
        rule.onNodeWithText("Saved on server").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-save").assertIsNotEnabled()
        rule.onNodeWithTag("permission-policy-discard").assertIsNotEnabled()
    }

    @Test fun legacyMigrationNeedingReconciliationShowsBanner() {
        val model = loadedModel(
            policyConfig(
                PermissionPreset.Custom,
                migration = PermissionMigrationView(
                    PermissionMigrationSource.LegacyMigration,
                    legacyMixed = false,
                    reconciliationRequired = true,
                ),
                policy = customPolicy(),
            ),
        )
        showPolicy(model)

        rule.onNodeWithTag("permission-policy-migration").assertIsDisplayed()
        rule.onNodeWithText("Needs confirmation").assertIsDisplayed()
        rule.onNodeWithTag("permission-policy-reconfirm").assertIsEnabled()
        rule.onNodeWithTag("permission-policy-save").assertIsEnabled()
    }

    @Test fun confirmDialogStatesEscalationBoundariesAndInvokesConfirm() {
        val model = loadedModel(policyConfig(PermissionPreset.StrictControl))
        model.selectPreset(PermissionPreset.FullCustody)
        runBlocking { model.save() }
        assertTrue(model.state.value.confirming)
        val pendingState = model.state.value
        var confirmed = false
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                PermissionPolicyConfirmDialog(
                    state = pendingState,
                    onConfirm = { confirmed = true },
                    onDismiss = {},
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("permission-policy-confirm-dialog").assertIsDisplayed()
        rule.onNodeWithText("Allow wider access?").assertIsDisplayed()
        rule.onNodeWithText("Allow and Save").performClick()
        rule.waitForIdle()
        assertTrue(confirmed)
    }

    @Test fun triagePageShowsReadOnlyAutomationSummaryAndOpensPermissions() {
        val fakeTriage = object : AgentTriage {
            val puts = mutableListOf<TriageSwitches>()
            override suspend fun switches() = TriageSwitches(enabled = true)
            override suspend fun put(value: TriageSwitches): TriageSwitches {
                puts += value
                return value
            }
        }
        val fakeAssistant = FakePermissionAssistant(policyConfig(PermissionPreset.DeveloperVelocity))
        var opened = false
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                TriageSettingsPage(
                    triage = fakeTriage,
                    models = null,
                    onBack = {},
                    onModel = {},
                    assistantManagement = fakeAssistant,
                    onOpenPermissions = { opened = true },
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Automation summary").assertIsDisplayed()
        rule.onNodeWithTag("triage-automation-preset").assertIsDisplayed()
        rule.onNodeWithText("Developer velocity").assertIsDisplayed()
        rule.onNodeWithTag("triage-automation-tier").assertIsDisplayed()
        rule.onNodeWithText("Rule allowlist").assertIsDisplayed()
        rule.onNodeWithTag("triage-external-tier").assertIsDisplayed()
        rule.onNodeWithText("Read-only & draft").assertIsDisplayed()
        rule.onNodeWithTag("triage-legacy-orchestration").assertDoesNotExist()

        rule.onNodeWithTag("triage-open-permissions").performClick()
        rule.waitForIdle()
        assertTrue(opened)
        // The summary rows are read-only and never write a policy.
        rule.onNodeWithTag("triage-automation-tier").performClick()
        rule.onNodeWithTag("triage-external-tier").performClick()
        rule.waitForIdle()
        assertTrue(fakeAssistant.updates.isEmpty())
        assertTrue(fakeTriage.puts.isEmpty())
    }

    @Test fun triagePageFallsBackToLegacyOrchestrationOnOlderHubs() {
        val fakeTriage = object : AgentTriage {
            override suspend fun switches() = TriageSwitches(enabled = true)
            override suspend fun put(value: TriageSwitches): TriageSwitches = value
        }
        val fakeAssistant = FakePermissionAssistant(
            AssistantConfig(manager = "assistant", orchestrationPolicy = OrchestrationPolicy.Guided),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                TriageSettingsPage(
                    triage = fakeTriage,
                    models = null,
                    onBack = {},
                    onModel = {},
                    assistantManagement = fakeAssistant,
                    onOpenPermissions = {},
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("triage-legacy-orchestration").assertIsDisplayed()
        rule.onAllNodesWithText("Guided")[0].assertIsDisplayed()
        rule.onNodeWithTag("triage-automation-tier").assertDoesNotExist()
        rule.onNodeWithTag("triage-external-tier").assertDoesNotExist()
    }
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PermissionPolicyCopyParityTest {
    private fun repoRoot(): File =
        generateSequence(File(System.getProperty("persona.repo.root") ?: System.getProperty("user.dir")).absoluteFile) { it.parentFile }
            .firstOrNull { File(it, "android/core/designsystem/src/main/res").isDirectory }
            ?: error("repository root not found")

    private fun strings(root: File, relativePath: String): Map<String, String> {
        val file = File(root, relativePath)
        assertTrue("missing ${file.path}", file.isFile)
        val document = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = document.getElementsByTagName("string")
        val out = LinkedHashMap<String, String>()
        for (index in 0 until nodes.length) {
            val node = nodes.item(index)
            val name = node.attributes.getNamedItem("name")?.nodeValue ?: continue
            out[name] = node.textContent
        }
        return out
    }

    private fun formatSpecifiers(value: String): Set<String> =
        Regex("%\\d+\\$[sd]").findAll(value).map { it.value }.toSet()

    private fun assertCatalogParity(base: String) {
        val root = repoRoot()
        val en = strings(root, "$base/values/strings_permission_policy.xml")
        val zh = strings(root, "$base/values-zh/strings_permission_policy.xml")
        val ja = strings(root, "$base/values-ja/strings_permission_policy.xml")
        assertEquals("en/zh key parity", en.keys, zh.keys)
        assertEquals("en/ja key parity", en.keys, ja.keys)
        assertTrue(en.size > 100)
        for ((key, english) in en) {
            assertTrue("$key English must not be blank", english.isNotBlank())
            assertTrue("$key zh must not be blank", zh.getValue(key).isNotBlank())
            assertTrue("$key ja must not be blank", ja.getValue(key).isNotBlank())
            assertFalse("$key zh must be translated", zh.getValue(key) == english)
            assertFalse("$key ja must be translated", ja.getValue(key) == english)
            assertEquals("$key zh format specifiers", formatSpecifiers(english), formatSpecifiers(zh.getValue(key)))
            assertEquals("$key ja format specifiers", formatSpecifiers(english), formatSpecifiers(ja.getValue(key)))
        }
    }

    @Test fun permissionPolicyCatalogMatchesAcrossEnglishChineseAndJapanese() {
        assertCatalogParity("android/core/designsystem/src/main/res")
    }

    @Test fun settingsHomeCatalogMatchesAcrossLanguagesForUnifiedPermissionsEntries() {
        val root = repoRoot()
        val base = "android/feature/settings/src/main/res"
        val en = strings(root, "$base/values/strings_settings_home.xml")
        val zh = strings(root, "$base/values-zh/strings_settings_home.xml")
        val ja = strings(root, "$base/values-ja/strings_settings_home.xml")
        assertEquals("en/zh key parity", en.keys, zh.keys)
        assertEquals("en/ja key parity", en.keys, ja.keys)
        val required = listOf(
            "settings_home_permissions_title",
            "settings_home_permissions_detail",
            "settings_home_permissions_aliases",
            "settings_home_automation",
            "settings_home_automation_detail",
            "settings_search_automation_aliases",
        )
        for (key in required) {
            assertTrue("$key must exist", key in en)
            assertTrue("$key zh must not be blank", zh.getValue(key).isNotBlank())
            assertTrue("$key ja must not be blank", ja.getValue(key).isNotBlank())
            assertFalse("$key zh must be translated", zh.getValue(key) == en.getValue(key))
            assertFalse("$key ja must be translated", ja.getValue(key) == en.getValue(key))
        }
        // The former "Standing Authorizations" name stays searchable in every language.
        val enFormer = strings(root, "$base/values/strings_standing.xml").getValue("settings_standing_title")
        val zhFormer = strings(root, "$base/values-zh/strings_standing.xml").getValue("settings_standing_title")
        val jaFormer = strings(root, "$base/values-ja/strings_standing.xml").getValue("settings_standing_title")
        assertTrue(en.getValue("settings_home_permissions_aliases").contains(enFormer.lowercase()))
        assertTrue(zh.getValue("settings_home_permissions_aliases").contains(zhFormer))
        assertTrue(ja.getValue("settings_home_permissions_aliases").contains(jaFormer))
    }
}
