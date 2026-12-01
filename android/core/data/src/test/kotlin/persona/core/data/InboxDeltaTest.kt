package persona.core.data

import java.nio.file.Files
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.job
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.SessionsRepository

/**
 * The Inbox follows the hub's list with `since` (docs/protocol/protocol.md "Inbox delta") as the iOS and web apps do.
 * Before, every inbox event downloaded and decoded the whole list: megabytes on a busy hub, mostly done items kept for
 * undo, and one of the allocations a phone ran out of heap on.
 */
class InboxDeltaTest {
    @Test fun anAnswerWithoutADeltaIsTheWholeList() {
        val whole = listOf(item("a", "2026-12-01T10:00:00Z"), item("b", "2026-12-01T09:00:00Z"))
        val body = buildJsonObject { put("cursor", "c1"); put("items", JsonArray(whole)) }
        assertEquals(whole, inboxList(body, held = listOf(item("old", "2026-12-01T08:00:00Z"))))
        assertEquals(whole, inboxList(body, held = null))
    }

    @Test fun aDeltaChangesRemovesAndAddsByManagerAndIdInTheHubsOrder() {
        val held = listOf(
            item("a", "2026-12-01T10:00:00Z"),
            item("b", "2026-12-01T09:00:00Z"),
            item("c", "2026-12-01T08:00:00Z"),
            item("a", "2026-12-01T07:00:00Z", manager = "second"),
        )
        val changedB = item("b", "2026-12-01T11:00:00+08:00", title = "b changed")
        val body = buildJsonObject {
            put("cursor", "c2"); put("delta", true)
            put("items", JsonArray(listOf(changedB, item("new", "2026-12-01T09:30:00Z"), item("z", "2026-12-01T12:00:00Z", manager = "second"))))
            put("removed", JsonArray(listOf(buildJsonObject { put("id", "c") }, buildJsonObject { put("id", "a"); put("manager", "elsewhere") })))
        }
        val list = inboxList(body, held)
        assertEquals(
            "each manager's items together, newest first; an id is the same item only under the same manager",
            listOf("a" to "", "new" to "", "b" to "", "z" to "second", "a" to "second"),
            list.map { it.string("id") to it.string("manager") },
        )
        assertEquals("b changed", list.single { it.string("id") == "b" }.string("title"))
        assertSame("an unchanged item is the one held", held[0], list[0])
    }

    @Test fun refreshesAskWithTheCursorAndApplyTheDelta() = runTest {
        val transport = DeltaTransport()
        val directory = Files.createTempDirectory("inbox-delta-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val repository = RealInboxRepository(
                object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) },
                InboxReplyJournal(directory, transport.scope),
                object : SessionsRepository {
                    override val machines = MutableStateFlow<List<Machine>>(emptyList())
                    override val sessions = MutableStateFlow<List<Session>>(emptyList())
                    override suspend fun refresh() = Unit
                },
                object : InteractionCenter {
                    override val pending = MutableStateFlow<List<Interaction>>(emptyList())
                    override suspend fun refresh() = Unit
                    override suspend fun resolve(id: String, resolution: Resolution) = Unit
                }, owner,
            ) { _, _ -> error("unused") }
            runCurrent()

            transport.answer = buildJsonObject {
                put("cursor", "c1")
                put("items", JsonArray(listOf(item("a", "2026-12-01T10:00:00Z"), item("b", "2026-12-01T09:00:00Z"))))
            }
            repository.refresh()
            transport.answer = buildJsonObject {
                put("cursor", "c2"); put("delta", true)
                put("items", JsonArray(listOf(item("c", "2026-12-01T11:00:00Z"))))
                put("removed", JsonArray(listOf(buildJsonObject { put("id", "b") })))
            }
            repository.refresh()
            assertEquals(listOf("a", "c"), repository.snapshot.value.records.map { it.item.id }.sorted())

            // An older hub or manager answers without a cursor: the next read asks for the whole list again.
            transport.answer = buildJsonObject { put("items", JsonArray(listOf(item("d", "2026-12-01T12:00:00Z")))) }
            repository.refresh()
            repository.refresh()
            assertEquals(listOf("0", "c1", "c2", "0"), transport.asked)
            assertEquals(listOf("d"), repository.snapshot.value.records.map { it.item.id })
        } finally {
            owner.coroutineContext.job.cancelAndJoin()
            directory.deleteRecursively()
        }
    }

    private class DeltaTransport : InboxAssistantTransport {
        override val scope = "delta/test"
        val asked = mutableListOf<String>()
        var answer = JsonObject(emptyMap())
        override suspend fun inbox() = error("the list is asked with since")
        override suspend fun inbox(since: String): JsonObject { asked += since; return answer }
        override suspend fun mutes() = buildJsonObject {
            put("spaces", JsonArray(emptyList())); put("sessions", JsonArray(emptyList())); put("allowed", JsonArray(emptyList()))
        }
        override suspend fun setDone(itemId: String, done: Boolean) = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = JsonObject(emptyMap())
        override suspend fun assistant() = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean) = JsonObject(emptyMap())
        override suspend fun pins() = JsonObject(emptyMap())
        override suspend fun media(ref: String) = ByteArray(0)
        override suspend fun setDone(items: List<InboxDoneTarget>, done: Boolean) = JsonObject(emptyMap())
    }

    private companion object {
        fun item(id: String, updated: String, manager: String? = null, title: String = id) = buildJsonObject {
            put("id", id); put("title", title); put("status", "action"); put("updated_at", updated)
            manager?.let { put("manager", it) }
        }
    }
}
