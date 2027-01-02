package persona.feature.settings

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performSemanticsAction
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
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
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ModelCatalog
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionTier
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.PermissionPolicyWrites

/**
 * The server saves a permission only when the request names its assistant, the default one included. The 3+1 page and the
 * four tiers an older hub gets both save to the assistant whose settings they loaded, and to no other.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class AgentPermissionsOwnerTest {
    @get:Rule val rule = createComposeRule()

    /** The assistant picked in the app (null: the default, which its client does not name) and the owner of its settings. */
    private val selections = listOf(null to "assistant", "work" to "work")

    /** The owner the page's settings name before and after the default changes; null: that hub names none. */
    private val switches = listOf("assistant" to "work", null to "work", "assistant" to null)

    private fun show(models: ModelConfiguration? = null, management: () -> AssistantManagement) = rule.setContent {
        PersonaTheme(reduceMotion = true) {
            Box(Modifier.width(400.dp).height(1200.dp)) {
                StandingAuthorizationsPage(
                    NoGrants, emptyList(), onBack = {}, models = models, assistantManagement = management(),
                )
            }
        }
    }

    /** A catalog with a [tier], which names no assistant; it cannot be read while [fails]. */
    private class Catalog(var tier: PermissionTier? = PermissionTier.Auto) : ModelConfiguration by unexpected() {
        var fails = false
        override suspend fun catalog(): ModelCatalog {
            if (fails) throw HubFailure(HubError.Server, status = 503)
            return ModelCatalog(permissionTier = tier)
        }
    }

    @Test fun tierIsSavedToTheLoadedAssistantAndReadBack() = runBlocking {
        for ((selected, owner) in selections) {
            val hub = TwoAssistants(::tierSettings)
            val page = AgentPermissionsModel(models = null, assistant = hub.client(selected))
            page.load()

            page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = false)
            assertTrue("Full access is not sent before it is confirmed", hub.writes.isEmpty())

            page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = true)
            assertEquals(
                listOf(owner to AssistantConfigUpdate(permissionTier = PermissionTier.FullAccess, confirmAutonomous = true)),
                hub.writes,
            )
            assertFalse(page.state.value.noticeError)

            val reopened = AgentPermissionsModel(models = null, assistant = hub.client(selected))
            reopened.load()
            assertEquals(PermissionTier.FullAccess, reopened.state.value.unifiedTier)
            assertEquals(PermissionTier.Default, hub.savedByOther(owner).permissionTier)
        }
    }

    @Test fun policyIsSavedToTheLoadedAssistantAndReadBack() = runBlocking {
        for ((selected, owner) in selections) {
            val hub = TwoAssistants(::policySettings)
            val page = PermissionPolicyModel(hub.client(selected))
            page.load()
            page.selectPreset(PermissionPreset.FullCustody)

            page.save()
            assertTrue(page.state.value.confirming)
            page.cancelEscalation()
            assertTrue("a cancelled confirmation sends nothing", hub.writes.isEmpty())

            page.save()
            page.confirmEscalation()
            assertEquals(
                listOf(owner to AssistantConfigUpdate(
                    permissionPolicy = PermissionPolicyWrite.Preset(PermissionPreset.FullCustody), confirmAutonomous = true,
                )),
                hub.writes,
            )
            assertFalse(page.state.value.noticeError)

            val reopened = PermissionPolicyModel(hub.client(selected))
            reopened.load()
            assertEquals(PermissionPreset.FullCustody, reopened.state.value.savedPreset)
            assertEquals(PermissionPreset.StrictControl, hub.savedByOther(owner).permissionPolicy?.preset)
        }
    }

    @Test fun aSaveDoesNotFollowADefaultThatChangedAfterTheSettingsWereLoaded() = runBlocking {
        val tiers = TwoAssistants(::tierSettings)
        val tierPage = AgentPermissionsModel(models = null, assistant = tiers.client())
        tierPage.load()
        tiers.default = "work"
        tierPage.saveUnifiedTier(PermissionTier.AcceptEdits, confirmFullAccess = false)
        assertEquals(listOf("assistant"), tiers.writes.map { it.first })
        assertEquals(PermissionTier.Default, tiers.saved.getValue("work").permissionTier)

        val policies = TwoAssistants(::policySettings)
        val policyPage = PermissionPolicyModel(policies.client())
        policyPage.load()
        policies.default = "work"
        policyPage.downgradeToStrictControl()
        assertEquals(listOf("assistant"), policies.writes.map { it.first })
    }

    @Test fun aRefreshFromAnotherAssistantDropsTheUnsavedPolicyAndItsConfirmation() = runBlocking {
        val hub = TwoAssistants(::policySettings)
        val page = PermissionPolicyModel(hub.client())
        page.load()
        page.selectPreset(PermissionPreset.FullCustody)
        page.save()
        assertTrue(page.state.value.confirming)

        page.load()
        assertTrue("the same assistant's refresh keeps the open confirmation", page.state.value.confirming)
        assertTrue(page.state.value.dirty)

        hub.default = "work"
        page.load()
        assertFalse(page.state.value.confirming)
        assertFalse(page.state.value.dirty)
        page.confirmEscalation()
        page.save()
        assertTrue("one assistant's choice is never saved to another", hub.writes.isEmpty())
    }

    @Test fun settingsThatStartOrStopNamingTheirOwnerDropTheUnsavedPolicyAndItsConfirmation() = runBlocking {
        for ((before, after) in listOf("assistant" to null, null to "assistant")) {
            val hub = TwoAssistants(::policySettings)
            fun answerAs(owner: String?) { hub.saved["assistant"] = policySettings("assistant").copy(manager = owner) }
            answerAs(before)
            val page = PermissionPolicyModel(hub.client())
            page.load()
            page.selectPreset(PermissionPreset.FullCustody)
            page.save()
            page.load()
            assertTrue("$before again keeps the open confirmation", page.state.value.confirming)

            answerAs(after)
            page.load()
            assertFalse("$before to $after", page.state.value.confirming)
            assertFalse("$before to $after", page.state.value.dirty)
            page.downgradeToStrictControl()
            assertEquals("the save names the owner this answer named, if any", listOf(after), hub.writes.map { it.first })
        }
    }

    @Test fun settingsThatNameNoOwnerAreNotGivenOneAndARefusalKeepsTheSavedPermission() = runBlocking {
        val tiers = TwoAssistants { tierSettings(it).copy(manager = null) }
        val tierPage = AgentPermissionsModel(models = null, assistant = tiers.client())
        tierPage.load()
        tierPage.saveUnifiedTier(PermissionTier.AcceptEdits, confirmFullAccess = false)
        assertEquals("sent once, as the page's client sends it", listOf<String?>(null), tiers.writes.map { it.first })
        assertEquals(PermissionTier.Default, tierPage.state.value.unifiedTier)
        assertTrue(tierPage.state.value.noticeError)
        assertFalse(tierPage.state.value.saving)

        val policies = TwoAssistants { policySettings(it).copy(manager = null) }
        val policyPage = PermissionPolicyModel(policies.client())
        policyPage.load()
        policyPage.downgradeToStrictControl()
        assertEquals(listOf<String?>(null), policies.writes.map { it.first })
        assertEquals(PermissionPreset.StrictControl, policyPage.state.value.savedPreset)
        assertNull(policyPage.state.value.pendingConfirmation)
        assertTrue(policyPage.state.value.noticeError)
    }

    @Test fun anAnswerForThePreviousAssistantIsNotAppliedToTheOneShownNow() = runBlocking {
        val askToConfirm = HubFailure(
            HubError.Server, status = 400, code = PermissionPolicyWrites.PERMISSION_POLICY_CONFIRMATION_REQUIRED,
        )
        for (refusal in listOf(null, askToConfirm, HubFailure(HubError.Server, status = 400))) {
            for (switched in listOf(false, true)) {
                val hub = TwoAssistants { policySettings(it, PermissionPreset.FullCustody) }
                val page = PermissionPolicyModel(hub.client())
                page.load()
                page.selectPreset(PermissionPreset.DeveloperVelocity)
                hub.duringWrite = {
                    if (switched) hub.default = "work"
                    page.load()
                    // From here a refresh fails, so nothing repairs the next assistant's page.
                    if (switched) hub.beforeRead = { throw HubFailure(HubError.Server, status = 503) }
                    refusal?.let { throw it }
                }
                page.save()

                val case = "switched=$switched refusal=${refusal?.code ?: refusal?.status}"
                val shown = page.state.value
                assertEquals(case, listOf("assistant"), hub.writes.map { it.first })
                assertFalse(case, shown.saving)
                assertEquals(case, if (switched) "work" else "assistant", shown.manager)
                assertEquals(case, !switched && refusal === askToConfirm, shown.confirming)
                if (!switched) continue
                assertEquals(case, PermissionPreset.FullCustody, shown.savedPreset)
                assertNull(case, shown.notice)
                page.confirmEscalation()
                assertEquals("$case: nothing is left to confirm", 1, hub.writes.size)
            }
        }
    }

    @Test fun aLateTierAnswerLeavesTheAssistantShownNowAlone() = runBlocking {
        for ((before, after) in switches) for (answer in listOf("saved", "unconfirmed", "refused")) {
            val case = "$before to $after, $answer"
            val hub = TwoAssistants(::tierSettings)
            hub.ownerRequired = before != null && after != null
            hub.saved["assistant"] = tierSettings("assistant").copy(manager = before)
            hub.saved["work"] = tierSettings("work").copy(manager = after, permissionTier = PermissionTier.AcceptEdits)
            val page = AgentPermissionsModel(models = null, assistant = hub.client())
            page.load()
            hub.duringWrite = {
                hub.default = "work"
                page.load()
                // From here a refresh fails, so nothing repairs the new assistant's settings if they are replaced.
                hub.beforeRead = { throw HubFailure(HubError.Server, status = 503) }
                if (answer == "refused") throw HubFailure(HubError.Server, status = 400)
            }
            if (answer == "unconfirmed") hub.echo = { it.copy(permissionTier = PermissionTier.Default) }
            page.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false)

            val shown = page.state.value
            assertEquals(case, listOf(before), hub.writes.map { it.first })
            assertEquals(case, after, shown.config?.manager)
            assertEquals(case, PermissionTier.AcceptEdits, shown.unifiedTier)
            assertNull(case, shown.notice)
            assertNull(case, shown.loadError)
            assertFalse(case, shown.saving)

            hub.duringWrite = {}
            hub.echo = { it }
            page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = false)
            assertEquals("$case: Full access still asks first", 1, hub.writes.size)
            page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = true)
            assertEquals(case, listOf(before, after), hub.writes.map { it.first })
        }
    }

    /** Who handles confirmation requests is on the same page. Its answer holds all settings of its assistant, the tier too. */
    @Test fun aLateSupervisionAnswerLeavesThePermissionOfTheAssistantShownNowAlone() = runBlocking {
        for ((before, after) in switches) for (answer in listOf("saved", "refused")) {
            val case = "$before to $after, $answer"
            val hub = TwoAssistants { tierSettings(it).copy(agentCardSupervision = "main_only") }
            hub.ownerRequired = before != null && after != null
            hub.saved["assistant"] = hub.saved.getValue("assistant").copy(manager = before)
            hub.saved["work"] = hub.saved.getValue("work").copy(manager = after, permissionTier = PermissionTier.AcceptEdits)
            val page = AgentPermissionsModel(models = null, assistant = hub.client())
            page.load()
            hub.duringWrite = {
                hub.default = "work"
                page.load()
                if (answer == "refused") throw HubFailure(HubError.Server, status = 400)
            }
            page.saveSupervisionScope("all")

            val shown = page.state.value
            assertEquals(case, after, shown.config?.manager)
            assertEquals(case, PermissionTier.AcceptEdits, shown.unifiedTier)
            assertEquals(case, "main_only", shown.supervisionScope)
            assertNull(case, shown.notice)
            assertFalse(case, shown.saving)

            hub.duringWrite = {}
            page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = false)
            page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = true)
            assertEquals(case, listOf(before, after), hub.writes.map { it.first })
            assertEquals(case, PermissionTier.Default, hub.saved.getValue("assistant").permissionTier)
        }
    }

    @Test fun aSupervisionChoiceIsSavedOnlyForTheAssistantItWasMadeFor() = runBlocking {
        val hub = TwoAssistants { tierSettings(it).copy(agentCardSupervision = "main_only") }
        val page = AgentPermissionsModel(models = null, assistant = hub.client())
        page.load()
        val shown = page.state.value
        hub.default = "work"
        page.saveSupervisionScope("all", shown = shown)
        assertEquals("the default changed after the page was loaded", listOf("assistant"), hub.writes.map { it.first })
        assertEquals("all", page.state.value.supervisionScope)
        assertEquals("main_only", hub.saved.getValue("work").agentCardSupervision)

        page.load()
        page.saveSupervisionScope("off", shown = shown)
        assertEquals("the page that was tapped showed another assistant", 1, hub.writes.size)
    }

    @Test fun aRefreshOvertakenByANewerOneChangesNothing() = runBlocking {
        for (fails in listOf(false, true)) {
            val hub = TwoAssistants(::tierSettings)
            val page = AgentPermissionsModel(models = null, assistant = hub.client())
            page.load()
            val arrival = CompletableDeferred<Unit>()
            hub.afterRead = { arrival.await(); if (fails) throw HubFailure(HubError.Server, status = 503) }
            val save = launch(start = CoroutineStart.UNDISPATCHED) {
                page.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false)
            }
            // The save is done and its own refresh is still out when a newer one brings in the next assistant.
            assertEquals(PermissionTier.Auto, hub.saved.getValue("assistant").permissionTier)
            hub.afterRead = {}
            hub.default = "work"
            page.load()
            arrival.complete(Unit)
            save.join()

            val shown = page.state.value
            assertEquals("fails=$fails", "work", shown.config?.manager)
            assertEquals("fails=$fails", PermissionTier.Default, shown.unifiedTier)
            assertNull("fails=$fails: the last save was not this assistant's", shown.notice)
            assertNull("fails=$fails", shown.loadError)
            assertFalse("fails=$fails", shown.loading || shown.saving)
        }
    }

    @Test fun aRefreshFromBeforeASaveDoesNotBringTheOldPermissionBack() = runBlocking {
        for ((selected, _) in selections) {
            val tiers = TwoAssistants(::tierSettings)
            val tierPage = AgentPermissionsModel(models = null, assistant = tiers.client(selected))
            tierPage.load()
            var arrival = CompletableDeferred<Unit>()
            tiers.afterRead = { arrival.await() }
            val tierRead = launch(start = CoroutineStart.UNDISPATCHED) { tierPage.load() }
            tiers.afterRead = {}
            tierPage.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false)
            arrival.complete(Unit)
            tierRead.join()
            assertEquals(PermissionTier.Auto, tierPage.state.value.unifiedTier)

            val policies = TwoAssistants { policySettings(it, PermissionPreset.DeveloperVelocity) }
            val policyPage = PermissionPolicyModel(policies.client(selected))
            policyPage.load()
            arrival = CompletableDeferred()
            policies.afterRead = { arrival.await() }
            val policyRead = launch(start = CoroutineStart.UNDISPATCHED) { policyPage.load() }
            policies.afterRead = {}
            policyPage.downgradeToStrictControl()
            arrival.complete(Unit)
            policyRead.join()
            assertEquals(PermissionPreset.StrictControl, policyPage.state.value.savedPreset)
        }
    }

    @Test fun whatASaveSaidGoesAwayWithItsAssistant() = runBlocking {
        val tiers = TwoAssistants(::tierSettings)
        val tierPage = AgentPermissionsModel(models = null, assistant = tiers.client())
        tierPage.load()
        tierPage.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false)
        assertNotNull(tierPage.state.value.notice)
        tiers.default = "work"
        tierPage.load()
        assertNull(tierPage.state.value.notice)

        val policies = TwoAssistants(::policySettings)
        val policyPage = PermissionPolicyModel(policies.client())
        policyPage.load()
        policyPage.downgradeToStrictControl()
        assertNotNull(policyPage.state.value.notice)
        policies.default = "work"
        policyPage.load()
        assertNull(policyPage.state.value.notice)
    }

    @Test fun aTierChosenOnAPageOfAnotherAssistantOrBeforeLoadingIsNotSaved() = runBlocking {
        val hub = TwoAssistants(::tierSettings)
        val page = AgentPermissionsModel(models = null, assistant = hub.client())
        page.load()
        val shown = page.state.value

        hub.default = "work"
        page.load()
        page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = true, shown = shown)
        val switchedTo = AgentPermissionsModel(models = null, assistant = hub.client("work"))
        switchedTo.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false, shown = shown)
        switchedTo.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false)
        assertTrue(hub.writes.isEmpty())

        page.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = true, shown = page.state.value)
        assertEquals(listOf("work"), hub.writes.map { it.first })
    }

    @Test fun theTierShownComesFromTheSettingsASaveGoesTo() = runBlocking {
        // The default changed between the two reads: the catalog, which names no assistant, has the other one's tier.
        val models = Catalog()
        val hub = TwoAssistants(::tierSettings)
        val page = AgentPermissionsModel(models, hub.client())
        page.load()
        assertEquals(PermissionTier.Default, page.state.value.unifiedTier)
        page.saveUnifiedTier(PermissionTier.Auto, confirmFullAccess = false)
        assertEquals(listOf("assistant"), hub.writes.map { it.first })

        val older = AgentPermissionsModel(models, TwoAssistants { AssistantConfig(manager = it) }.client())
        older.load()
        assertEquals("settings without a tier keep the catalog's", PermissionTier.Auto, older.state.value.unifiedTier)
        assertTrue(older.state.value.unifiedTierExplicit)
    }

    @Test fun aTierPickedWhenOnlyTheCatalogLoadedSaysThatItWasNotSaved() = runBlocking {
        val hub = TwoAssistants(::tierSettings)
        hub.beforeRead = { throw HubFailure(HubError.Server, status = 503) }
        val page = AgentPermissionsModel(Catalog(), hub.client())
        page.load()
        assertEquals("the page offers the catalog's tiers", PermissionTier.Auto, page.state.value.unifiedTier)
        page.saveUnifiedTier(PermissionTier.Default, confirmFullAccess = false)
        assertTrue(hub.writes.isEmpty())
        assertNotNull(page.state.value.notice)
        assertTrue(page.state.value.noticeError)
    }

    @Test fun theNextAssistantIsNotShownWithTheCatalogOfThePreviousOne() = runBlocking {
        // "work" has no tier of its own yet. The hub leaves the field that would say so out.
        val hub = TwoAssistants { tierSettings(it).copy(permissionTierExplicit = if (it == "work") null else true) }
        val models = Catalog()
        val page = AgentPermissionsModel(models, hub.client())
        page.load()
        models.fails = true
        page.load()
        assertEquals("the same assistant keeps its last one", PermissionTier.Auto, page.state.value.catalogPermissionTier)

        hub.default = "work"
        page.load()
        assertFalse(page.state.value.unifiedTierExplicit)
        page.saveUnifiedTier(PermissionTier.Default, confirmFullAccess = false)
        assertEquals("so its first tier can be the one it shows", listOf("work"), hub.writes.map { it.first })
    }

    @Test fun settingsThatCouldNotBeReadAgainAreNotShownWithTheCatalogOfTheNextAssistant() = runBlocking {
        // The reverse: "assistant" has no tier of its own yet, and the catalog already answers for "work", which has.
        val hub = TwoAssistants { tierSettings(it).copy(permissionTierExplicit = null) }
        val models = Catalog(tier = null)
        val page = AgentPermissionsModel(models, hub.client())
        page.load()
        models.tier = PermissionTier.Auto
        hub.beforeRead = { throw HubFailure(HubError.Server, status = 503) }
        page.load()
        assertFalse(page.state.value.unifiedTierExplicit)
        page.saveUnifiedTier(PermissionTier.Default, confirmFullAccess = false)
        assertEquals(listOf("assistant"), hub.writes.map { it.first })
    }

    @Test fun aRefreshFromAnotherAssistantClosesTheFullAccessConfirmationAndSavesNothing() {
        val hub = TwoAssistants(::tierSettings)
        val management = hub.client()
        // Its catalog cannot be read, so the page keeps offering Reload.
        val models = object : ModelConfiguration by unexpected() {}
        show(models) { management }
        /** Starts a reload. Completing the result delivers the other assistant's settings. */
        fun reload(): CompletableDeferred<Unit> {
            val arrival = CompletableDeferred<Unit>()
            rule.runOnIdle { hub.beforeRead = { arrival.await() } }
            rule.onNodeWithText("Reload").performClick()
            return arrival
        }
        fun deliver(arrival: CompletableDeferred<Unit>) = rule.runOnIdle {
            hub.default = if (hub.default == "work") "assistant" else "work"
            arrival.complete(Unit)
        }
        fun chooseFullAccess() {
            rule.onNodeWithTag("unified-permission-tier-bypassPermissions").performClick()
            rule.onNodeWithTag("unified-full-access-confirm").assertIsDisplayed()
        }

        val first = reload()
        chooseFullAccess()
        deliver(first)
        rule.onAllNodesWithTag("unified-full-access-confirm").assertCountEquals(0)

        // The settings have arrived, but the page still shows the previous assistant when the owner taps.
        for (fullAccess in listOf(true, false)) {
            val arrival = reload()
            if (fullAccess) chooseFullAccess()
            rule.mainClock.autoAdvance = false
            deliver(arrival)
            val tapped = if (fullAccess) rule.onNodeWithText("Enable Full access") else rule.onNodeWithTag("unified-permission-tier-auto")
            tapped.performSemanticsAction(SemanticsActions.OnClick)
            rule.mainClock.autoAdvance = true
            rule.onAllNodesWithTag("unified-full-access-confirm").assertCountEquals(0)
            rule.runOnIdle { assertTrue("fullAccess=$fullAccess", hub.writes.isEmpty()) }
        }

        chooseFullAccess()
        rule.onNodeWithText("Enable Full access").performClick()
        rule.runOnIdle { assertEquals(listOf("work"), hub.writes.map { it.first }) }
    }

    /** Pulls to refresh and waits until the hub is asked. Completing the result lets its answer through. */
    private fun refreshOut(hub: TwoAssistants): CompletableDeferred<Unit> {
        val arrival = CompletableDeferred<Unit>()
        var asked = false
        rule.runOnIdle { hub.beforeRead = { asked = true; arrival.await() } }
        rule.pullToRefresh()
        rule.waitUntil(5_000) { asked }
        return arrival
    }

    @Test fun aListOfChoicesClosesWithTheAssistantItWasOpenedFor() {
        val hub = TwoAssistants { policySettings(it).copy(agentCardSupervision = "main_only") }
        val management = hub.client()
        show { management }
        fun closes(row: String, choice: String, next: String) {
            val arrival = refreshOut(hub)
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(row))
            rule.onNodeWithTag(row).performClick()
            rule.onNodeWithText(choice).assertIsDisplayed()

            rule.runOnIdle { hub.default = next; arrival.complete(Unit) }
            rule.onAllNodesWithText(choice).assertCountEquals(0)
        }
        closes("permission-policy-automation-tier", "Full delegation", next = "work")
        closes("agent-perm-supervision", "Supervisor tries all first", next = "assistant")
    }

    @Test fun aPolicyButtonTappedOnThePageOfAnotherAssistantChangesNothing() {
        val hub = TwoAssistants { policySettings(it, PermissionPreset.FullCustody, reconcile = true) }
        val management = hub.client()
        show { management }
        for (button in listOf("reconfirm", "downgrade", "save", "preset-developer_velocity")) {
            val arrival = refreshOut(hub)
            // The next assistant's settings have arrived, but the page still shows the previous one when the owner taps.
            rule.mainClock.autoAdvance = false
            rule.runOnIdle {
                hub.default = if (hub.default == "work") "assistant" else "work"
                arrival.complete(Unit)
            }
            rule.onNodeWithTag("permission-policy-$button").performSemanticsAction(SemanticsActions.OnClick)
            rule.mainClock.autoAdvance = true
            rule.onAllNodesWithTag("permission-policy-unsaved-banner").assertCountEquals(0)
            rule.runOnIdle { assertEquals(button, emptyList<String>(), hub.writes.map { it.first }) }
        }

        rule.onNodeWithTag("permission-policy-downgrade").performClick()
        rule.runOnIdle { assertEquals(listOf(hub.default), hub.writes.map { it.first }) }
    }

    @Config(qualifiers = "w360dp-h740dp-xhdpi")
    @Test fun anOwnerCanCancelConfirmComeBackAndSwitchOnTheFourTierPage() = rule.walk(PermissionPage.FourTiers)

    @Config(qualifiers = "w360dp-h740dp-xhdpi")
    @Test fun anOwnerCanCancelConfirmComeBackAndSwitchOnThePolicyPage() = rule.walk(PermissionPage.ThreePlusOne)

    @Test fun aTierPickedAfterSwitchingAssistantsIsSavedToTheOneShown() {
        val hub = TwoAssistants(::tierSettings)
        var management by mutableStateOf(hub.client())
        show { management }
        rule.waitUntil(5_000) { rule.onAllNodesWithTag("unified-permission-tier-auto").fetchSemanticsNodes().isNotEmpty() }
        rule.runOnIdle { management = hub.client("work") }
        rule.waitUntil(5_000) { rule.onAllNodesWithTag("unified-permission-tier-auto").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("unified-permission-tier-auto").performClick()
        rule.waitUntil(5_000) { hub.writes.isNotEmpty() }
        rule.runOnIdle { assertEquals(listOf("work"), hub.writes.map { it.first }) }
    }

    @Test fun fullAccessConfirmationClosesWhenAnotherAssistantIsShown() {
        val hub = TwoAssistants(::tierSettings)
        var management by mutableStateOf(hub.client())
        show { management }
        fun chooseFullAccess() {
            rule.waitUntil(5_000) {
                rule.onAllNodesWithTag("unified-permission-tier-bypassPermissions").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithTag("unified-permission-tier-bypassPermissions").performClick()
            rule.onNodeWithTag("unified-full-access-confirm").assertIsDisplayed()
        }

        chooseFullAccess()
        rule.runOnIdle { management = hub.client("work") }
        rule.waitForIdle()
        rule.onAllNodesWithTag("unified-full-access-confirm").assertCountEquals(0)
        rule.runOnIdle { assertTrue(hub.writes.isEmpty()) }

        chooseFullAccess()
        rule.onNodeWithText("Enable Full access").performClick()
        rule.waitUntil(5_000) { hub.writes.isNotEmpty() }
        rule.runOnIdle { assertEquals(listOf("work"), hub.writes.map { it.first }) }
    }
}
