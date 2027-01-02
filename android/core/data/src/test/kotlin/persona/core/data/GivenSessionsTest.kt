package persona.core.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.yield
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.*
import persona.core.contracts.api.*

/** What the hub's list says in this run of the app, apart from the rows an earlier run kept (#52029). */
@OptIn(ExperimentalCoroutinesApi::class)
class GivenSessionsTest {
    @get:Rule val folder = TemporaryFolder()

    @Test fun aKeptRowIsShownAndIsNotAmongThem() = runTest {
        val disk = ListSnapshotStore(folder.newFolder())
        disk.save("sessions", listOf(Session("box", "kept"), Session("box", "stays")))
        val gate = CompletableDeferred<Unit>()
        var rows = listOf(Session("box", "stays"))
        var fails = true
        val transport = object : ChatTransport {
            override suspend fun machines() = listOf(Machine("box", "Box", online = true))
            override suspend fun sessions() = error("unused")
            override suspend fun sessionPage(filter: SessionListFilter, cursor: String?, since: String?): SessionListPage {
                if (fails) throw java.io.IOException("502")
                gate.await()
                return SessionListPage(sessions = rows, hasMore = false, revision = "r1", total = rows.size)
            }
            override suspend fun sessionCounts(filter: SessionListFilter) = SessionListCounts(total = 1, revision = "r1")
            override suspend fun items(session: SessionKey, query: ItemsQuery) = ItemsResponse()
            override suspend fun interactions() = emptyList<Interaction>()
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun image(session: SessionKey, itemId: String) = byteArrayOf()
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = error("unused")
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.Connecting)
            override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val repo = HubSessionsRepository(transport, connection, backgroundScope, disk)
        val given = mutableListOf<List<String>>()
        backgroundScope.launch { repo.given.collect { list -> given += list.map { it.sessionId } } }
        repo.sessions.first { it.size == 2 }
        connection.state.value = ConnectionState.Online
        repeat(200) { yield(); advanceTimeBy(50); runCurrent() }
        assertEquals("a list that cannot be read", listOf("kept", "stays") to emptyList<List<String>>(), repo.sessions.value.map { it.sessionId } to given)
        fails = false
        // back at once: the connection was online all the while, and only a new hello says that it is another one
        connection.events.emit(Hello(features = listOf("sessions_list")))
        repeat(200) { yield(); advanceTimeBy(50); runCurrent() }
        assertEquals("nor one that is on its way", emptyList<List<String>>(), given)
        gate.complete(Unit)
        while (given.isEmpty()) { yield(); advanceTimeBy(50); runCurrent() }
        assertEquals("never the kept row, not even for a moment", listOf("stays"), given.first())
        connection.state.value = ConnectionState.Connecting; runCurrent()
        assertEquals("a lost connection takes nothing back", listOf("stays"), given.last())
    }
}
