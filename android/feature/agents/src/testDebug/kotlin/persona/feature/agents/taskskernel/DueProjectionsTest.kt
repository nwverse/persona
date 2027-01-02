package persona.feature.agents.taskskernel

import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test
import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.api.PersonalTodoPage
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoID
import persona.core.domain.tasks.TodoDueSection

class DueProjectionsTest {
    @Test fun thePersonalReaderActuallyRetainsVisibleUnknownBucketsAndRepeatedIds() {
        val row = PersonalTodoItem(TodoID("a"), "one", createdAt = "", updatedAt = "")
        val visible = listOf(row)
        val future = TodoBoardDueKey.Unknown("this_week")
        val due = TodoBoardDue(listOf(TodoBoardDueGroup(future, 1, 1, listOf(row.id)),
            TodoBoardDueGroup(TodoBoardDueKey.Later, 1, 1, listOf(row.id, row.id))))
        val local = TasksKernelFormat.personalDueSections(PersonalTodoPage(visible, due), visible, false)
        observePersonalDue(due, visible, false, local) { _, _, _, read ->
            val sections = read()
            assertEquals(listOf(future, TodoBoardDueKey.Later), sections.map { it.key })
            assertEquals(listOf(1, 2), sections.map { it.count })
            assertEquals(listOf(row, row), sections.last().items)
        }
    }
    @Test fun readerForwardsTheActualRowsAndCountsWithoutMappingOnTheCaller() {
        val a = PersonalTodoItem(TodoID("a"), "one", createdAt = "", updatedAt = "")
        val b = a.copy(id = TodoID("b"))
        val visible = listOf(a, b)
        val due = TodoBoardDue(listOf(TodoBoardDueGroup(TodoBoardDueKey.Later, 7, 7, listOf(b.id, a.id))))
        for (narrowed in listOf(false, true)) {
            val local = TasksKernelFormat.personalDueSections(PersonalTodoPage(visible, due), visible, narrowed)
            var mapped = false
            val recorded = object : AbstractList<PersonalTodoDueSection>() {
                override val size = local.size
                override fun get(index: Int): PersonalTodoDueSection { mapped = true; return local[index] }
            }
            lateinit var onWorker: () -> List<TodoDueSection<PersonalTodoItem>>
            observePersonalDue(due, visible, narrowed, recorded) { board, rows, filtered, read ->
                assertSame(due, board)
                assertSame(visible, rows)
                assertEquals(narrowed, filtered)
                onWorker = read
            }
            check(!mapped)
            val section = onWorker().single()
            check(mapped)
            assertSame(local.single().items, section.items)
            assertEquals(listOf(b, a), section.items)
            assertEquals(if (narrowed) 2 else 7, section.count)
        }
    }
}
