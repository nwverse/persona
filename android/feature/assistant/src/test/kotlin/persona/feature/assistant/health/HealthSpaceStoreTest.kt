package persona.feature.assistant.health

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantSpace
import persona.core.contracts.api.HealthApi
import persona.core.contracts.api.HealthCatalogItem
import persona.core.contracts.api.HealthDeviceWorkout
import persona.core.contracts.api.HealthIntakeDraft
import persona.core.contracts.api.HealthIntakeEntry
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthIntakeKindSummary
import persona.core.contracts.api.HealthIntakeMutation
import persona.core.contracts.api.HealthIntakeSnapshot
import persona.core.contracts.api.HealthIntakeTotals
import persona.core.contracts.api.HealthItemId
import persona.core.contracts.api.HealthItemKind
import persona.core.contracts.api.HealthItemSource
import persona.core.contracts.api.HealthItemsStaleException
import persona.core.contracts.api.HealthItemsState
import persona.core.contracts.api.HealthMemoryEntry
import persona.core.contracts.api.HealthReport
import persona.core.contracts.api.HealthReportStatus
import persona.core.contracts.api.HealthRouteUnsupportedException
import persona.core.contracts.api.HealthSpaceConversations
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthTrendsAccessState
import persona.core.contracts.api.HealthTrendsSnapshot
import persona.core.contracts.api.HealthTrendsSource
import persona.core.contracts.api.HealthUploadedFile
import persona.core.contracts.api.HealthWorkoutActivity
import persona.core.contracts.api.HealthWorkoutUpload

@OptIn(ExperimentalCoroutinesApi::class)
class HealthSpaceStoreTest {

    private class FakeHealthApi : HealthApi {
        val calls = mutableListOf<String>()
        val loggedDrafts = mutableListOf<HealthIntakeDraft>()
        val undoneIds = mutableListOf<String>()
        val savedItemCalls = mutableListOf<Pair<List<HealthItemId>, Long>>()
        val deletedReports = mutableListOf<String>()
        val deletedMemories = mutableListOf<String>()
        val submittedWorkouts = mutableListOf<HealthWorkoutUpload>()

        var machineId: String? = "mac-1"
        var chats: List<Session> = listOf(
            Session(machineId = "mac-1", sessionId = "h1", title = "Sleep chat", assistant = true, space = AssistantSpace.HEALTH),
        )
        var itemsState: HealthItemsState = HealthItemsState(
            catalog = listOf(
                HealthCatalogItem(HealthItemId.parse("water"), HealthItemSource.PERSONA),
                HealthCatalogItem(HealthItemId.parse("protein"), HealthItemSource.PERSONA),
                HealthCatalogItem(HealthItemId.parse("strength"), HealthItemSource.PERSONA),
                HealthCatalogItem(HealthItemId.parse("trends"), HealthItemSource.APPLE_HEALTH),
                HealthCatalogItem(HealthItemId.parse("activity"), HealthItemSource.APPLE_HEALTH),
            ),
            items = listOf(
                HealthItemId.parse("water"),
                HealthItemId.parse("strength"),
                HealthItemId.parse("future_cgm"),
                HealthItemId.parse("protein"),
                HealthItemId.parse("trends"),
            ),
            revision = 2L,
            saved = true,
        )
        var intakeSnapshot: HealthIntakeSnapshot = HealthIntakeSnapshot(
            items = listOf(HealthItemId.parse("water"), HealthItemId.parse("protein")),
            water = HealthIntakeKindSummary(today = 500.0, goal = 2000),
            protein = HealthIntakeKindSummary(today = 30.0, goal = 80),
        )
        var reportsList: List<HealthReport> = listOf(
            HealthReport(
                name = "checkup-2026.pdf",
                title = "Annual Physical",
                path = "reports/checkup-2026.pdf",
                recordPath = "records/checkup-2026.md",
                status = HealthReportStatus.RECORDED,
            ),
        )
        var reportRecordText: String = "# Annual Physical\nAll markers normal."
        var memories: List<HealthMemoryEntry> = listOf(
            HealthMemoryEntry(name = "goals.md", title = "Hydration", detail = "2L/day", body = "Drink 2L daily."),
        )

        var gateSpaceLoad: CompletableDeferred<Unit>? = null
        var gateIntakeLog: CompletableDeferred<Unit>? = null
        var spaceFailure: Exception? = null
        /** Held intake / items replies, answered in the order their gates complete (out-of-order networks). */
        val intakeReplies = ArrayDeque<Pair<CompletableDeferred<Unit>, HealthIntakeSnapshot>>()
        val itemsReplies = ArrayDeque<Pair<CompletableDeferred<Unit>, HealthItemsState>>()
        /** Held report / memory / record / upload answers; each answer is computed when its gate opens. */
        val reportsReplies = ArrayDeque<Pair<CompletableDeferred<Unit>, () -> List<HealthReport>>>()
        val memoryReplies = ArrayDeque<Pair<CompletableDeferred<Unit>, () -> List<HealthMemoryEntry>>>()
        var gateRecord: CompletableDeferred<Unit>? = null
        var gateSave: CompletableDeferred<Unit>? = null
        var gateDeleteMemory: CompletableDeferred<Unit>? = null
        var failDelete: Exception? = null
        /** Keep intake writes in [intakeSnapshot] like a hub does; [afterIntakeLog] then plays another device. */
        var persistIntakeWrites = false
        var afterIntakeLog: (() -> Unit)? = null
        var gateUpload: CompletableDeferred<Unit>? = null
        val reportMachines = mutableListOf<String>()
        var serverCupMl: Double = 250.0
        var failNextIntakeLog: Exception? = null
        var failItemsUnsupported: Boolean = false
        var failIntakeUnsupported: Boolean = false
        var staleItemsOnSave: HealthItemsState? = null
        var uploadResult = HealthUploadedFile(path = "reports/annual checkup.pdf", name = "annual checkup.pdf", size = 512L)

        override suspend fun spaceConversations(): HealthSpaceConversations {
            calls += "space"
            gateSpaceLoad?.await()
            spaceFailure?.let { throw it }
            return HealthSpaceConversations(machineId = machineId, conversations = chats)
        }

        override suspend fun items(): HealthItemsState {
            calls += "items"
            if (failItemsUnsupported) throw HealthRouteUnsupportedException()
            itemsReplies.removeFirstOrNull()?.let { (gate, reply) -> gate.await(); return reply }
            return itemsState
        }

        override suspend fun saveItems(items: List<HealthItemId>, revision: Long): HealthItemsState {
            calls += "saveItems"
            gateSave?.await()
            savedItemCalls += items to revision
            staleItemsOnSave?.let { remote ->
                staleItemsOnSave = null
                throw HealthItemsStaleException(remote)
            }
            val next = itemsState.copy(items = items, revision = revision + 1, saved = true)
            itemsState = next
            return next
        }

        override suspend fun intake(days: Int): HealthIntakeSnapshot {
            calls += "intake"
            if (failIntakeUnsupported) throw HealthRouteUnsupportedException()
            intakeReplies.removeFirstOrNull()?.let { (gate, reply) -> gate.await(); return reply }
            return intakeSnapshot
        }

        override suspend fun logIntake(draft: HealthIntakeDraft): HealthIntakeMutation {
            calls += "logIntake"
            loggedDrafts += draft
            failNextIntakeLog?.let { err ->
                failNextIntakeLog = null
                throw err
            }
            gateIntakeLog?.await()
            val delta = draft.amount ?: serverCupMl
            val water = intakeSnapshot.water.today + if (draft.kind == HealthIntakeKind.WATER) delta else 0.0
            val protein = intakeSnapshot.protein.today + if (draft.kind == HealthIntakeKind.PROTEIN) delta else 0.0
            val entry = HealthIntakeEntry(id = draft.id, kind = draft.kind, amount = delta, at = "2026-12-15T10:00:00Z", note = draft.note)
            if (persistIntakeWrites) {
                intakeSnapshot = intakeSnapshot.copy(
                    water = intakeSnapshot.water.copy(today = water),
                    protein = intakeSnapshot.protein.copy(today = protein),
                )
            }
            afterIntakeLog?.invoke()
            return HealthIntakeMutation(entry = entry, today = HealthIntakeTotals(water = water, protein = protein))
        }

        override suspend fun undoIntake(id: String): HealthIntakeMutation {
            calls += "undoIntake"
            undoneIds += id
            return HealthIntakeMutation(
                entry = null,
                today = HealthIntakeTotals(water = intakeSnapshot.water.today, protein = intakeSnapshot.protein.today),
            )
        }

        override suspend fun reports(machineId: String): List<HealthReport> {
            calls += "reports"
            reportMachines += machineId
            reportsReplies.removeFirstOrNull()?.let { (gate, reply) -> gate.await(); return reply() }
            return reportsList
        }

        override suspend fun reportRecord(machineId: String, recordPath: String): String {
            calls += "record"
            gateRecord?.await()
            return reportRecordText
        }

        override suspend fun deleteReport(machineId: String, name: String) {
            calls += "deleteReport"
            reportMachines += machineId
            failDelete?.let { throw it }
            deletedReports += name
            reportsList = reportsList.filterNot { it.name == name }
        }

        override suspend fun uploadReport(
            machineId: String,
            fileName: String,
            bytes: ByteArray,
            contentType: String,
        ): HealthUploadedFile {
            calls += "upload"
            gateUpload?.await()
            return uploadResult
        }

        override suspend fun submitWorkoutReport(report: HealthWorkoutUpload): Boolean {
            calls += "workout"
            submittedWorkouts += report
            return true
        }

        override suspend fun memory(): List<HealthMemoryEntry> {
            calls += "memory"
            memoryReplies.removeFirstOrNull()?.let { (gate, reply) -> gate.await(); return reply() }
            return memories
        }

        override suspend fun deleteMemory(name: String) {
            calls += "deleteMemory"
            gateDeleteMemory?.await()
            failDelete?.let { throw it }
            deletedMemories += name
            memories = memories.filterNot { it.name == name }
        }
    }

    private class FakeTrendsSource(
        var snapshot: HealthTrendsSnapshot = HealthTrendsSnapshot(
            access = HealthTrendsAccessState.PERMISSION_REQUIRED,
            days = 7,
            missingMetrics = listOf(HealthTrendMetricKind.STEPS),
        ),
        var workoutUpload: HealthWorkoutUpload? = null,
    ) : HealthTrendsSource {
        override val permissions: Set<String> = setOf("steps")
        /** One gate per read, consumed in order; a read without one answers at once. */
        val gates = ArrayDeque<CompletableDeferred<Unit>>()
        var readCount = 0

        override suspend fun read(days: Int): HealthTrendsSnapshot {
            readCount += 1
            gates.removeFirstOrNull()?.await()
            return snapshot.copy(days = days)
        }
        override suspend fun buildWorkoutUpload(workout: HealthDeviceWorkout): HealthWorkoutUpload? = workoutUpload
    }

    @Test
    fun switchingDefaultManagerOrHubResetsRemoteStateCancelsLateResponsesAndFencesUndo() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val trends = FakeTrendsSource()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = trends, uuidGenerator = { "uuid-1" })

        val fullFeatures = setOf("health_items", "health_intake")
        store.bindScope("hub-a", "assistant-1", api, fullFeatures, offline = false)
        storeScope.advanceUntilIdle()

        assertEquals("assistant-1", store.state.value.scope.defaultManagerId)
        assertEquals(500.0, store.state.value.intake!!.water.today, 0.01)

        // Log water under assistant-1 -> creates Undo action fenced to generation 1.
        store.logWaterCup()
        storeScope.advanceUntilIdle()
        val undoAction = store.state.value.feedback?.undo
        assertNotNull(undoAction)
        assertEquals(750.0, store.state.value.intake!!.water.today, 0.01)

        // Start a slow space load on assistant-1, then change the hub's default manager to assistant-2.
        val gate = CompletableDeferred<Unit>()
        api.gateSpaceLoad = gate
        store.refreshRemote()
        store.bindScope("hub-a", "assistant-2", api, fullFeatures, offline = false)
        // Remote state must be wiped immediately on default-manager switch.
        assertNull(store.state.value.intake)
        assertNull(store.state.value.reports)
        assertNull(store.state.value.memory)
        assertNull(store.state.value.feedback)

        // Old undo action from assistant-1 MUST be ignored under assistant-2!
        store.undoIntake(undoAction!!)
        assertTrue(api.undoneIds.isEmpty())

        // Release gate and verify assistant-2 data loads cleanly.
        gate.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals("assistant-2", store.state.value.scope.defaultManagerId)
        assertEquals(500.0, store.state.value.intake!!.water.today, 0.01)

        // Switch hub to hub-b -> clears again.
        store.bindScope("hub-b", "assistant-2", api, fullFeatures, offline = true)
        assertNull(store.state.value.intake)
        assertTrue(store.state.value.offline)
    }

    @Test
    fun itemsEditorExcludesStrengthTogglesTrendsVisibilityAndHandles409PreservingHiddenIds() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)

        // Even with health_strength feature enabled on hub, Android editor only offers WATER, PROTEIN, TRENDS.
        store.bindScope(
            "hub-a",
            "assistant",
            api,
            setOf("health_items", "health_intake", "health_strength"),
            offline = false,
        )
        storeScope.advanceUntilIdle()

        assertTrue(store.state.value.showTrendsSection)
        store.openItemsEditor()
        assertTrue(store.state.value.editingItems)
        assertEquals(
            listOf(HealthItemKind.WATER, HealthItemKind.PROTEIN, HealthItemKind.TRENDS),
            store.state.value.editorRows.map { it.id.kind },
        )

        // Toggle TRENDS off and reorder protein above water.
        store.toggleEditorRow(2, enabled = false)
        store.moveEditorRow(1, -1)

        // First save triggers 409 with remote revision 6 containing strength + unknown ID.
        api.staleItemsOnSave = HealthItemsState(
            catalog = api.itemsState.catalog,
            items = listOf(
                HealthItemId.parse("water"),
                HealthItemId.parse("strength"),
                HealthItemId.parse("future_remote_only"),
                HealthItemId.parse("protein"),
                HealthItemId.parse("trends"),
            ),
            revision = 6L,
            saved = true,
        )
        store.saveItemsEditor()
        storeScope.advanceUntilIdle()

        // Editor stays open with conflict flag and adopts remote revision 6.
        assertTrue(store.state.value.editingItems)
        assertTrue(store.state.value.editorConflict)
        assertEquals(6L, store.state.value.itemsState!!.revision)
        assertEquals(6L, store.state.value.editorBase!!.revision)

        // Toggle TRENDS off and reorder protein above water on the refreshed rows, then save.
        store.toggleEditorRow(2, enabled = false)
        store.moveEditorRow(1, -1)
        store.saveItemsEditor()
        storeScope.advanceUntilIdle()

        assertFalse(store.state.value.editingItems)
        assertFalse(store.state.value.showTrendsSection)
        val lastSaved = api.savedItemCalls.last()
        assertEquals(6L, lastSaved.second)
        // strength and future_remote_only stay intact in exact original positions!
        assertEquals(
            listOf("protein", "strength", "future_remote_only", "water"),
            lastSaved.first.map { it.wireValue },
        )
    }

    @Test
    fun failedIntakeLogRollsBackAndRetryReusesExactCallerUuid() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        var seq = 0
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null, uuidGenerator = { "client-uuid-${++seq}" })

        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        api.failNextIntakeLog = RuntimeException("temporary timeout")
        store.logCustomIntake(HealthIntakeKind.PROTEIN, 25.0, "shake")
        storeScope.advanceUntilIdle()

        assertEquals(30.0, store.state.value.intake!!.protein.today, 0.01)
        val retry = store.state.value.feedback?.retry
        assertNotNull(retry)
        assertEquals("client-uuid-1", retry!!.draft.id)

        store.retryIntake(retry)
        storeScope.advanceUntilIdle()
        assertEquals(55.0, store.state.value.intake!!.protein.today, 0.01)
        assertEquals(listOf("client-uuid-1", "client-uuid-1"), api.loggedDrafts.map { it.id })
    }

    @Test
    fun oldHub404DegradesGracefullyWithoutBlockingHealthChatsOrTrends() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi().apply {
            failItemsUnsupported = true
            failIntakeUnsupported = true
        }
        val trends = FakeTrendsSource()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = trends)

        store.bindScope("hub-old", "assistant", api, features = setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        assertFalse(store.state.value.itemsSupported)
        assertFalse(store.state.value.intakeSupported)
        assertTrue(store.state.value.degraded)
        assertEquals(1, store.state.value.chats?.size)
        assertEquals(HealthTrendsAccessState.PERMISSION_REQUIRED, store.state.value.trends?.access)
    }

    @Test
    fun reportReadFailureOversizeUploadWorkoutAndMemoryFlowCorrectly() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val uploadPayload = HealthWorkoutUpload(
            id = "00000000-0000-0000-0000-000000000001",
            title = "Morning Run",
            activity = HealthWorkoutActivity.RUNNING,
            source = "health_connect",
            start = "2026-12-15T06:00:00Z",
            end = "2026-12-15T06:30:00Z",
            enabledAt = "2026-12-15T00:00:00Z",
            durationSeconds = 1800.0,
        )
        val trends = FakeTrendsSource(
            snapshot = HealthTrendsSnapshot(
                access = HealthTrendsAccessState.AVAILABLE,
                days = 7,
                workouts = listOf(
                    HealthDeviceWorkout(
                        id = "w-1",
                        title = "Morning Run",
                        activity = HealthWorkoutActivity.RUNNING,
                        source = "health_connect",
                        start = "2026-12-15T06:00:00Z",
                        end = "2026-12-15T06:30:00Z",
                        durationSeconds = 1800.0,
                        distanceMeters = 5000.0,
                    ),
                ),
            ),
            workoutUpload = uploadPayload,
        )
        val store = HealthSpaceStore(scope = storeScope, trendsSource = trends)

        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        val gen = store.state.value.scopeGeneration
        // File picker read failure & oversize produce immediate feedback banners; stale generation is ignored.
        store.reportFileReadFailed(expectedGeneration = gen)
        assertEquals(HealthFeedbackKind.REPORT_READ_FAILED, store.state.value.feedback?.kind)
        store.reportFileTooLarge(expectedGeneration = gen)
        assertEquals(HealthFeedbackKind.REPORT_TOO_LARGE, store.state.value.feedback?.kind)
        store.reportFileReadFailed(expectedGeneration = gen - 1L)
        assertEquals(HealthFeedbackKind.REPORT_TOO_LARGE, store.state.value.feedback?.kind)

        // Open and read report record, then delete it.
        store.openReport(api.reportsList.first())
        storeScope.advanceUntilIdle()
        assertTrue(store.state.value.openReportRecord!!.contains("Annual Physical"))
        store.deleteOpenReport()
        storeScope.advanceUntilIdle()
        assertEquals(listOf("checkup-2026.pdf"), api.deletedReports)
        assertNull(store.state.value.openReport)

        // Upload report quotes special shell paths (spaces, backticks, single quotes, $, ;) via ComposerMessage.quotePath.
        var promptSent: String? = null
        store.uploadReport(
            fileName = "annual checkup.pdf",
            bytes = byteArrayOf(1, 2, 3),
            contentType = "application/pdf",
            buildPrompt = { quoted -> "Review $quoted" },
            onUploadedPrompt = { promptSent = it },
            expectedGeneration = gen,
        )
        storeScope.advanceUntilIdle()
        assertEquals("Review 'reports/annual checkup.pdf'", promptSent)

        api.uploadResult = HealthUploadedFile(
            path = "reports/lab`a`'b'\$c;d.pdf",
            name = "lab.pdf",
            size = 512L,
        )
        store.uploadReport(
            fileName = "lab.pdf",
            bytes = byteArrayOf(1, 2, 3),
            contentType = "application/pdf",
            buildPrompt = { quoted -> "Review $quoted" },
            onUploadedPrompt = { promptSent = it },
            expectedGeneration = gen,
        )
        storeScope.advanceUntilIdle()
        assertEquals("Review 'reports/lab`a`'\\''b'\\''\$c;d.pdf'", promptSent)

        // Submit workout report marks it submitted.
        store.submitWorkout(trends.snapshot.workouts.first())
        storeScope.advanceUntilIdle()
        assertTrue("w-1" in store.state.value.submittedWorkoutIds)
        assertEquals(1, api.submittedWorkouts.size)

        // Open & delete health memory entry.
        store.openMemory(api.memories.first())
        store.deleteOpenMemory()
        storeScope.advanceUntilIdle()
        assertEquals(listOf("goals.md"), api.deletedMemories)
        assertTrue(store.state.value.memory.orEmpty().isEmpty())
    }

    @Test
    fun reportsUseOnlyTheDefaultManagersListMachineAndNeverAnotherComputer() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        // The default manager's Health list answers without a machine_id. The store takes no computer from the
        // caller, so a shown secondary manager's computer cannot be reached through it.
        val api = FakeHealthApi().apply { machineId = null }
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)

        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        assertEquals(1, store.state.value.chats?.size)
        assertNull(store.state.value.machineId)
        assertTrue(store.state.value.reportsMachineMissing)
        assertFalse("reports" in api.calls)

        // Upload has no computer to reach either.
        store.uploadReport("a.pdf", byteArrayOf(1), "application/pdf", buildPrompt = { it }, onUploadedPrompt = {})
        storeScope.advanceUntilIdle()
        assertFalse("upload" in api.calls)

        // A hub without the Health list, or a failing list with no machine named before in this scope, reaches none.
        val unsupported = FakeHealthApi().apply { spaceFailure = HealthRouteUnsupportedException() }
        store.bindScope("hub-b", "assistant", unsupported, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        assertTrue(store.state.value.reportsMachineMissing)
        assertFalse("reports" in unsupported.calls)

        val failing = FakeHealthApi().apply { spaceFailure = RuntimeException("timeout") }
        store.bindScope("hub-c", "assistant", failing, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        assertFalse("reports" in failing.calls)
        assertEquals("timeout", store.state.value.reportsError)

        // Once the list names the default manager's computer, reports load from it and the notice clears.
        failing.spaceFailure = null
        failing.machineId = "default-mac"
        store.refreshRemote()
        storeScope.advanceUntilIdle()
        assertEquals("default-mac", store.state.value.machineId)
        assertFalse(store.state.value.reportsMachineMissing)
        assertTrue("reports" in failing.calls)
    }

    @Test
    fun anOlderIntakeOrItemsReadThatAnswersLastNeverOverwritesANewerOne() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        // Two health_intake invalidations: the first read is slow and answers after the second.
        val olderIntake = CompletableDeferred<Unit>()
        val newerIntake = CompletableDeferred<Unit>()
        api.intakeReplies += olderIntake to api.intakeSnapshot.copy(water = api.intakeSnapshot.water.copy(today = 100.0))
        api.intakeReplies += newerIntake to api.intakeSnapshot.copy(water = api.intakeSnapshot.water.copy(today = 900.0))
        store.onIntakeInvalidated()
        storeScope.runCurrent()
        store.onIntakeInvalidated()
        storeScope.runCurrent()
        newerIntake.complete(Unit)
        storeScope.runCurrent()
        olderIntake.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(900.0, store.state.value.intake!!.water.today, 0.01)
        assertFalse(store.state.value.intakeLoading)

        // The same for health_items.
        val olderItems = CompletableDeferred<Unit>()
        val newerItems = CompletableDeferred<Unit>()
        api.itemsReplies += olderItems to api.itemsState.copy(revision = 3)
        api.itemsReplies += newerItems to api.itemsState.copy(revision = 4)
        store.onItemsInvalidated()
        storeScope.runCurrent()
        store.onItemsInvalidated()
        storeScope.runCurrent()
        newerItems.complete(Unit)
        storeScope.runCurrent()
        olderItems.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(4L, store.state.value.itemsState!!.revision)
        assertFalse(store.state.value.itemsLoading)

        // A read that started before a record was logged does not undo the record's total when it answers later.
        api.persistIntakeWrites = true
        val beforeWrite = CompletableDeferred<Unit>()
        api.intakeReplies += beforeWrite to api.intakeSnapshot.copy(water = api.intakeSnapshot.water.copy(today = 100.0))
        store.onIntakeInvalidated()
        storeScope.runCurrent()
        store.logWaterCup()
        storeScope.runCurrent()
        val afterWrite = store.state.value.intake!!.water.today
        beforeWrite.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(afterWrite, store.state.value.intake!!.water.today, 0.01)
        assertFalse(store.state.value.intakeLoading)
    }

    @Test
    fun reportAndMemoryReadsStartedBeforeADeleteNeverBringTheDeletedRowBack() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi().apply {
            memories = memories + HealthMemoryEntry(name = "knee.md", title = "Knee", detail = "", body = "")
        }
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        val report = store.state.value.reports!!.single()

        // A refresh starts and its report and memory reads hang with the lists as they were before the deletes.
        val staleReports = CompletableDeferred<Unit>()
        val staleMemory = CompletableDeferred<Unit>()
        val beforeReports = api.reportsList
        val beforeMemory = api.memories
        api.reportsReplies += staleReports to { beforeReports }
        api.memoryReplies += staleMemory to { beforeMemory }
        store.refreshRemote()
        storeScope.runCurrent()

        store.openReport(report)
        storeScope.runCurrent()
        store.deleteOpenReport()
        store.openMemory(store.state.value.memory!!.first { it.name == "goals.md" })
        store.deleteOpenMemory()
        storeScope.runCurrent()
        assertEquals(emptyList<HealthReport>(), store.state.value.reports)
        assertEquals(listOf("knee.md"), store.state.value.memory!!.map { it.name })

        // The older reads answer last and are dropped.
        staleReports.complete(Unit)
        staleMemory.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(emptyList<HealthReport>(), store.state.value.reports)
        assertEquals(listOf("knee.md"), store.state.value.memory!!.map { it.name })
        assertFalse(store.state.value.reportsLoading)
        assertFalse(store.state.value.memoryLoading)

        // An older failing read does not replace the newer reload after a delete with an error either.
        val failingMemory = CompletableDeferred<Unit>()
        api.memoryReplies += failingMemory to { throw RuntimeException("timeout") }
        store.refreshRemote()
        storeScope.runCurrent()
        store.openMemory(store.state.value.memory!!.single())
        store.deleteOpenMemory()
        storeScope.runCurrent()
        failingMemory.complete(Unit)
        storeScope.advanceUntilIdle()
        assertNull(store.state.value.memoryError)
        assertEquals(emptyList<HealthMemoryEntry>(), store.state.value.memory)
    }

    @Test
    fun aNewComputerForTheHealthListClearsEverythingOfTheOldOneAndDropsItsLateAnswers() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        assertEquals("mac-1", store.state.value.machineId)
        val report = store.state.value.reports!!.single()

        // The old computer's report body and an upload to it are still in flight.
        api.gateRecord = CompletableDeferred()
        api.gateUpload = CompletableDeferred()
        store.openReport(report)
        val prompts = mutableListOf<String>()
        store.uploadReport("a.pdf", byteArrayOf(1), "application/pdf", buildPrompt = { it }, onUploadedPrompt = { prompts += it })
        storeScope.runCurrent()

        // The default manager's Health conversations now run on another computer; its reports are slow to answer.
        val newReports = CompletableDeferred<Unit>()
        api.machineId = "mac-2"
        api.reportsReplies += newReports to { emptyList() }
        store.refreshRemote()
        storeScope.runCurrent()
        val moved = store.state.value
        assertEquals("mac-2", moved.machineId)
        assertNull(moved.reports)
        assertNull(moved.openReport)
        assertNull(moved.openReportRecord)
        assertFalse(moved.uploadingReport)

        // Nothing from the old computer lands, and no stale row can be deleted on the new one.
        api.gateRecord!!.complete(Unit)
        api.gateUpload!!.complete(Unit)
        storeScope.runCurrent()
        assertNull(store.state.value.openReport)
        assertNull(store.state.value.openReportRecord)
        assertEquals(emptyList<String>(), prompts)
        store.deleteOpenReport()
        storeScope.runCurrent()
        assertFalse("deleteReport" in api.calls)

        newReports.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(emptyList<HealthReport>(), store.state.value.reports)
        assertEquals("mac-2", api.reportMachines.last())
    }

    @Test
    fun aReadOfASectionTheHubSwitchedOffDoesNotFillItAgain() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        val held = CompletableDeferred<Unit>()
        api.intakeReplies += held to api.intakeSnapshot
        store.onIntakeInvalidated()
        storeScope.runCurrent()
        store.bindScope("hub-a", "assistant", api, setOf("health_items"), offline = false)
        held.complete(Unit)
        storeScope.advanceUntilIdle()
        assertNull(store.state.value.intake)
    }

    @Test
    fun anIntakeEventDuringAWriteIsReadOnceTheWriteSettlesAndALaterReadLands() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi().apply { persistIntakeWrites = true }
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        val intakeReads = { api.calls.count { it == "intake" } }

        // A cup is being written; another device records 400 ml just after the hub answered this write's totals,
        // and its health_intake event arrives while the write is still running.
        api.gateIntakeLog = CompletableDeferred()
        store.logWaterCup()
        storeScope.runCurrent()
        api.afterIntakeLog = {
            api.intakeSnapshot = api.intakeSnapshot.copy(water = api.intakeSnapshot.water.copy(today = api.intakeSnapshot.water.today + 400.0))
        }
        val before = intakeReads()
        store.onIntakeInvalidated()
        storeScope.runCurrent()
        assertEquals("no read starts during the write", before, intakeReads())

        // The write's answer (750 ml) lands, then the owed read brings the other device's record (1150 ml).
        api.gateIntakeLog!!.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(before + 1, intakeReads())
        assertEquals(1150.0, store.state.value.intake!!.water.today, 0.01)
        assertFalse(store.state.value.intakeLoading)
        assertFalse(store.state.value.intakeBusy)

        // A read begun after the write is not fenced by it.
        val later = CompletableDeferred<Unit>()
        api.intakeReplies += later to api.intakeSnapshot.copy(water = api.intakeSnapshot.water.copy(today = 1300.0))
        store.onIntakeInvalidated()
        storeScope.runCurrent()
        later.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(1300.0, store.state.value.intake!!.water.today, 0.01)
    }

    @Test
    fun anItemsEventDuringASaveIsReadAfterTheSaveAndItsAnswerLands() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        val itemsReads = { api.calls.count { it == "items" } }

        // This phone saves (revision 2 -> 3) while another device saves revision 9 and its health_items event arrives.
        api.gateSave = CompletableDeferred()
        store.openItemsEditor()
        store.saveItemsEditor()
        storeScope.runCurrent()
        api.itemsReplies += CompletableDeferred<Unit>().apply { complete(Unit) } to api.itemsState.copy(revision = 9L)
        val before = itemsReads()
        store.onItemsInvalidated()
        storeScope.runCurrent()
        assertEquals("no read starts during the save", before, itemsReads())

        // The save's answer lands, and the read made after it is not fenced by the save: revision 9 stays.
        api.gateSave!!.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(before + 1, itemsReads())
        assertEquals(9L, store.state.value.itemsState!!.revision)
        assertFalse(store.state.value.itemsLoading)
        assertFalse(store.state.value.editingItems)
    }

    @Test
    fun aRefreshDuringAReportUploadOrMemoryDeleteIsReadOnceAfterItAndLaterReadsLand() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        val reportReads = { api.calls.count { it == "reports" } }
        val memoryReads = { api.calls.count { it == "memory" } }

        // Reports: a refresh during an upload waits for it; the list is then read once and shows the new file.
        val uploaded = HealthReport(name = "b.pdf", title = "Blood test", path = "reports/b.pdf", status = HealthReportStatus.RECORDED)
        api.gateUpload = CompletableDeferred()
        store.uploadReport("b.pdf", byteArrayOf(1), "application/pdf", buildPrompt = { it }, onUploadedPrompt = {})
        storeScope.runCurrent()
        api.reportsList = api.reportsList + uploaded
        val reportsBefore = reportReads()
        store.refreshRemote()
        storeScope.runCurrent()
        assertEquals("no list read starts during the upload", reportsBefore, reportReads())
        api.gateUpload!!.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(reportsBefore + 1, reportReads())
        assertEquals(api.reportsList, store.state.value.reports)
        assertFalse(store.state.value.reportsLoading)
        assertFalse(store.state.value.uploadingReport)

        // Memory: the same around a delete, while another device adds an entry.
        api.gateDeleteMemory = CompletableDeferred()
        store.openMemory(store.state.value.memory!!.single())
        store.deleteOpenMemory()
        storeScope.runCurrent()
        api.memories = api.memories + HealthMemoryEntry(name = "knee.md", title = "Knee", detail = "", body = "")
        val memoryBefore = memoryReads()
        store.refreshRemote()
        storeScope.runCurrent()
        assertEquals("no memory read starts during the delete", memoryBefore, memoryReads())
        api.gateDeleteMemory!!.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(listOf("knee.md"), store.state.value.memory!!.map { it.name })
        assertFalse(store.state.value.memoryLoading)

        // Reads begun after the writes land.
        val laterReports = CompletableDeferred<Unit>()
        val laterMemory = CompletableDeferred<Unit>()
        api.reportsReplies += laterReports to { listOf(uploaded) }
        api.memoryReplies += laterMemory to { emptyList() }
        store.refreshRemote()
        storeScope.runCurrent()
        laterReports.complete(Unit)
        laterMemory.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(listOf(uploaded), store.state.value.reports)
        assertEquals(emptyList<HealthMemoryEntry>(), store.state.value.memory)
    }

    @Test
    fun firstReadsStillRunningWhenTheScopeChangesAreMadeAgainAndFinishLoading() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val source = FakeTrendsSource().apply { gates += CompletableDeferred<Unit>() }
        val held = CompletableDeferred<Unit>()
        val oldReport = HealthReport(name = "old.pdf", title = "Old", path = "reports/old.pdf", status = HealthReportStatus.RECORDED)
        val oldMemory = HealthMemoryEntry(name = "old.md", title = "Old", detail = "", body = "")
        api.intakeReplies += held to api.intakeSnapshot.copy(water = api.intakeSnapshot.water.copy(today = 1.0))
        api.itemsReplies += held to api.itemsState.copy(revision = 1L)
        api.reportsReplies += held to { listOf(oldReport) }
        api.memoryReplies += held to { listOf(oldMemory) }
        val store = HealthSpaceStore(scope = storeScope, trendsSource = source)

        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.runCurrent()
        with(store.state.value) {
            assertTrue(intakeLoading && itemsLoading && reportsLoading && memoryLoading && trendsLoading)
        }

        // The default manager changes while every first read is still running.
        store.bindScope("hub-a", "assistant-2", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        held.complete(Unit)
        source.gates.clear()
        storeScope.advanceUntilIdle()

        with(store.state.value) {
            assertFalse(intakeLoading)
            assertFalse(itemsLoading)
            assertFalse(reportsLoading)
            assertFalse(memoryLoading)
            assertFalse(trendsLoading)
            assertEquals(500.0, intake!!.water.today, 0.01)
            assertEquals(2L, itemsState!!.revision)
            assertEquals(api.reportsList, reports)
            assertEquals(api.memories, memory)
            assertNotNull(trends)
        }
        assertEquals("trends were read again under the new scope", 2, source.readCount)
    }

    @Test
    fun failedDeletesKeepTheirDialogOpenWithTheReasonAndARetryClearsIt() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi().apply { failDelete = RuntimeException("The computer is offline.") }
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        store.openReport(store.state.value.reports!!.single())
        storeScope.advanceUntilIdle()
        store.deleteOpenReport()
        storeScope.advanceUntilIdle()
        with(store.state.value) {
            assertNotNull(openReport)
            assertFalse(deletingReport)
            assertEquals("The computer is offline.", reportDeleteError)
            assertNull("a delete failure is not a record load failure", openReportError)
        }

        store.openMemory(store.state.value.memory!!.single())
        store.deleteOpenMemory()
        storeScope.advanceUntilIdle()
        with(store.state.value) {
            assertNotNull(openMemory)
            assertFalse(deletingMemory)
            assertEquals("The computer is offline.", memoryDeleteError)
        }

        // A retry clears the reason while it runs and, once it succeeds, closes the dialogs.
        api.failDelete = null
        store.deleteOpenReport()
        assertNull(store.state.value.reportDeleteError)
        store.deleteOpenMemory()
        assertNull(store.state.value.memoryDeleteError)
        storeScope.advanceUntilIdle()
        assertNull(store.state.value.openReport)
        assertNull(store.state.value.openMemory)
    }

    @Test
    fun aReportPickedForOneComputerIsNeverSentToTheComputerTheListMovedTo() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null)
        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        // The file is picked while the list names mac-1 (same scope generation throughout).
        val generation = store.state.value.scopeGeneration
        val pickedFor = store.state.value.machineId
        assertEquals("mac-1", pickedFor)

        // While the file is read, the default manager's Health list moves to mac-2.
        api.machineId = "mac-2"
        store.refreshRemote()
        storeScope.advanceUntilIdle()
        assertEquals("mac-2", store.state.value.machineId)
        assertEquals(generation, store.state.value.scopeGeneration)

        val prompts = mutableListOf<String>()
        store.uploadReport(
            "a.pdf", byteArrayOf(1), "application/pdf", buildPrompt = { it }, onUploadedPrompt = { prompts += it },
            expectedGeneration = generation, expectedMachineId = pickedFor,
        )
        storeScope.advanceUntilIdle()
        assertFalse("upload" in api.calls)
        assertEquals(emptyList<String>(), prompts)
        assertEquals(HealthFeedbackKind.REPORT_TARGET_MOVED, store.state.value.feedback?.kind)
        assertFalse(store.state.value.uploadingReport)

        // Picked for the computer the list names, it is sent there.
        store.uploadReport(
            "a.pdf", byteArrayOf(1), "application/pdf", buildPrompt = { it }, onUploadedPrompt = { prompts += it },
            expectedGeneration = generation, expectedMachineId = "mac-2",
        )
        storeScope.advanceUntilIdle()
        assertTrue("upload" in api.calls)
        assertEquals(1, prompts.size)
    }

    @Test
    fun healthHistoryNeverShowsAListReadForAnEarlierDefaultManager() {
        val old = listOf(Session(machineId = "mac-old", sessionId = "h-old", title = "Old", assistant = true, space = AssistantSpace.HEALTH))
        val fresh = listOf(Session(machineId = "mac-new", sessionId = "h-new", title = "New", assistant = true, space = AssistantSpace.HEALTH))

        // The default changed from assistant-1 to assistant-2 and the store has not answered yet: the list cached
        // for assistant-1 is dropped instead of shown.
        assertEquals(emptyList<Session>(), healthHistorySource(old, "assistant-1", null, "assistant-2"))
        // A cached list read for the current default may show until the store answers.
        assertEquals(old, healthHistorySource(old, "assistant-2", null, "assistant-2"))
        // A list with no known default is never trusted.
        assertEquals(emptyList<Session>(), healthHistorySource(old, null, null, "assistant-2"))
        // The store's list, fenced to the current scope, wins once it has answered (even an empty one).
        assertEquals(fresh, healthHistorySource(old, "assistant-2", fresh, "assistant-2"))
        assertEquals(emptyList<Session>(), healthHistorySource(old, "assistant-2", emptyList(), "assistant-2"))
    }

    @Test
    fun waterCupOptimisticTotalUsesTheHubsCupSizeAndResetsWithTheScope() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi().apply { serverCupMl = 330.0 }
        var seq = 0
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null, uuidGenerator = { "cup-${++seq}" })

        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        // Before the hub has answered a cup write, the optimistic total uses the default cup (250 ml); the hub's
        // answer then replaces it with its own total.
        val firstGate = CompletableDeferred<Unit>()
        api.gateIntakeLog = firstGate
        store.logWaterCup()
        assertEquals(750.0, store.state.value.intake!!.water.today, 0.01)
        firstGate.complete(Unit)
        storeScope.advanceUntilIdle()
        assertEquals(830.0, store.state.value.intake!!.water.today, 0.01)
        assertNull(api.loggedDrafts.last().amount)

        // The next cup is counted with the cup size the hub reported (330 ml), as Web useHealthIntake does.
        val secondGate = CompletableDeferred<Unit>()
        api.gateIntakeLog = secondGate
        store.logWaterCup()
        assertEquals(1160.0, store.state.value.intake!!.water.today, 0.01)
        secondGate.complete(Unit)
        storeScope.advanceUntilIdle()

        // Another hub has its own cup setting: the learned size does not cross the scope boundary.
        api.gateIntakeLog = null
        store.bindScope("hub-b", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()
        val thirdGate = CompletableDeferred<Unit>()
        api.gateIntakeLog = thirdGate
        store.logWaterCup()
        assertEquals(750.0, store.state.value.intake!!.water.today, 0.01)
        thirdGate.complete(Unit)
        storeScope.advanceUntilIdle()
    }

    @Test
    fun customIntakeStripsNulAndBlocksOver4096ByteNotesWithoutCreatingRetry() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val storeScope = TestScope(dispatcher)
        val api = FakeHealthApi()
        val store = HealthSpaceStore(scope = storeScope, trendsSource = null, uuidGenerator = { "uuid-note-1" })

        store.bindScope("hub-a", "assistant", api, setOf("health_items", "health_intake"), offline = false)
        storeScope.advanceUntilIdle()

        // Oversized multi-byte CJK/Emoji note (> 4096 UTF-8 bytes) is blocked locally with no API call and no retry payload.
        store.logCustomIntake(HealthIntakeKind.PROTEIN, 30.0, "蛋白".repeat(700) + "\uD83D\uDCAA")
        storeScope.advanceUntilIdle()
        assertTrue(api.loggedDrafts.isEmpty())
        assertEquals(HealthFeedbackKind.INTAKE_NOTE_TOO_LONG, store.state.value.feedback?.kind)
        assertNull(store.state.value.feedback?.retry)

        // Note with NUL bytes gets NUL stripped before submission and succeeds cleanly.
        store.logCustomIntake(HealthIntakeKind.PROTEIN, 25.0, "  whey\u0000shake  ")
        storeScope.advanceUntilIdle()
        assertEquals(1, api.loggedDrafts.size)
        assertEquals("wheyshake", api.loggedDrafts.single().note)
    }

    @Test
    fun offlineSecondaryManagerDoesNotMarkDefaultManagerHealthSpaceOffline() {
        val roster = persona.core.contracts.api.ManagerRoster(
            managers = listOf(
                persona.core.contracts.api.HubManager(id = "assistant", name = "Main", online = true, isDefault = true),
                persona.core.contracts.api.HubManager(id = "m-2", name = "Work", online = false, isDefault = false),
            ),
            defaultId = "assistant",
        )
        val defaultId = resolveHealthDefaultManagerId(roster, "assistant")
        assertEquals("assistant", defaultId)
        // Secondary manager m-2 is offline, but default manager + hub are online -> Health space stays online!
        assertFalse(
            isHealthSpaceOffline(
                hubOnline = true,
                connection = persona.core.contracts.api.ConnectionState.Online,
                roster = roster,
                defaultManagerId = defaultId,
            ),
        )
        // Hub disconnected -> Health space is offline.
        assertTrue(
            isHealthSpaceOffline(
                hubOnline = false,
                connection = persona.core.contracts.api.ConnectionState.WaitingForNetwork,
                roster = roster,
                defaultManagerId = defaultId,
            ),
        )
        // Default manager offline -> Health space is offline.
        val defaultOfflineRoster = roster.copy(
            managers = listOf(
                persona.core.contracts.api.HubManager(id = "assistant", name = "Main", online = false, isDefault = true),
                persona.core.contracts.api.HubManager(id = "m-2", name = "Work", online = true, isDefault = false),
            ),
        )
        assertTrue(
            isHealthSpaceOffline(
                hubOnline = true,
                connection = persona.core.contracts.api.ConnectionState.Online,
                roster = defaultOfflineRoster,
                defaultManagerId = defaultId,
            ),
        )
    }
}
