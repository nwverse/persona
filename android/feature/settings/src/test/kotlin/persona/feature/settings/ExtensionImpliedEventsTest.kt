package persona.feature.settings

import android.content.res.Resources
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasScrollAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.CatalogExtension
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionField
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.ManagerPins
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/**
 * State and UI tests for revoking legacy implied event grants (`implied_events`) in Settings › Extensions (#19652).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ExtensionImpliedEventsTest {
    @get:Rule val rule = createComposeRule()

    private val res: Resources get() = ApplicationProvider.getApplicationContext<android.content.Context>().resources

    @Before fun choose() = AssistantManagerChoice.choose(null, null, "assistant")
    @After fun reset() { AssistantManagerChoice.reset(); AssistantManagerChoice.forgetItems() }

    private val networkPermission = ExtensionPermission(
        key = "network",
        title = "Network access",
        detail = "api.example.com",
    )
    private val impliedPermission = ExtensionPermission(
        key = ExtensionPermission.KEY_IMPLIED_EVENTS,
        title = "Kept from before: receive these events",
        detail = "agent.needs_you, agent.finished. These events now need a permission.",
    )

    private fun sampleDetail(
        id: String = "implied-ext",
        readOnly: Boolean = false,
        origin: String? = null,
        permissions: List<ExtensionPermission> = listOf(networkPermission, impliedPermission),
    ) = ExtensionDetail(
        extension = HubExtension(
            id = id,
            name = "Implied Events Extension",
            kind = "events",
            status = "running",
            version = "1.0.0",
            source = if (readOnly) "hub.json" else "installed",
            enabled = true,
        ),
        origin = origin,
        readOnly = readOnly,
        form = listOf(ExtensionField("note", "string", title = "Note")),
        config = buildJsonObject { put("note", "initial") },
        permissions = permissions,
    )

    private class RecordingFeedback : AppFeedback {
        val notices = mutableListOf<String>()
        override fun failure(error: Throwable, operation: Boolean): Boolean = false
        override fun notice(message: String): Boolean {
            notices += message
            return true
        }
    }

    private class FakeImpliedEventsApi(
        var current: ExtensionDetail,
        var fullRights: Boolean = true,
    ) : ExtensionApiStub() {
        var rightsChecks = 0
        val revokeCalls = mutableListOf<Pair<String, String?>>()
        val revokePins = mutableListOf<ManagerPins?>()
        var revokeFailure: Exception? = null
        var rightsFailure: Exception? = null
        var gate: CompletableDeferred<Unit>? = null
        var entered: CompletableDeferred<Unit>? = null
        var catalogGate: CompletableDeferred<Unit>? = null
        var catalogEntered: CompletableDeferred<Unit>? = null

        override suspend fun extension(id: String): ExtensionDetail = current

        override suspend fun hasFullDeviceRights(): Boolean {
            rightsChecks += 1
            rightsFailure?.let { throw it }
            return fullRights
        }

        override suspend fun catalog(query: String, market: String?, refresh: Boolean): ExtensionCatalog {
            catalogEntered?.complete(Unit)
            catalogGate?.await()
            val marketId = market ?: "example"
            return ExtensionCatalog(
                markets = listOf(ExtensionMarket(marketId)),
                extensions = listOf(CatalogExtension(marketId, id = current.extension.id, version = "1.0.0", upgradable = false)),
            )
        }

        override suspend fun revokeImpliedEvents(id: String, topic: String?): ExtensionDetail {
            revokeCalls += id to topic
            revokePins += currentCoroutineContext()[ManagerPins]
            entered?.complete(Unit)
            gate?.await()
            revokeFailure?.let { throw it }
            current = current.copy(permissions = current.permissions.filterNot { it.key == ExtensionPermission.KEY_IMPLIED_EVENTS })
            return current
        }
    }

    // ---- Model / State tests ----

    @Test fun modelRevokesImpliedEventsRefreshesPermissionsKeepsDraftAndNotifiesChanges() = runBlocking {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true)
        val model = ExtensionModel(api, "implied-ext", res)
        model.load()

        assertTrue(model.state.value.fullDeviceRights)
        assertTrue(model.state.value.canRevokeImpliedEvents)

        // Edit an unrelated form field before revoking: the unsaved draft must survive.
        model.edit(listOf("note"), JsonPrimitive("unsaved draft"))
        assertTrue(model.state.value.dirty)

        val changed = CompletableDeferred<Unit>()
        val watcher = launch(start = CoroutineStart.UNDISPATCHED) {
            ExtensionChanges.of(api).first()
            changed.complete(Unit)
        }

        assertTrue(model.revokeImpliedEvents())
        withTimeout(2_000) { changed.await() }
        watcher.cancel()

        assertEquals(listOf("implied-ext" to null), api.revokeCalls)
        assertEquals(listOf("network"), model.state.value.detail?.permissions?.map { it.key })
        assertFalse(model.state.value.canRevokeImpliedEvents)
        assertEquals(JsonPrimitive("unsaved draft"), model.state.value.draft["note"])
        assertNull(model.state.value.error)
    }

    @Test fun modelPassesTopicToApiWhenRevokingSingleTopic() = runBlocking {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true)
        val model = ExtensionModel(api, "implied-ext", res)
        model.load()

        assertTrue(model.revokeImpliedEvents(topic = "inbox.changed"))
        assertEquals(listOf("implied-ext" to "inbox.changed"), api.revokeCalls)
    }

    @Test fun modelBlocksRevokeOnRestrictedDevicesAndReadOnlyExtensions() = runBlocking {
        val restrictedApi = FakeImpliedEventsApi(sampleDetail(), fullRights = false)
        val restrictedModel = ExtensionModel(restrictedApi, "implied-ext", res)
        restrictedModel.load()
        assertEquals(1, restrictedApi.rightsChecks)
        assertFalse(restrictedModel.state.value.fullDeviceRights)
        assertFalse(restrictedModel.state.value.canRevokeImpliedEvents)
        assertFalse(restrictedModel.revokeImpliedEvents())
        assertTrue(restrictedApi.revokeCalls.isEmpty())

        // Rights probe failure also fails closed.
        val failingProbeApi = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            rightsFailure = IllegalStateException("offline")
        }
        val failingProbeModel = ExtensionModel(failingProbeApi, "implied-ext", res)
        failingProbeModel.load()
        assertFalse(failingProbeModel.state.value.fullDeviceRights)
        assertFalse(failingProbeModel.state.value.canRevokeImpliedEvents)
        assertFalse(failingProbeModel.revokeImpliedEvents())
        assertTrue(failingProbeApi.revokeCalls.isEmpty())

        // hub.json read-only extensions skip the probe and never expose revoke.
        val readOnlyExtApi = FakeImpliedEventsApi(sampleDetail(readOnly = true), fullRights = true)
        val readOnlyExtModel = ExtensionModel(readOnlyExtApi, "implied-ext", res)
        readOnlyExtModel.load()
        assertEquals(0, readOnlyExtApi.rightsChecks)
        assertFalse(readOnlyExtModel.state.value.canRevokeImpliedEvents)
        assertFalse(readOnlyExtModel.revokeImpliedEvents())
        assertTrue(readOnlyExtApi.revokeCalls.isEmpty())
    }

    @Test fun modelHandles403DegradesWriteAffordanceAndKeepsPermissionRow() = runBlocking {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            revokeFailure = HubFailure(
                kind = HubError.PairingExpired, // uncoded 403 must still report forbidden, not pairing expired
                message = "HTTP 403",
                status = 403,
            )
        }
        val model = ExtensionModel(api, "implied-ext", res)
        model.load()
        assertTrue(model.state.value.canRevokeImpliedEvents)

        assertFalse(model.revokeImpliedEvents())
        assertFalse(model.state.value.fullDeviceRights)
        assertFalse(model.state.value.canRevokeImpliedEvents)
        assertEquals(listOf("network", ExtensionPermission.KEY_IMPLIED_EVENTS), model.state.value.detail?.permissions?.map { it.key })
        val expected = res.getString(
            R.string.settings_ext_implied_events_stop_failed,
            res.getString(R.string.settings_ext_implied_events_stop_forbidden),
        )
        assertEquals(expected, model.state.value.error)
    }

    @Test fun modelHandlesOlderHub404AndUnsupportedFallbackGracefully() = runBlocking {
        val api404 = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            revokeFailure = HubFailure(kind = HubError.Server, message = "HTTP 404", status = 404, code = null)
        }
        val model404 = ExtensionModel(api404, "implied-ext", res)
        model404.load()

        assertFalse(model404.revokeImpliedEvents())
        assertEquals(listOf("network", ExtensionPermission.KEY_IMPLIED_EVENTS), model404.state.value.detail?.permissions?.map { it.key })
        val expectedUnsupported = res.getString(
            R.string.settings_ext_implied_events_stop_failed,
            res.getString(R.string.settings_ext_implied_events_stop_unsupported),
        )
        assertEquals(expectedUnsupported, model404.state.value.error)

        // UnsupportedOperationException from default interface / older adapter produces the same clear fallback.
        val apiUnsupported = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            revokeFailure = UnsupportedOperationException("not supported")
        }
        val modelUnsupported = ExtensionModel(apiUnsupported, "implied-ext", res)
        modelUnsupported.load()
        assertFalse(modelUnsupported.revokeImpliedEvents())
        assertEquals(expectedUnsupported, modelUnsupported.state.value.error)
    }

    @Test fun modelIgnoresDuplicateRevokeWhileRequestInFlight() = runBlocking {
        val entered = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            this.entered = entered
            this.gate = gate
        }
        val model = ExtensionModel(api, "implied-ext", res)
        model.load()

        val first = async { model.revokeImpliedEvents() }
        entered.await()
        assertTrue(model.state.value.revokingImpliedEvents)
        assertFalse(model.revokeImpliedEvents())
        gate.complete(Unit)
        assertTrue(first.await())

        assertEquals(1, api.revokeCalls.size)
        assertFalse(model.state.value.revokingImpliedEvents)
    }

    // ---- Compose UI tests ----

    @Test fun uiShowsStopOnlyOnImpliedEventsRowAndCancelsWithoutDeleting() {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true)
        val feedback = RecordingFeedback()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                PersonaTheme(darkTheme = false, reduceMotion = true) {
                    ExtensionPage(api, "implied-ext", onBack = {})
                }
            }
        }
        rule.waitUntil { api.rightsChecks > 0 }
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-network").assertExists()
        rule.onNodeWithTag("permission-implied_events").assertIsDisplayed()
        rule.onNodeWithTag("permission-implied-events-stop").assertIsDisplayed().assertIsEnabled().performClick()

        val expectedTitle = res.getString(R.string.settings_ext_implied_events_stop_title, "Implied Events Extension")
        val expectedBody = res.getString(R.string.settings_ext_implied_events_stop_body)
        rule.onNodeWithText(expectedTitle).assertIsDisplayed()
        rule.onNodeWithText(expectedBody).assertIsDisplayed()

        // Cancel closes the dialog and does not issue DELETE.
        rule.onNodeWithText(res.getString(persona.core.designsystem.R.string.designsystem_cancel)).performClick()
        rule.waitForIdle()
        rule.onNodeWithText(expectedTitle).assertDoesNotExist()
        assertTrue(api.revokeCalls.isEmpty())
        rule.onNodeWithTag("permission-implied_events").assertIsDisplayed()
    }

    @Test fun uiConfirmRevokesRemovesRowPreservesManagerPinAndShowsNotice() {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true)
        val feedback = RecordingFeedback()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                PersonaTheme(darkTheme = false, reduceMotion = true) {
                    ExtensionPage(api, "implied-ext", onBack = {}, manager = "work")
                }
            }
        }
        rule.waitUntil { api.rightsChecks > 0 }
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-implied-events-stop").performClick()

        val stopLabel = res.getString(R.string.settings_ext_implied_events_stop)
        // Dialog confirm button is the second node with the Stop label (row button + dialog confirm button).
        val stopNodes = rule.onAllNodesWithText(stopLabel)
        stopNodes[stopNodes.fetchSemanticsNodes().lastIndex].performClick()
        rule.waitUntil { api.revokeCalls.isNotEmpty() }
        rule.waitForIdle()

        assertEquals(listOf("implied-ext" to null), api.revokeCalls)
        assertEquals("work", api.revokePins.single()?.manager(listOf("extensions", "implied-ext", "-", "implied-events")))
        rule.onNodeWithTag("permission-implied_events").assertDoesNotExist()
        rule.onNodeWithTag("permission-network").assertExists()
        assertEquals(listOf(res.getString(R.string.settings_ext_implied_events_stopped)), feedback.notices)
    }

    @Test fun uiHidesStopButtonForRestrictedDeviceAndReadOnlyExtension() {
        val restrictedApi = FakeImpliedEventsApi(sampleDetail(), fullRights = false)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                ExtensionPage(restrictedApi, "implied-ext", onBack = {})
            }
        }
        rule.waitUntil { restrictedApi.rightsChecks > 0 }
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-implied_events").assertIsDisplayed()
        rule.onNodeWithTag("permission-implied-events-stop").assertDoesNotExist()
    }

    @Test fun uiHidesStopButtonForReadOnlyExtensionEvenOnFullRightsDevice() {
        val readOnlyExtApi = FakeImpliedEventsApi(sampleDetail(readOnly = true), fullRights = true)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                ExtensionPage(readOnlyExtApi, "implied-ext", onBack = {})
            }
        }
        rule.waitUntil {
            try {
                rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
                true
            } catch (_: AssertionError) {
                false
            }
        }
        rule.onNodeWithTag("permission-implied_events").assertIsDisplayed()
        rule.onNodeWithTag("permission-implied-events-stop").assertDoesNotExist()
        assertEquals(0, readOnlyExtApi.rightsChecks)
    }

    @Test fun uiShowsFeedbackAndHidesStopOn403Failure() {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            revokeFailure = HubFailure(kind = HubError.Server, message = "read-only device", status = 403, code = "forbidden")
        }
        val feedback = RecordingFeedback()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                PersonaTheme(darkTheme = false, reduceMotion = true) {
                    ExtensionPage(api, "implied-ext", onBack = {})
                }
            }
        }
        rule.waitUntil { api.rightsChecks > 0 }
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-implied-events-stop").performClick()

        val stopLabel = res.getString(R.string.settings_ext_implied_events_stop)
        val stopNodes = rule.onAllNodesWithText(stopLabel)
        stopNodes[stopNodes.fetchSemanticsNodes().lastIndex].performClick()
        rule.waitUntil { feedback.notices.isNotEmpty() }
        rule.waitForIdle()

        val expectedNotice = res.getString(R.string.settings_ext_implied_events_stop_failed, "read-only device")
        assertEquals(listOf(expectedNotice), feedback.notices)
        rule.onNodeWithTag("permission-implied_events").assertIsDisplayed()
        rule.onNodeWithTag("permission-implied-events-stop").assertDoesNotExist()
    }

    @Test fun uiShowsClearFallbackOnOlderHub404Failure() {
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            revokeFailure = HubFailure(kind = HubError.Server, message = "HTTP 404", status = 404, code = null)
        }
        val feedback = RecordingFeedback()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                PersonaTheme(darkTheme = false, reduceMotion = true) {
                    ExtensionPage(api, "implied-ext", onBack = {})
                }
            }
        }
        rule.waitUntil { api.rightsChecks > 0 }
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-implied-events-stop").performClick()

        val stopLabel = res.getString(R.string.settings_ext_implied_events_stop)
        val stopNodes = rule.onAllNodesWithText(stopLabel)
        stopNodes[stopNodes.fetchSemanticsNodes().lastIndex].performClick()
        rule.waitUntil { feedback.notices.isNotEmpty() }
        rule.waitForIdle()

        val expectedNotice = res.getString(
            R.string.settings_ext_implied_events_stop_failed,
            res.getString(R.string.settings_ext_implied_events_stop_unsupported),
        )
        assertEquals(listOf(expectedNotice), feedback.notices)
        rule.onNodeWithTag("permission-implied_events").assertIsDisplayed()
        assertNotNull(api.revokeCalls.singleOrNull())
    }

    @Test fun uiDisablesConfirmWhileDeleteRequestIsInFlight() {
        val entered = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        val api = FakeImpliedEventsApi(sampleDetail(), fullRights = true).apply {
            this.entered = entered
            this.gate = gate
        }
        val feedback = RecordingFeedback()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                PersonaTheme(darkTheme = false, reduceMotion = true) {
                    ExtensionPage(api, "implied-ext", onBack = {})
                }
            }
        }
        rule.waitUntil { api.rightsChecks > 0 }
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-implied-events-stop").performClick()

        val stopLabel = res.getString(R.string.settings_ext_implied_events_stop)
        val stopNodes = rule.onAllNodesWithText(stopLabel)
        val confirmIndex = stopNodes.fetchSemanticsNodes().lastIndex
        stopNodes[confirmIndex].performClick()
        rule.waitUntil { entered.isCompleted }

        // While DELETE is pending, cancel is disabled and no second request is sent.
        rule.onNodeWithText(res.getString(persona.core.designsystem.R.string.designsystem_cancel)).assertIsNotEnabled()
        assertEquals(1, api.revokeCalls.size)

        gate.complete(Unit)
        rule.waitUntil { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        assertEquals(1, api.revokeCalls.size)
        rule.onNodeWithTag("permission-implied_events").assertDoesNotExist()
    }

    @Test fun uiDisablesStopButtonWhileCheckingForUpdatesAndReenablesAfterwards() {
        val catalogEntered = CompletableDeferred<Unit>()
        val catalogGate = CompletableDeferred<Unit>()
        val api = FakeImpliedEventsApi(sampleDetail(origin = "market:example/implied-ext"), fullRights = true).apply {
            this.catalogEntered = catalogEntered
            this.catalogGate = catalogGate
        }
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                ExtensionPage(api, "implied-ext", onBack = {})
            }
        }
        rule.waitUntil { api.rightsChecks > 0 }

        val checkUpdatesLabel = res.getString(R.string.settings_extension_check)
        rule.onNode(hasScrollAction()).performScrollToNode(hasText(checkUpdatesLabel))
        rule.onNodeWithText(checkUpdatesLabel).performClick()
        rule.waitUntil { catalogEntered.isCompleted }

        // While Check for updates is running, the implied_events Stop button must stay disabled.
        rule.onNode(hasScrollAction()).performScrollToNode(hasTestTag("permission-implied_events"))
        rule.onNodeWithTag("permission-implied-events-stop").assertIsDisplayed().assertIsNotEnabled()
        assertTrue(api.revokeCalls.isEmpty())

        catalogGate.complete(Unit)
        rule.waitUntil {
            try {
                rule.onNodeWithTag("permission-implied-events-stop").assertIsEnabled()
                true
            } catch (_: AssertionError) {
                false
            }
        }
        assertTrue(api.revokeCalls.isEmpty())
    }

    @Test fun uiConfirmDialogDisablesConfirmWhileCheckingForUpdates() {
        val baseState = ExtensionState(
            detail = sampleDetail(origin = "market:example/implied-ext"),
            fullDeviceRights = true,
        )
        var dialogState by mutableStateOf(baseState.copy(updates = ExtensionSettingsUpdates(checking = true)))
        var confirms = 0
        var dismissals = 0
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                StopImpliedEventsConfirmDialog(
                    extensionName = "Implied Events Extension",
                    state = dialogState,
                    onDismiss = { dismissals += 1 },
                    onConfirm = { confirms += 1 },
                )
            }
        }
        val stopLabel = res.getString(R.string.settings_ext_implied_events_stop)
        assertFalse(canConfirmStopImpliedEvents(dialogState))
        rule.onNodeWithText(stopLabel).assertIsDisplayed().assertIsNotEnabled()
        rule.onNodeWithText(stopLabel).performClick()
        rule.waitForIdle()
        assertEquals(0, confirms)
        assertEquals(0, dismissals)

        // Once the update check completes, confirm becomes enabled and invokes onConfirm.
        dialogState = baseState.copy(updates = ExtensionSettingsUpdates(checking = false))
        rule.waitForIdle()
        assertTrue(canConfirmStopImpliedEvents(dialogState))
        rule.onNodeWithText(stopLabel).assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(1, confirms)
    }
}
