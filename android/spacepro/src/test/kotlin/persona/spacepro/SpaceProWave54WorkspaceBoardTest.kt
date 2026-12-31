package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.WorkspaceBoardActivityPage
import persona.core.contracts.WorkspaceBoardCard
import persona.core.contracts.WorkspaceBoardColumn
import persona.core.contracts.WorkspaceBoardMutation
import persona.core.contracts.WorkspaceBoardSettings
import persona.core.contracts.WorkspaceBoardState
import persona.core.contracts.WorkspaceCatalogResponse
import persona.core.contracts.api.WorkspaceBoardActivityDetailResult
import persona.core.contracts.api.WorkspaceBoardActivityPageResult
import persona.core.contracts.api.WorkspaceBoardApi
import persona.core.contracts.api.WorkspaceBoardMutateResult
import persona.core.contracts.api.WorkspaceBoardReadResult
import persona.core.contracts.api.WorkspaceBoardSettingResult
import persona.spacepro.state.SpatialWorkspaceBoardCoordinator
import persona.spacepro.state.SpatialWorkspaceBoardPolicy
import persona.spacepro.state.SpatialWorkspaceBoardReducer
import persona.spacepro.state.SpatialWorkspaceBoardState
import kotlin.random.Random

class SpaceProWave54WorkspaceBoardTest {

    private class FakeWorkspaceBoardApi : WorkspaceBoardApi {
        var settingsResult: WorkspaceBoardSettingResult = WorkspaceBoardSettingResult.Loaded(WorkspaceBoardSettings(enabled = true, canWrite = true))
        var boardHandler: suspend () -> WorkspaceBoardReadResult = {
            WorkspaceBoardReadResult.Loaded(
                WorkspaceBoardState(
                    revision = 1L,
                    canWrite = true,
                    columns = listOf(
                        WorkspaceBoardColumn("todo", "Todo"),
                        WorkspaceBoardColumn("doing", "Doing"),
                    ),
                    cards = listOf(
                        WorkspaceBoardCard("c1", "m1", "w1", "Alpha", "/repo/a", "git", columnId = "todo", pinned = false),
                        WorkspaceBoardCard("c2", "m1", "w2", "Beta", "/repo/b", "git", columnId = "todo", pinned = true),
                    ),
                ),
            )
        }
        var mutateHandler: suspend (WorkspaceBoardMutation) -> WorkspaceBoardMutateResult = { mut ->
            WorkspaceBoardMutateResult.Saved(
                WorkspaceBoardState(
                    revision = mut.revision + 1L,
                    canWrite = true,
                    columns = listOf(WorkspaceBoardColumn("todo", "Todo"), WorkspaceBoardColumn("doing", "Doing")),
                    cards = listOf(
                        WorkspaceBoardCard("c1", "m1", "w1", "Alpha", "/repo/a", "git", columnId = mut.columnId ?: "todo"),
                    ),
                ),
            )
        }

        override suspend fun readSettings() = settingsResult
        override suspend fun putSettings(enabled: Boolean) = WorkspaceBoardSettingResult.Loaded(WorkspaceBoardSettings(enabled = enabled, canWrite = true))
        override suspend fun readBoard() = boardHandler()
        override suspend fun mutateBoard(mutation: WorkspaceBoardMutation) = mutateHandler(mutation)
        override suspend fun listWorkspaces(fresh: Boolean) = WorkspaceCatalogResponse()
        override suspend fun readActivity(before: String?, limit: Int, cardId: String?) = WorkspaceBoardActivityPageResult.Loaded(WorkspaceBoardActivityPage())
        override suspend fun readActivityDetail(revision: String, offset: Int, limit: Int) = WorkspaceBoardActivityDetailResult.NotFound
    }

    @Test
    fun coordinatorSupportsBoardActionsConflictAndCommitFencing() = runBlocking {
        val fake = FakeWorkspaceBoardApi()
        val coordinator = SpatialWorkspaceBoardCoordinator({ fake }, { 1L })
        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals("todo", coordinator.state.value.selectedColumnId)

        val sorted = SpatialWorkspaceBoardPolicy.cardsForColumn(coordinator.state.value.board!!.cards, "todo", false)
        assertEquals(listOf("c2", "c1"), sorted.map { it.id })
        assertFalse(SpatialWorkspaceBoardPolicy.redact("Cookie: sid=SECRET123").orEmpty().contains("SECRET123"))

        assertTrue(coordinator.moveCard("c1", "doing"))
        assertEquals(2L, coordinator.state.value.revision)

        fake.mutateHandler = { WorkspaceBoardMutateResult.Conflict("stale") }
        assertFalse(coordinator.setCardPinned("c1", true))
        assertTrue(coordinator.state.value.conflictPending)
        assertEquals(SpatialWorkspaceBoardPolicy.ERROR_CONFLICT, coordinator.state.value.errorKey)

        // Mid-mutation refresh cannot overwrite committed save.
        fake.mutateHandler = { mut ->
            WorkspaceBoardMutateResult.Saved(
                WorkspaceBoardState(
                    revision = mut.revision + 1L,
                    canWrite = true,
                    columns = listOf(WorkspaceBoardColumn("todo", "Todo")),
                    cards = listOf(WorkspaceBoardCard("fresh", "m1", "w1", "Fresh", "/f", "git", columnId = "todo")),
                ),
            )
        }
        val started = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        fake.boardHandler = {
            started.complete(Unit)
            gate.await()
            WorkspaceBoardReadResult.Loaded(WorkspaceBoardState(revision = 0L, canWrite = true))
        }
        val staleRefresh = async { coordinator.refresh() }
        started.await()
        assertTrue(coordinator.addColumn("Review"))
        gate.complete(Unit)
        staleRefresh.await()
        assertEquals(listOf("fresh"), coordinator.state.value.board?.cards?.map { it.id })
        assertFalse(coordinator.state.value.loading)

        // When settings.enabled == false, refresh skips readBoard() and disables writes.
        var boardReads = 0
        fake.settingsResult = WorkspaceBoardSettingResult.Loaded(WorkspaceBoardSettings(enabled = false, canWrite = true))
        fake.boardHandler = {
            boardReads += 1
            WorkspaceBoardReadResult.Loaded(WorkspaceBoardState(revision = 9L, canWrite = true))
        }
        coordinator.refresh()
        assertEquals(0, boardReads)
        assertFalse(coordinator.state.value.isBoardEnabled)
        assertFalse(coordinator.state.value.canWrite)

        // Re-enabling reloads the board automatically.
        assertTrue(coordinator.toggleBoardEnabled(true))
        assertEquals(1, boardReads)
        assertTrue(coordinator.state.value.isBoardEnabled)
        assertTrue(coordinator.state.value.canWrite)
    }

    @Test
    fun seededReducerDeduplicatesAndIsolatesGenerations() {
        val rng = Random(54_054L)
        var state = SpatialWorkspaceBoardState(hubGeneration = 2L)
        repeat(200) { step ->
            val cols = listOf(
                WorkspaceBoardColumn("col-${step % 2}", "Col A"),
                WorkspaceBoardColumn("col-${step % 2}", "Col Dup"),
            )
            val cards = listOf(
                WorkspaceBoardCard("card-${step % 3}", "m", "w", "T", "/", "git", columnId = cols.first().id, pinned = rng.nextBoolean()),
                WorkspaceBoardCard("card-${step % 3}", "m", "w", "Dup", "/", "git", columnId = cols.first().id),
            )
            state = SpatialWorkspaceBoardReducer.applyLoaded(
                state,
                2L,
                WorkspaceBoardSettingResult.Loaded(WorkspaceBoardSettings(true, true)),
                WorkspaceBoardReadResult.Loaded(WorkspaceBoardState(revision = step.toLong(), columns = cols, cards = cards, canWrite = true)),
            )
            assertEquals(1, state.columns.size)
            assertEquals(1, state.board?.cards?.size)
            assertEquals(state, SpatialWorkspaceBoardReducer.applyMutateResult(state, 999L, WorkspaceBoardMutateResult.Unsupported))
        }
    }
}
