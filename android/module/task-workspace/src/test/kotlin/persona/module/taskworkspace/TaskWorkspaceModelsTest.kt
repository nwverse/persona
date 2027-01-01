package persona.module.taskworkspace

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.CoreTaskContent
import persona.core.contracts.api.CoreTaskDetail
import persona.core.contracts.api.CoreTaskDetailRow
import persona.core.contracts.generated.ConversationID
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskList
import persona.core.contracts.generated.TaskListCounts
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TodoBoardCounts
import persona.core.contracts.generated.TodoBoardDirectionCounts
import persona.core.contracts.generated.TodoBoardDirectionGroup
import persona.core.contracts.generated.TodoBoardEntry
import persona.core.contracts.generated.TodoBoardProjectCounts
import persona.core.contracts.generated.TodoBoardProjectGroup
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoBoardRepository
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoBoardStatusGroup
import persona.core.contracts.generated.TodoChildSummary
import persona.core.contracts.generated.TodoDecisionAsk
import persona.core.contracts.generated.TodoDecisionCauseKind
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoRepositoryID
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.designsystem.Status

class TaskWorkspaceModelsTest {
    private fun summary(id: String, title: String, phase: CoreTaskPhase = CoreTaskPhase.Working) = TaskSummary(
        id = TaskID(id),
        manager = TaskManagerID("assistant"),
        title = TaskTitle(title),
        phase = phase,
        updatedAt = "2026-12-15T08:00:00Z",
    )

    private fun sampleBoard(): TodoBoardProjection = TodoBoardProjection(
        statusGroups = listOf(
            TodoBoardStatusGroup(
                key = TodoBoardSectionKey.NeedsYou,
                totalCount = 1,
                visibleCount = 1,
                entries = listOf(
                    TodoBoardEntry(
                        todoId = TodoID("t_child"),
                        partOf = TodoID("t_parent"),
                        parentTitle = "Build workspace",
                    ),
                ),
            ),
            TodoBoardStatusGroup(
                key = TodoBoardSectionKey.InProgress,
                totalCount = 2,
                visibleCount = 2,
                entries = listOf(
                    TodoBoardEntry(
                        todoId = TodoID("t_parent"),
                        childSummary = TodoChildSummary(total = 3, open = 1, needsYou = 1, working = 0, done = 2),
                    ),
                    TodoBoardEntry(todoId = TodoID("t_loose")),
                ),
            ),
            TodoBoardStatusGroup(
                key = TodoBoardSectionKey.Done,
                totalCount = 1,
                visibleCount = 1,
                entries = listOf(TodoBoardEntry(todoId = TodoID("t_done"))),
            ),
        ),
        directionGroups = listOf(
            TodoBoardDirectionGroup(
                directionId = ConversationID("dir_android"),
                label = "Android Client",
                counts = TodoBoardDirectionCounts(needsYou = 1, inProgress = 1, done = 1, total = 3),
                todoIds = listOf(TodoID("t_parent"), TodoID("t_child"), TodoID("t_done")),
            ),
            TodoBoardDirectionGroup(
                directionId = ConversationID("dir_empty_pinned"),
                label = "Pinned chat without tasks",
                counts = TodoBoardDirectionCounts(total = 0),
                todoIds = emptyList(),
            ),
            TodoBoardDirectionGroup(
                directionId = ConversationID(""),
                label = "",
                counts = TodoBoardDirectionCounts(inProgress = 1, total = 1),
                todoIds = listOf(TodoID("t_loose")),
            ),
        ),
        projectGroups = listOf(
            TodoBoardProjectGroup(
                key = "proj_persona",
                directionId = ConversationID("dir_android"),
                project = "persona",
                label = "Persona App",
                repositories = listOf(TodoBoardRepository(TodoRepositoryID("repo_1"), "nwverse/persona")),
                todoIds = listOf(TodoID("t_parent"), TodoID("t_child")),
                counts = TodoBoardProjectCounts(total = 2, open = 2, needsYou = 1),
            ),
        ),
        counts = TodoBoardCounts(needsYou = 1, inProgress = 2, done = 1, openTotal = 3),
    )

    @Test
    fun directionStatusAndProjectGroupingRespectHierarchySearchAndUncategorizedPinning() {
        val board = sampleBoard()
        val summaries = mapOf(
            "t_parent" to summary("t_parent", "Build workspace", CoreTaskPhase.Working),
            "t_child" to summary("t_child", "Wire batch decisions", CoreTaskPhase.NeedsYou),
            "t_loose" to summary("t_loose", "Triage loose task", CoreTaskPhase.Working),
        )
        val cards = TaskWorkspaceProjection.buildOpenTaskCards(board, summaries)
        assertEquals(setOf("t_parent", "t_child", "t_loose"), cards.keys)

        // Direction grouping pins Uncategorized first and nests t_child under t_parent.
        val dirSections = TaskWorkspaceProjection.buildDirectionSections(
            board = board,
            openCardsById = cards,
            directions = emptyList(),
            uncategorizedLabel = "Uncategorized",
        )
        assertEquals(2, dirSections.size)
        assertTrue(dirSections[0].uncategorized)
        assertEquals("Uncategorized", dirSections[0].title)
        assertEquals("dir_android", dirSections[1].id)
        assertEquals(1, dirSections[1].roots.size)
        assertEquals("t_parent", dirSections[1].roots[0].task.id)
        assertEquals(listOf("t_child"), dirSections[1].roots[0].children.map { it.task.id })
        assertTrue(dirSections[1].roots[0].children.single().nested)

        // Search matching a child preserves its parent context in the tree.
        val searchedDirs = TaskWorkspaceProjection.buildDirectionSections(
            board = board,
            openCardsById = cards,
            directions = emptyList(),
            uncategorizedLabel = "Uncategorized",
            searchQuery = "batch decisions",
        )
        assertEquals(1, searchedDirs.size)
        assertEquals("t_parent", searchedDirs[0].roots.single().task.id)
        assertEquals("t_child", searchedDirs[0].roots.single().children.single().task.id)

        // Status grouping separates open buckets and omits Done.
        val statusSections = TaskWorkspaceProjection.buildStatusSections(
            board = board,
            openCardsById = cards,
            sectionTitle = { it.raw },
        )
        assertEquals(listOf("needs_you", "in_progress"), statusSections.map { it.title })

        // Project grouping places unassigned tasks in trailing Uncategorized bucket.
        val projectSections = TaskWorkspaceProjection.buildProjectSections(
            board = board,
            openCardsById = cards,
            uncategorizedLabel = "Uncategorized",
        )
        assertEquals(listOf("Persona App", "Uncategorized"), projectSections.map { it.title })
        assertEquals(2, projectSections[0].openCount)
        assertEquals(1, projectSections[1].openCount)
    }

    @Test
    fun treeBuilderGuardsAgainstCycles() {
        val a = WorkspaceTaskCard("a", "Task A", true, TodoBoardSectionKey.Todo, partOf = "b")
        val b = WorkspaceTaskCard("b", "Task B", true, TodoBoardSectionKey.Todo, partOf = "a")
        val roots = TaskWorkspaceProjection.buildSectionTaskTree(listOf(a, b))
        assertEquals(setOf("a", "b"), TaskWorkspaceProjection.collectTreeTaskIds(roots))
    }

    @Test
    fun batchDecisionsSharedOptionsAndDirectionScopedGovernanceFiltering() {
        val item1 = WorkspacePendingDecision(
            taskId = "t_parent",
            askId = "ask_1",
            askedAt = "2026-12-15T07:00:00Z",
            ask = TodoDecisionAsk(
                verdict = "proceed",
                options = listOf(TodoDecisionOption(label = "Approve"), TodoDecisionOption(label = "Defer")),
            ),
        )
        val item2 = WorkspacePendingDecision(
            taskId = "t_child",
            askId = "ask_2",
            askedAt = "2026-12-15T07:05:00Z",
            ask = TodoDecisionAsk(
                verdict = "proceed",
                options = listOf(TodoDecisionOption(label = "Approve"), TodoDecisionOption(label = "Reject")),
            ),
        )
        val itemLoose = WorkspacePendingDecision(
            taskId = "t_loose",
            askId = "ask_3",
            askedAt = "2026-12-15T07:10:00Z",
            ask = TodoDecisionAsk(verdict = "check"),
        )
        assertEquals(listOf("Approve"), TaskWorkspaceProjection.sharedDecisionOptions(listOf(item1, item2)))
        val answers = TaskWorkspaceProjection.buildDecisionBatchAnswers(listOf(item1, item2), "Approve", "Ship it")
        assertEquals(2, answers.size)
        assertEquals("ask_1", answers[0].expectedAskId)
        assertEquals("Ship it", answers[0].reply)

        val scopedIds = TaskWorkspaceProjection.collectDirectionScopedTaskIds("dir_android", sampleBoard())
        assertEquals(setOf("t_parent", "t_child", "t_done"), scopedIds)

        val groups = WorkspaceDecisionGroups(
            groups = listOf(
                WorkspaceDecisionGroup("g1", TodoDecisionCauseKind.SharedParent, "Android", items = listOf(item1, itemLoose), count = 2),
            ),
            totalPending = 2,
        )
        val filteredGroups = TaskWorkspaceProjection.filterDecisionGroupsByTasks(groups, scopedIds)
        assertEquals(1, filteredGroups.totalPending)
        assertEquals(listOf("t_parent"), filteredGroups.groups.single().items.map { it.taskId })

        val conflicts = listOf(
            WorkspaceWriteConflict("t_parent", "t_other", "org/repo", "static", "serialize"),
            WorkspaceWriteConflict("t_loose", "t_other", "org/repo", "runtime", "warn_overridden"),
        )
        assertEquals(1, TaskWorkspaceProjection.filterWriteConflictsByTasks(conflicts, scopedIds).size)

        val train = WorkspaceMergeTrainSnapshot(
            repos = listOf(
                WorkspaceMergeTrainRepoQueue(
                    repoKey = "org/repo",
                    head = WorkspaceMergeTrainItem(todoId = "t_parent", rawState = "active", position = 1),
                    queue = listOf(WorkspaceMergeTrainItem(todoId = "t_loose", rawState = "queued", position = 2)),
                ),
            ),
            byTodo = mapOf(
                "t_parent" to WorkspaceMergeTrainTodoBadge("org/repo", 1, rawState = "active"),
                "t_loose" to WorkspaceMergeTrainTodoBadge("org/repo", 2, rawState = "queued"),
            ),
        )
        val filteredTrain = TaskWorkspaceProjection.filterMergeTrainByTasks(train, scopedIds)
        assertEquals(1, TaskWorkspaceProjection.mergeTrainItemCount(filteredTrain))
        assertEquals(setOf("t_parent"), filteredTrain.byTodo.keys)
    }

    @Test
    fun modelHandlesLoadConflictAndBatchSelection() = runTest {
        val fake = FakeTaskWorkspaceApi(board = sampleBoard())
        var persisted: WorkspaceGrouping? = null
        val model = TaskWorkspaceModel(
            api = fake,
            onPersistGrouping = { persisted = it },
        )
        model.loadAll(active = true)
        assertNotNull(model.state.value.effectiveBoard)
        assertEquals(WorkspaceGrouping.Direction, model.state.value.grouping)

        model.selectGrouping(WorkspaceGrouping.Project)
        assertEquals(WorkspaceGrouping.Project, persisted)

        // Simulate 409 conflict on reorganize.
        fake.reorganizeError = HubFailure(HubError.Server, message = "Revision mismatch", status = 409, code = "conflict")
        val moved = model.reorganizeTask("t_loose", "dir_android")
        assertFalse(moved)
        assertEquals("Revision mismatch", model.state.value.mutationConflict)

        // Clearing conflict and succeeding triggers refresh.
        fake.reorganizeError = null
        val movedOk = model.reorganizeTask("t_loose", "dir_android")
        assertTrue(movedOk)
        assertNull(model.state.value.mutationConflict)

        // Toggle group selection selects and deselects cleanly.
        model.toggleDecisionGroup(listOf("t_parent", "t_child"))
        assertEquals(setOf("t_parent", "t_child"), model.state.value.selectedDecisionTaskIds)
        model.toggleDecisionGroup(listOf("t_parent", "t_child"))
        assertTrue(model.state.value.selectedDecisionTaskIds.isEmpty())

        // Inactive module marks unavailable.
        model.loadAll(active = false)
        assertTrue(model.state.value.boardOutcome is TaskWorkspaceOutcome.Unavailable)
    }

    @Test
    fun modelPropagatesCancellationException() = runTest {
        val fake = FakeTaskWorkspaceApi(board = sampleBoard())
        fake.boardError = CancellationException("cancelled")
        val model = TaskWorkspaceModel(api = fake)
        var caught = false
        try {
            model.refreshBoardOnly()
        } catch (_: CancellationException) {
            caught = true
        }
        assertTrue(caught)
    }

    @Test
    fun moduleManifestMatchesServerIdFeatureAndPlaces() {
        assertEquals("task-workspace", TaskWorkspaceModule.id)
        assertEquals("module.task-workspace", TaskWorkspaceModule.feature)
        assertEquals(setOf(persona.core.navigation.TaskWorkspaceRoute::class), TaskWorkspaceModule.places)
        assertEquals(
            persona.core.navigation.TaskWorkspaceRoute(),
            TaskWorkspaceModule.debugPages()["task-workspace"],
        )
    }

    private fun snapshotWire(
        directionId: String = "dir_1",
        okrEnabled: Boolean = true,
        metricsEnabled: Boolean = false,
        legacyChanged: Boolean = false,
        linkedTaskIds: List<String> = listOf("task_a"),
        keyResults: List<OkrKeyResultWire> = listOf(
            OkrKeyResultWire(
                id = "kr_1",
                title = "P95 under 400ms",
                scale = "0-100%",
                status = "met",
                criteria = listOf("Benchmark passes"),
                linkedTaskIds = linkedTaskIds,
            ),
        ),
        notes: Map<String, OkrNotePageWire> = mapOf(
            "kr_1" to OkrNotePageWire(
                items = listOf(
                    OkrProgressNoteWire(id = "n_1", krId = "kr_1", text = "First"),
                    OkrProgressNoteWire(id = "n_2", krId = "kr_1", text = "Second"),
                ),
                nextCursor = "cursor_notes",
            ),
        ),
        metrics: DirectionMetricsWire? = null,
        points: Map<String, OkrPointPageWire> = emptyMap(),
    ): DirectionOkrSnapshotWire = DirectionOkrSnapshotWire(
        directionId = directionId,
        okr = if (okrEnabled) {
            DirectionOkrWire(
                directionId = directionId,
                enabled = true,
                objective = "Cut latency",
                keyResults = keyResults,
            )
        } else {
            null
        },
        notes = notes,
        metrics = metrics,
        points = points,
        legacyChanged = legacyChanged,
    )

    @Test
    fun okrMapperPreservesZeroAndDropsMalformedEntries() {
        val wire = DirectionOkrSnapshotWire(
            directionId = "d1",
            okr = DirectionOkrWire(
                enabled = true,
                keyResults = listOf(
                    OkrKeyResultWire(id = "", title = ""),
                    OkrKeyResultWire(id = "kr_x", title = "Keep", status = "future_status"),
                ),
            ),
            metrics = DirectionMetricsWire(
                enabled = true,
                metrics = listOf(
                    OkrMetricWire(id = "m1", title = "Zero baseline", baseline = 0.0, target = 0.0),
                ),
            ),
            points = mapOf(
                "m1" to OkrPointPageWire(
                    items = listOf(OkrMetricPointWire(id = "p1", metricId = "m1", value = 0.0)),
                ),
            ),
        )
        val mapped = OkrMapper.snapshot(wire)
        assertEquals(1, mapped.okr?.keyResults?.size)
        assertEquals(OkrKrStatus.Unknown, mapped.okr?.keyResults?.single()?.status)
        assertEquals(0.0, mapped.metrics?.metrics?.single()?.baseline ?: Double.NaN, 0.0)
        assertEquals(0.0, mapped.metrics?.metrics?.single()?.target ?: Double.NaN, 0.0)
        assertEquals(0.0, mapped.points["m1"]?.items?.single()?.value ?: Double.NaN, 0.0)

        val overview = OkrMapper.overview(
            OkrOverviewResponseWire(
                items = listOf(
                    OkrOverviewItemWire(
                        directionId = "dir_a",
                        directionName = "",
                        objective = "O",
                        keyResults = listOf(
                            OkrOverviewKeyResultWire(id = "k1", title = "KR", status = "partial"),
                        ),
                    ),
                    OkrOverviewItemWire(directionId = ""),
                ),
            ),
        )
        assertEquals(1, overview.size)
        assertEquals("dir_a", overview.single().directionName)
        assertEquals(OkrKrStatus.Partial, overview.single().keyResults.single().status)
    }

    @Test
    fun tableMappingPreservesEmptyCellPositionsAndBlankHeadings() {
        val table = OkrMapper.table(
            OkrMetricTableWire(
                title = "By day",
                columns = listOf("", "P95"),
                rows = listOf(listOf("", "42"), listOf("Mon", "")),
            ),
        )
        assertEquals(listOf("", "P95"), table?.columns)
        assertEquals(listOf(listOf("", "42"), listOf("Mon", "")), table?.rows)

        // A wholly empty table is still dropped.
        assertNull(OkrMapper.table(OkrMetricTableWire(columns = emptyList(), rows = emptyList())))
    }

    @Test
    fun modelLoadsDirectionSnapshotAndClearsExpansionOnDirectionSwitch() = runTest {
        val calls = mutableListOf<String>()
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                calls += dir
                snapshotWire(dir)
            },
        )
        val model = TaskWorkspaceModel(api = fake)

        model.selectDirection("dir_1")
        assertEquals(listOf("dir_1"), calls)
        val okr = model.state.value.okr
        assertEquals("dir_1", okr.directionId)
        assertTrue(okr.visible)
        assertEquals("kr_1", okr.snapshot?.okr?.keyResults?.single()?.id)
        assertTrue(okr.expandedKrIds.isEmpty())

        model.toggleKrExpanded("kr_1")
        assertTrue("kr_1" in model.state.value.okr.expandedKrIds)

        model.selectDirection("dir_2")
        assertEquals(listOf("dir_1", "dir_2"), calls)
        val switched = model.state.value.okr
        assertEquals("dir_2", switched.directionId)
        assertTrue("expansion must clear on direction switch", switched.expandedKrIds.isEmpty())
        assertEquals("dir_2", switched.snapshot?.directionId)
    }

    @Test
    fun modelDropsStaleInFlightOkrResponseAfterDirectionSwitch() = runTest {
        val gateDirA = CompletableDeferred<DirectionOkrSnapshotWire>()
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                if (dir == "dir_a") gateDirA.await() else snapshotWire(dir)
            },
        )
        val model = TaskWorkspaceModel(api = fake)

        val firstJob = async { model.selectDirection("dir_a") }
        testScheduler.runCurrent()
        model.selectDirection("dir_b")
        assertEquals("dir_b", model.state.value.okr.snapshot?.directionId)

        gateDirA.complete(snapshotWire("dir_a"))
        firstJob.join()

        val state = model.state.value
        assertEquals("dir_b", state.selectedDirectionId)
        assertEquals("dir_b", state.okr.directionId)
        assertEquals("dir_b", state.okr.snapshot?.directionId)
    }

    @Test
    fun overviewAndDirectionSnapshotAreMutuallyExclusive() = runTest {
        val overviewCalls = mutableListOf<String?>()
        val directionCalls = mutableListOf<String>()
        val fake = FakeTaskWorkspaceApi(
            overview = { manager ->
                overviewCalls += manager
                OkrOverviewResponseWire(
                    items = listOf(
                        OkrOverviewItemWire(
                            directionId = "dir_a",
                            directionName = "Mobile",
                            objective = "Fast",
                            keyResults = listOf(
                                OkrOverviewKeyResultWire(id = "k1", title = "Startup"),
                            ),
                        ),
                    ),
                )
            },
            directionOkr = { dir, _ ->
                directionCalls += dir
                snapshotWire(dir, metricsEnabled = false)
            },
        )
        val model = TaskWorkspaceModel(api = fake, manager = "mgr_1")

        model.selectDirection(null)
        assertEquals(1, overviewCalls.size)
        assertEquals(listOf("dir_a"), model.state.value.okrOverview.items.map { it.directionId })
        assertNull(model.state.value.selectedDirectionId)

        model.selectDirection("dir_1")
        // Entering a direction loads the single snapshot and never another overview page.
        assertEquals(1, overviewCalls.size)
        assertEquals(listOf("dir_1"), directionCalls)
        assertTrue(model.state.value.okr.visible)
        assertEquals("dir_1", model.state.value.selectedDirectionId)

        model.selectDirection(null)
        assertEquals(2, overviewCalls.size)
        assertEquals(1, model.state.value.okrOverview.items.size)
    }

    @Test
    fun staleOverviewResponseIsDroppedWhenADirectionOpens() = runTest {
        val gate = CompletableDeferred<OkrOverviewResponseWire>()
        val fake = FakeTaskWorkspaceApi(
            overview = { gate.await() },
            directionOkr = { dir, _ -> snapshotWire(dir) },
        )
        val model = TaskWorkspaceModel(api = fake)

        val overviewJob = async { model.selectDirection(null) }
        testScheduler.runCurrent()
        model.selectDirection("dir_1")
        gate.complete(
            OkrOverviewResponseWire(items = listOf(OkrOverviewItemWire(directionId = "late"))),
        )
        overviewJob.join()

        // The stale overview must not repopulate state after the mode switch.
        assertTrue(model.state.value.okrOverview.items.isEmpty())
        assertTrue(model.state.value.okr.visible)
    }

    @Test
    fun notesAndPointsPagesMergeByUniqueIdAndAdvanceCursor() = runTest {
        val notesRequests = mutableListOf<Triple<String, String, String?>>()
        val pointsRequests = mutableListOf<Triple<String, String, String?>>()
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                snapshotWire(
                    dir,
                    metricsEnabled = true,
                    metrics = DirectionMetricsWire(
                        directionId = dir,
                        enabled = true,
                        metrics = listOf(OkrMetricWire(id = "m_1", title = "P95", unit = "ms")),
                    ),
                    points = mapOf(
                        "m_1" to OkrPointPageWire(
                            items = listOf(OkrMetricPointWire(id = "p_1", metricId = "m_1", value = 10.0)),
                            nextCursor = "cursor_points",
                        ),
                    ),
                )
            },
            notesPage = { dir, kr, cursor, _ ->
                notesRequests += Triple(dir, kr, cursor)
                OkrNotePageWire(
                    items = listOf(
                        OkrProgressNoteWire(id = "n_2", krId = kr, text = "Dup"),
                        OkrProgressNoteWire(id = "n_3", krId = kr, text = "Third"),
                    ),
                    nextCursor = null,
                )
            },
            pointsPage = { dir, metric, cursor, _ ->
                pointsRequests += Triple(dir, metric, cursor)
                OkrPointPageWire(
                    items = listOf(
                        OkrMetricPointWire(id = "p_1", metricId = metric, value = 10.0),
                        OkrMetricPointWire(id = "p_2", metricId = metric, value = 9.5),
                    ),
                    nextCursor = "cursor_points_2",
                )
            },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        model.loadMoreKrNotes("kr_1")
        assertEquals(
            listOf("n_1", "n_2", "n_3"),
            model.state.value.okr.notesFor("kr_1").map { it.id },
        )
        assertNull(model.state.value.okr.nextNoteCursor("kr_1"))
        assertEquals("cursor_notes", notesRequests.single().third)

        model.loadMoreMetricPoints("m_1")
        assertEquals(
            listOf("p_1", "p_2"),
            model.state.value.okr.pointsFor("m_1").map { it.id },
        )
        assertEquals("cursor_points_2", model.state.value.okr.nextPointCursor("m_1"))
        assertEquals("cursor_points", pointsRequests.single().third)
    }

    @Test
    fun notesPageStartedDuringSnapshotRefreshIsBlockedUntilCommit() = runTest {
        val refreshGate = CompletableDeferred<DirectionOkrSnapshotWire>()
        var snapshotCalls = 0
        val pageCursors = mutableListOf<String?>()
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                snapshotCalls += 1
                if (snapshotCalls == 1) {
                    snapshotWire(dir)
                } else {
                    refreshGate.await()
                }
            },
            notesPage = { _, _, cursor, _ ->
                pageCursors += cursor
                OkrNotePageWire(
                    items = listOf(OkrProgressNoteWire(id = "late_old", krId = "kr_1", text = "old page")),
                    nextCursor = "cursor_old_next",
                )
            },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        val refreshJob = async { model.loadDirectionOkr("dir_1") }
        testScheduler.runCurrent()
        assertTrue(model.state.value.okr.refreshing)

        // A tap during the in-flight refresh must not request the stale cursor or set loading.
        model.loadMoreKrNotes("kr_1")
        assertTrue(pageCursors.isEmpty())
        assertFalse("kr_1" in model.state.value.okr.loadingNotesKrIds)

        refreshGate.complete(
            snapshotWire(
                "dir_1",
                notes = mapOf(
                    "kr_1" to OkrNotePageWire(
                        items = listOf(
                            OkrProgressNoteWire(id = "n_new", krId = "kr_1", text = "new first page"),
                        ),
                        nextCursor = "cursor_new",
                    ),
                ),
            ),
        )
        refreshJob.join()
        assertFalse(model.state.value.okr.refreshing)

        // Paging resumes against the replacement snapshot's cursor.
        model.loadMoreKrNotes("kr_1")
        assertEquals(listOf("cursor_new"), pageCursors)
    }

    @Test
    fun pointsPageStartedDuringSnapshotRefreshIsBlockedUntilCommit() = runTest {
        val refreshGate = CompletableDeferred<DirectionOkrSnapshotWire>()
        var snapshotCalls = 0
        val pageCursors = mutableListOf<String?>()
        val metrics = DirectionMetricsWire(
            directionId = "dir_1",
            enabled = true,
            metrics = listOf(OkrMetricWire(id = "m_1", title = "P95", unit = "ms")),
        )
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                snapshotCalls += 1
                if (snapshotCalls == 1) {
                    snapshotWire(
                        dir,
                        metricsEnabled = true,
                        metrics = metrics,
                        points = mapOf(
                            "m_1" to OkrPointPageWire(
                                items = listOf(OkrMetricPointWire(id = "p_1", metricId = "m_1", value = 10.0)),
                                nextCursor = "cursor_points",
                            ),
                        ),
                    )
                } else {
                    refreshGate.await()
                }
            },
            pointsPage = { _, metric, cursor, _ ->
                pageCursors += cursor
                OkrPointPageWire(
                    items = listOf(OkrMetricPointWire(id = "p_old", metricId = metric, value = 1.0)),
                    nextCursor = null,
                )
            },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        val refreshJob = async { model.loadDirectionOkr("dir_1") }
        testScheduler.runCurrent()
        assertTrue(model.state.value.okr.refreshing)

        model.loadMoreMetricPoints("m_1")
        assertTrue(pageCursors.isEmpty())
        assertFalse("m_1" in model.state.value.okr.loadingPointsMetricIds)

        refreshGate.complete(
            snapshotWire(
                "dir_1",
                metricsEnabled = true,
                metrics = metrics,
                points = mapOf(
                    "m_1" to OkrPointPageWire(
                        items = listOf(OkrMetricPointWire(id = "p_new", metricId = "m_1", value = 11.0)),
                        nextCursor = "cursor_points_new",
                    ),
                ),
            ),
        )
        refreshJob.join()

        model.loadMoreMetricPoints("m_1")
        assertEquals(listOf("cursor_points_new"), pageCursors)
    }

    @Test
    fun metricsOnlyDirectionRendersObservationWithoutOkR() = runTest {
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                snapshotWire(
                    dir,
                    okrEnabled = false,
                    metricsEnabled = true,
                    metrics = DirectionMetricsWire(
                        directionId = dir,
                        enabled = true,
                        metrics = listOf(
                            OkrMetricWire(id = "m_1", title = "Build time", unit = "s", baseline = 12.0),
                        ),
                    ),
                )
            },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")
        val okr = model.state.value.okr
        assertTrue(okr.visible)
        assertNull(okr.snapshot?.okr)
        assertTrue(okr.snapshot?.metrics?.enabled == true)
        assertEquals("Build time", okr.snapshot?.metrics?.metrics?.single()?.title)
    }

    @Test
    fun unavailableHubHidesDirectionAndOverviewSilently() = runTest {
        val fake = FakeTaskWorkspaceApi(
            okrFailure = HubFailure(
                HubError.Server,
                message = "not found",
                status = 404,
                code = "not_found",
            ),
            overviewFailure = HubFailure(
                HubError.Server,
                message = "not implemented",
                status = 501,
            ),
        )
        val directionModel = TaskWorkspaceModel(api = fake)
        directionModel.selectDirection("dir_1")
        val okr = directionModel.state.value.okr
        assertTrue(okr.unavailable)
        assertNull(okr.snapshot)
        assertFalse(okr.visible)

        val overviewModel = TaskWorkspaceModel(api = fake)
        overviewModel.selectDirection(null)
        assertTrue(overviewModel.state.value.okrOverview.unavailable)
        assertTrue(overviewModel.state.value.okrOverview.items.isEmpty())
    }

    @Test
    fun scopeKeyIsIsolatedByAccountAndManager() {
        val modelA = TaskWorkspaceModel(api = FakeTaskWorkspaceApi(), accountScope = "acct_a", manager = "mgr_1")
        val modelB = TaskWorkspaceModel(api = FakeTaskWorkspaceApi(), accountScope = "acct_b", manager = "mgr_2")
        assertEquals("acct_a\u0000mgr_1", modelA.state.value.scopeKey)
        assertEquals("acct_b\u0000mgr_2", modelB.state.value.scopeKey)
        assertNotEquals(modelA.state.value.scopeKey, modelB.state.value.scopeKey)
    }

    @Test
    fun linkedTaskResolverFailsClosedForUnhydratedBoardEntries() {
        val hydrated = WorkspaceTaskCard(
            id = "t1", title = "Known title", hasResolvedTitle = true,
            bucket = TodoBoardSectionKey.InProgress,
        )
        val unhydrated = WorkspaceTaskCard(
            id = "t2", title = "t2", hasResolvedTitle = false,
            bucket = TodoBoardSectionKey.InProgress,
        )
        val cards = mapOf("t1" to hydrated, "t2" to unhydrated)
        val summaries = mapOf("t1" to summary("t1", "Known title"))

        assertEquals("Known title", resolveOkrLinkedTask("t1", cards, summaries)?.title)
        // Raw-id fallback must not be presented as a clickable task.
        assertNull(resolveOkrLinkedTask("t2", cards, emptyMap()))
        // A summary alone is enough even without a board card.
        assertEquals("Known title", resolveOkrLinkedTask("t1", emptyMap(), summaries)?.title)
        assertNull(resolveOkrLinkedTask("missing", cards, summaries))
    }

    @Test
    fun taskSummariesAccumulateAcrossRefreshesWhileActiveSnapshotIsReplaced() = runTest {
        val fake = FakeTaskWorkspaceApi(
            openTasks = TaskList(
                tasks = listOf(summary("t1", "First title")),
                counts = TaskListCounts(open = 1, closed = 0, needsYou = 0),
            ),
        )
        val model = TaskWorkspaceModel(api = fake)

        model.loadAll(active = true)
        assertEquals("First title", model.state.value.taskSummaries["t1"]?.title?.raw)
        assertEquals("First title", model.state.value.activeTaskSummaries["t1"]?.title?.raw)

        // A later active page omits the task: the authoritative snapshot is replaced, but the
        // accumulated map keeps the title so board/decision/governance rows do not regress.
        fake.openTasks = TaskList(
            tasks = emptyList(),
            counts = TaskListCounts(open = 0, closed = 0, needsYou = 0),
        )
        model.loadAll(active = true)
        assertEquals("First title", model.state.value.taskSummaries["t1"]?.title?.raw)
        assertNull(model.state.value.activeTaskSummaries["t1"])
    }

    @Test
    fun taskSummariesBeyondSinglePageSurviveLaterRefresh() = runTest {
        val firstPage = (1..205).map { summary("t_$it", "Title $it") }
        val fake = FakeTaskWorkspaceApi(
            openTasks = TaskList(
                tasks = firstPage,
                counts = TaskListCounts(open = 205, closed = 0, needsYou = 0),
            ),
        )
        val model = TaskWorkspaceModel(api = fake)
        model.loadAll(active = true)
        assertEquals(205, model.state.value.taskSummaries.size)
        assertEquals(205, model.state.value.activeTaskSummaries.size)

        // The next page only carries two tasks (one renamed). Merge must retain every prior id
        // while the active snapshot contains exactly this page.
        fake.openTasks = TaskList(
            tasks = listOf(
                summary("t_1", "Renamed one"),
                summary("t_2", "Renamed two"),
            ),
            counts = TaskListCounts(open = 205, closed = 0, needsYou = 0),
        )
        model.loadAll(active = true)

        assertEquals(205, model.state.value.taskSummaries.size)
        assertEquals("Renamed one", model.state.value.taskSummaries["t_1"]?.title?.raw)
        assertEquals("Title 205", model.state.value.taskSummaries["t_205"]?.title?.raw)
        assertEquals(setOf("t_1", "t_2"), model.state.value.activeTaskSummaries.keys)
    }

    @Test
    fun hierarchyHydratedSummariesSurviveActiveRefresh() = runTest {
        val fake = FakeTaskWorkspaceApi(
            openTasks = TaskList(
                tasks = emptyList(),
                counts = TaskListCounts(open = 0, closed = 0, needsYou = 0),
            ),
            hierarchy = WorkspaceHierarchy(
                taskId = "t_parent",
                parent = summary("t_root", "Root task"),
                childItems = listOf(summary("t_child", "Child task")),
            ),
        )
        val model = TaskWorkspaceModel(api = fake)
        model.loadAll(active = true)

        model.loadHierarchy("t_parent")
        assertEquals("Root task", model.state.value.taskSummaries["t_root"]?.title?.raw)
        assertEquals("Child task", model.state.value.taskSummaries["t_child"]?.title?.raw)

        fake.openTasks = TaskList(
            tasks = listOf(summary("t_other", "Other active task")),
            counts = TaskListCounts(open = 1, closed = 0, needsYou = 0),
        )
        model.loadAll(active = true)

        // Hierarchy-hydrated parent/child titles survive the refresh for board/hierarchy rows.
        assertEquals("Root task", model.state.value.taskSummaries["t_root"]?.title?.raw)
        assertEquals("Child task", model.state.value.taskSummaries["t_child"]?.title?.raw)
        assertEquals(setOf("t_other"), model.state.value.activeTaskSummaries.keys)
    }

    @Test
    fun okrLinkedTaskInActiveSnapshotSkipsDetailFetch() = runTest {
        val fake = FakeTaskWorkspaceApi(
            openTasks = TaskList(
                tasks = listOf(summary("t_active", "Active title")),
                counts = TaskListCounts(open = 1, closed = 0, needsYou = 0),
            ),
            directionOkr = { dir, _ -> snapshotWire(dir, linkedTaskIds = listOf("t_active")) },
            taskDetail = { id, _ -> sampleTaskDetail(id, "Should not be fetched") },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.loadAll(active = true)
        model.selectDirection("dir_1")

        model.loadLinkedTaskDetails(listOf("t_active"))

        assertTrue("active snapshot must resolve without a detail request", fake.taskDetailCallIds.isEmpty())
        assertNull(model.state.value.okr.linkedTaskDetails["t_active"])
        val resolved = resolveOkrLinkedTask(
            "t_active",
            emptyMap(),
            model.state.value.activeTaskSummaries,
            emptyMap(),
        )
        assertEquals("Active title", resolved?.title)
    }

    @Test
    fun okrLinkedTaskLeavingActiveSnapshotFetchesLiveDetailInsteadOfCachedSummary() = runTest {
        val fake = FakeTaskWorkspaceApi(
            openTasks = TaskList(
                tasks = listOf(summary("t_closed", "Stale cached title")),
                counts = TaskListCounts(open = 1, closed = 0, needsYou = 0),
            ),
            directionOkr = { dir, _ -> snapshotWire(dir, linkedTaskIds = listOf("t_closed")) },
            taskDetail = { id, _ -> sampleTaskDetail(id, "Fresh live title", CoreTaskPhase.Done) },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.loadAll(active = true)

        // The task leaves the active page; its title remains only in the accumulated cache.
        fake.openTasks = TaskList(
            tasks = emptyList(),
            counts = TaskListCounts(open = 0, closed = 0, needsYou = 0),
        )
        model.loadAll(active = true)
        assertEquals("Stale cached title", model.state.value.taskSummaries["t_closed"]?.title?.raw)
        assertNull(model.state.value.activeTaskSummaries["t_closed"])

        model.selectDirection("dir_1")

        // The OKR resolver must not read the accumulated cache; it fails closed before fetch.
        assertNull(
            resolveOkrLinkedTask(
                "t_closed",
                emptyMap(),
                model.state.value.activeTaskSummaries,
                model.state.value.okr.linkedTaskDetails,
            ),
        )

        model.loadLinkedTaskDetails(listOf("t_closed"))

        assertEquals(listOf("t_closed"), fake.taskDetailCallIds)
        assertEquals(
            "Fresh live title",
            model.state.value.okr.linkedTaskDetails["t_closed"]?.title,
        )
        // The board-facing accumulated cache stays untouched by the OKR detail fetch.
        assertEquals(
            "Stale cached title",
            model.state.value.taskSummaries["t_closed"]?.title?.raw,
        )
    }

    @Test
    fun okrLinkedTaskDetail404KeepsPlaceholderAndPreservesAccumulatedSummary() = runTest {
        val fake = FakeTaskWorkspaceApi(
            openTasks = TaskList(
                tasks = listOf(summary("t_gone", "Cached title")),
                counts = TaskListCounts(open = 1, closed = 0, needsYou = 0),
            ),
            directionOkr = { dir, _ -> snapshotWire(dir, linkedTaskIds = listOf("t_gone")) },
            taskDetailFailure = HubFailure(
                HubError.Server,
                message = "not found",
                status = 404,
                code = "not_found",
            ),
        )
        val model = TaskWorkspaceModel(api = fake)
        model.loadAll(active = true)
        fake.openTasks = TaskList(
            tasks = emptyList(),
            counts = TaskListCounts(open = 0, closed = 0, needsYou = 0),
        )
        model.loadAll(active = true)
        model.selectDirection("dir_1")

        model.loadLinkedTaskDetails(listOf("t_gone"))

        assertNull(model.state.value.okr.linkedTaskDetails["t_gone"])
        assertTrue("loading cleared", "t_gone" !in model.state.value.okr.loadingLinkedTaskIds)
        // Board/decision/hierarchy still own the accumulated title independently of OKR.
        assertEquals("Cached title", model.state.value.taskSummaries["t_gone"]?.title?.raw)
    }

    @Test
    fun staleNotesPageIsDiscardedAfterSnapshotRefresh() = runTest {
        val gate = CompletableDeferred<OkrNotePageWire>()
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ -> snapshotWire(dir) },
            notesPage = { _, _, _, _ -> gate.await() },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        val pageJob = async { model.loadMoreKrNotes("kr_1") }
        testScheduler.runCurrent()

        // A snapshot refresh starts a new generation and invalidates the in-flight page token.
        model.loadDirectionOkr("dir_1")
        gate.complete(
            OkrNotePageWire(
                items = listOf(
                    OkrProgressNoteWire(id = "late_1", krId = "kr_1", text = "stale generation"),
                ),
                nextCursor = null,
            ),
        )
        pageJob.join()

        val ids = model.state.value.okr.notesFor("kr_1").map { it.id }
        assertEquals(listOf("n_1", "n_2"), ids)
        assertTrue("stale page must not merge", "late_1" !in ids)
    }

    @Test
    fun detailSeqTokensStayMonotonicAcrossRefreshAndNewPageLoads() = runTest {
        val firstGate = CompletableDeferred<OkrNotePageWire>()
        var pageCalls = 0
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ -> snapshotWire(dir) },
            notesPage = { _, _, _, _ ->
                pageCalls += 1
                if (pageCalls == 1) {
                    firstGate.await()
                } else {
                    OkrNotePageWire(
                        items = listOf(OkrProgressNoteWire(id = "n_3", krId = "kr_1", text = "next page")),
                        nextCursor = null,
                    )
                }
            },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        val first = async { model.loadMoreKrNotes("kr_1") }
        testScheduler.runCurrent()

        // Refresh bumps the generation; the pre-refresh token is still outstanding.
        model.loadDirectionOkr("dir_1")
        firstGate.complete(
            OkrNotePageWire(
                items = listOf(OkrProgressNoteWire(id = "old", krId = "kr_1", text = "stale")),
                nextCursor = null,
            ),
        )
        first.join()
        assertEquals(listOf("n_1", "n_2"), model.state.value.okr.notesFor("kr_1").map { it.id })
        assertTrue("kr_1" !in model.state.value.okr.loadingNotesKrIds)

        // A post-refresh page mints a larger global token and merges normally (no seq collision).
        model.loadMoreKrNotes("kr_1")
        assertEquals(
            listOf("n_1", "n_2", "n_3"),
            model.state.value.okr.notesFor("kr_1").map { it.id },
        )
        assertTrue("kr_1" !in model.state.value.okr.loadingNotesKrIds)
    }

    @Test
    fun failedRefreshReleasesPageLoadingStateAndDiscardsStalePage() = runTest {
        val gate = CompletableDeferred<OkrNotePageWire>()
        var failRefresh = false
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                if (failRefresh) throw HubFailure(HubError.Server, message = "boom", status = 500)
                snapshotWire(dir)
            },
            notesPage = { _, _, _, _ -> gate.await() },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        val pageJob = async { model.loadMoreKrNotes("kr_1") }
        testScheduler.runCurrent()
        assertTrue("kr_1" in model.state.value.okr.loadingNotesKrIds)

        failRefresh = true
        model.loadDirectionOkr("dir_1")
        assertTrue(
            "failed refresh must release the loading bit",
            "kr_1" !in model.state.value.okr.loadingNotesKrIds,
        )

        gate.complete(
            OkrNotePageWire(
                items = listOf(OkrProgressNoteWire(id = "late", krId = "kr_1", text = "late")),
                nextCursor = null,
            ),
        )
        pageJob.join()
        assertEquals(listOf("n_1", "n_2"), model.state.value.okr.notesFor("kr_1").map { it.id })
    }

    @Test
    fun initialOkrLoadFailureExposesErrorAndRetrySucceeds() = runTest {
        var fail = true
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                if (fail) throw HubFailure(HubError.Server, message = "boom", status = 500)
                snapshotWire(dir)
            },
        )
        val model = TaskWorkspaceModel(api = fake)

        model.selectDirection("dir_1")

        val failed = model.state.value.okr
        assertNull(failed.snapshot)
        assertTrue("transient initial failure must offer retry", failed.loadError)
        assertFalse(failed.unavailable)

        fail = false
        model.refreshDirectionOkr()

        val recovered = model.state.value.okr
        assertFalse(recovered.loadError)
        assertTrue(recovered.snapshot != null)
        assertTrue(recovered.visible)
    }

    @Test
    fun unavailableOkrFailureStaysSilentWithoutLoadError() = runTest {
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { _, _ ->
                throw HubFailure(HubError.Server, message = "not found", status = 404, code = "not_found")
            },
        )
        val model = TaskWorkspaceModel(api = fake)

        model.selectDirection("dir_1")

        val okr = model.state.value.okr
        assertTrue(okr.unavailable)
        assertFalse(okr.loadError)
        assertNull(okr.snapshot)
    }

    @Test
    fun refreshFailureKeepsSnapshotAndMarksLoadError() = runTest {
        var failRefresh = false
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ ->
                if (failRefresh) throw HubFailure(HubError.Server, message = "boom", status = 500)
                snapshotWire(dir)
            },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")
        assertNotNull(model.state.value.okr.snapshot)

        failRefresh = true
        model.refreshDirectionOkr()

        val okr = model.state.value.okr
        assertNotNull("last snapshot stays visible", okr.snapshot)
        assertTrue(okr.loadError)
        assertFalse(okr.refreshing)
    }

    @Test
    fun snapshotGenerationNeverRepeatsAcrossDirectionRevisits() = runTest {
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ -> snapshotWire(dir) },
        )
        val model = TaskWorkspaceModel(api = fake)

        model.selectDirection("dir_a")
        val genA = model.state.value.okr.okrSnapshotGen
        model.selectDirection("dir_b")
        val genB = model.state.value.okr.okrSnapshotGen
        model.selectDirection("dir_a")
        val genARevisit = model.state.value.okr.okrSnapshotGen

        assertTrue("A gen $genA must be > 0", genA > 0L)
        assertTrue("B gen $genB must exceed A $genA", genB > genA)
        assertTrue(
            "revisit gen $genARevisit must exceed B $genB and never reuse A",
            genARevisit > genB,
        )
    }

    @Test
    fun linkedTaskDetailHydratesTaskAbsentFromActiveMap() = runTest {
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ -> snapshotWire(dir, linkedTaskIds = listOf("t_closed")) },
            taskDetail = { id, _ -> sampleTaskDetail(id, "Closed after release") },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        model.loadLinkedTaskDetails(listOf("t_closed"))

        val linked = model.state.value.okr.linkedTaskDetails["t_closed"]
        assertEquals("Closed after release", linked?.title)
        assertEquals(Status.Muted, linked?.status)
        assertTrue("loading cleared", "t_closed" !in model.state.value.okr.loadingLinkedTaskIds)
    }

    @Test
    fun linkedTaskDetailFailureKeepsPlaceholderAndClearsLoading() = runTest {
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ -> snapshotWire(dir, linkedTaskIds = listOf("t_missing")) },
            taskDetailFailure = HubFailure(
                HubError.Server,
                message = "not found",
                status = 404,
                code = "not_found",
            ),
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        model.loadLinkedTaskDetails(listOf("t_missing"))

        assertNull(model.state.value.okr.linkedTaskDetails["t_missing"])
        assertTrue("loading cleared", "t_missing" !in model.state.value.okr.loadingLinkedTaskIds)
    }

    @Test
    fun staleLinkedTaskDetailIsDiscardedAfterSnapshotRefresh() = runTest {
        val gate = CompletableDeferred<CoreTaskDetail>()
        val fake = FakeTaskWorkspaceApi(
            directionOkr = { dir, _ -> snapshotWire(dir, linkedTaskIds = listOf("t_late")) },
            taskDetail = { id, _ -> gate.await() },
        )
        val model = TaskWorkspaceModel(api = fake)
        model.selectDirection("dir_1")

        val job = async { model.loadLinkedTaskDetails(listOf("t_late")) }
        testScheduler.runCurrent()
        val generationBeforeRefresh = model.state.value.okr.okrSnapshotGen
        model.loadDirectionOkr("dir_1")
        gate.complete(sampleTaskDetail("t_late", "Late title"))
        job.join()

        assertNull(model.state.value.okr.linkedTaskDetails["t_late"])
        assertEquals(generationBeforeRefresh + 1, model.state.value.okr.okrSnapshotGen)
    }
}

private fun sampleTaskDetail(
    id: String,
    title: String,
    phase: CoreTaskPhase = CoreTaskPhase.Done,
): CoreTaskDetail = CoreTaskDetail(
    task = CoreTaskDetailRow(
        summary = TaskSummary(
            id = TaskID(id),
            manager = TaskManagerID("assistant"),
            title = TaskTitle(title),
            phase = phase,
            updatedAt = "2026-12-15T08:00:00Z",
        ),
        content = CoreTaskContent(
            notes = "",
            createdAt = "2026-12-15T08:00:00Z",
            quiet = false,
        ),
    ),
    criteria = emptyList(),
    rounds = emptyList(),
    decisions = emptyList(),
)

internal class FakeTaskWorkspaceApi(
    var board: TodoBoardProjection = TodoBoardProjection(),
    var boardError: Throwable? = null,
    var reorganizeError: Throwable? = null,
    var directionOkr: (suspend (String, String?) -> DirectionOkrSnapshotWire)? = null,
    var notesPage: (suspend (String, String, String?, String?) -> OkrNotePageWire)? = null,
    var pointsPage: (suspend (String, String, String?, String?) -> OkrPointPageWire)? = null,
    var overview: (suspend (String?) -> OkrOverviewResponseWire)? = null,
    var okrFailure: Throwable? = null,
    var overviewFailure: Throwable? = null,
    var taskDetail: (suspend (String, String?) -> CoreTaskDetail)? = null,
    var taskDetailFailure: Throwable? = null,
    var hierarchy: WorkspaceHierarchy = WorkspaceHierarchy(),
    var taskDetailCallIds: MutableList<String> = mutableListOf(),
    var openTasks: TaskList = TaskList(
        tasks = emptyList(),
        counts = TaskListCounts(open = 0, closed = 0, needsYou = 0),
    ),
) : TaskWorkspaceApi {
    override suspend fun getBoard(query: WorkspaceBoardQuery, manager: String?): TodoBoardProjection {
        boardError?.let { throw it }
        return board
    }

    override suspend fun getHistory(query: WorkspaceHistoryQuery, manager: String?): WorkspaceHistoryPage =
        WorkspaceHistoryPage()

    override suspend fun getDirections(manager: String?): WorkspaceDirectionsResponse =
        WorkspaceDirectionsResponse()

    override suspend fun getWorkspaceProfile(manager: String?): WorkspaceProfileResponse =
        WorkspaceProfileResponse()

    override suspend fun getRepositories(manager: String?): WorkspaceRepositoriesResponse =
        WorkspaceRepositoriesResponse()

    override suspend fun getOpenTasks(limit: Int, manager: String?): TaskList = openTasks

    override suspend fun reorganize(request: WorkspaceReorganizeRequest, manager: String?): WorkspaceReorganizeResult {
        reorganizeError?.let { throw it }
        return WorkspaceReorganizeResult(updated = request.ids.map { WorkspaceReorganizedTask(id = it) })
    }

    override suspend fun getHierarchy(taskId: String, manager: String?): WorkspaceHierarchy =
        hierarchy.copy(taskId = taskId)

    override suspend fun setParent(taskId: String, partOf: String, manager: String?): WorkspaceHierarchyLink =
        WorkspaceHierarchyLink(taskId = taskId, partOf = partOf)

    override suspend fun detachParent(taskId: String, manager: String?): WorkspaceHierarchyLink =
        WorkspaceHierarchyLink(taskId = taskId, partOf = "")

    override suspend fun splitTask(taskId: String, request: WorkspaceSplitRequest, manager: String?): WorkspaceSplitResult =
        WorkspaceSplitResult(sourceId = taskId)

    override suspend fun mergeTasks(targetId: String, request: WorkspaceMergeRequest, manager: String?): WorkspaceMergeResult =
        WorkspaceMergeResult(targetId = targetId, sourceId = request.sourceId)

    override suspend fun getDecisionGroups(manager: String?): WorkspaceDecisionGroups =
        WorkspaceDecisionGroups()

    override suspend fun submitDecisionBatch(batch: WorkspaceDecisionBatch, manager: String?): WorkspaceDecisionReceipt =
        WorkspaceDecisionReceipt(succeeded = batch.items.size)

    override suspend fun getWriteConflicts(taskId: String?, manager: String?): WorkspaceWriteConflicts =
        WorkspaceWriteConflicts()

    override suspend fun getMergeTrain(manager: String?): WorkspaceMergeTrainSnapshot =
        WorkspaceMergeTrainSnapshot()

    override suspend fun getDirectionOkr(
        directionId: String,
        manager: String?,
    ): DirectionOkrSnapshotWire {
        okrFailure?.let { throw it }
        return directionOkr?.invoke(directionId, manager)
            ?: DirectionOkrSnapshotWire(directionId = directionId)
    }

    override suspend fun getOkrNotesPage(
        directionId: String,
        krId: String,
        cursor: String?,
        limit: Int?,
        manager: String?,
    ): OkrNotePageWire = notesPage?.invoke(directionId, krId, cursor, manager) ?: OkrNotePageWire()

    override suspend fun getOkrPointsPage(
        directionId: String,
        metricId: String,
        cursor: String?,
        limit: Int?,
        manager: String?,
    ): OkrPointPageWire = pointsPage?.invoke(directionId, metricId, cursor, manager) ?: OkrPointPageWire()

    override suspend fun getOkrOverview(manager: String?): OkrOverviewResponseWire {
        overviewFailure?.let { throw it }
        return overview?.invoke(manager) ?: OkrOverviewResponseWire()
    }

    override suspend fun getTaskDetail(taskId: String, manager: String?): CoreTaskDetail {
        taskDetailCallIds += taskId
        taskDetailFailure?.let { throw it }
        return taskDetail?.invoke(taskId, manager) ?: sampleTaskDetail(taskId, taskId)
    }
}
