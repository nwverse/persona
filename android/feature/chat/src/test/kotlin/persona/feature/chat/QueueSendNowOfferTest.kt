package persona.feature.chat

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.domain.models.keepingDetails

/**
 * Send now names the queue on screen (spec/fixtures/queue-send-now): whether the open chat offers it, and which queue
 * the row it draws names. The request itself is `QueueSendNowFixtureTest` in core:hub.
 */
class QueueSendNowOfferTest {
    private val cases: List<JsonObject> = run {
        val root = generateSequence(File(System.getProperty("persona.repo.root") ?: System.getProperty("user.dir")).absoluteFile) { it.parentFile }
            .first { File(it, "spec/fixtures/queue-send-now/cases.json").isFile }
        JsonCodec.parseToJsonElement(File(root, "spec/fixtures/queue-send-now/cases.json").readText())
            .jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
    }

    private fun rows(case: JsonObject) = case.getValue("input").jsonObject.getValue("rows").jsonArray.map { JsonCodec.decodeFromJsonElement<Session>(it) }

    private fun check(case: JsonObject, shown: Session) {
        val name = case.getValue("name").jsonPrimitive.content
        val expected = case.getValue("expected").jsonObject
        assertEquals(name, expected.getValue("shows").jsonArray.map { it.jsonPrimitive.content }, shown.queued)
        assertEquals(name, expected.getValue("offered").jsonPrimitive.boolean, shown.sendsQueueNow)
        val request = expected["request"] ?: return
        val named = (request as? JsonObject)?.get("expected_queue_revision")?.jsonPrimitive?.contentOrNull
        assertEquals(name, named.orEmpty(), shown.capabilities?.queueRevision.orEmpty())
        assertEquals(name, request == JsonNull, named == null)
    }

    /** The chat merges every row of the list into what it holds, with no row of its own read in between. */
    @Test fun theOpenChatNamesTheQueueItDraws() {
        assertTrue(cases.isNotEmpty())
        cases.forEach { case -> check(case, rows(case).reduce { held, row -> sessionWithDetail(row, held, null) }) }
    }

    /** As in the app: the list keeps its own merged row first, and the chat merges that one. */
    @Test fun theListsOwnMergeChangesNothing() = cases.forEach { case ->
        var listed: Session? = null
        var shown: Session? = null
        rows(case).forEach { row ->
            val merged = listed?.let { row.keepingDetails(it) } ?: row
            listed = merged
            shown = sessionWithDetail(merged, shown, null)
        }
        check(case, shown!!)
    }

    /** The chat goes on holding the last complete row it read while summaries arrive. */
    @Test fun theExactRowHeldThroughSummariesChangesNothing() = cases.forEach { case ->
        var exact: Session? = null
        var shown: Session? = null
        rows(case).forEach { row ->
            if (row.waiting == null) exact = row
            shown = sessionWithDetail(row, shown, null, exact)
        }
        check(case, shown!!)
    }

    /** No name is not the same name: an agent that names no queue is offered again with its next complete row. */
    @Test fun anUnreadQueueWithoutANameDoesNotOutliveItsRow() {
        val case = cases.first { it.getValue("name").jsonPrimitive.content == "an_older_node_gets_the_request_it_knows" }
        val read = rows(case).last()
        val unread = read.copy(queued = null, capabilities = read.capabilities?.copy(queueUnverified = true))
        val shown = sessionWithDetail(read.copy(queued = null, waiting = true), unread, null, read)
        assertEquals(read.queued, shown.queued)
        assertTrue(shown.sendsQueueNow)
    }

    /** A resumed agent's receipt may leave the queue out: the one kept from before keeps its own name. */
    @Test fun aResumedAgentsQueueKeepsItsOwnName() {
        val case = cases.first { it.getValue("name").jsonPrimitive.content == "a_summary_does_not_rename_the_queue_it_leaves_out" }
        val (base, receipt) = rows(case)
        check(case, mergedResumedSession(base, receipt))
        val next = receipt.copy(queued = listOf("the next one"))
        assertEquals("rev-b", mergedResumedSession(base, next).capabilities?.queueRevision)
        assertEquals(null, mergedResumedSession(base, next.copy(capabilities = null)).capabilities?.queueRevision)
    }

    /** A complete row read for a summary brings its queue and that queue's name together. */
    @Test fun aCompleteRowReadForASummaryBringsItsOwnName() {
        val case = cases.first { it.getValue("name").jsonPrimitive.content == "a_summary_does_not_rename_the_queue_it_leaves_out" }
        val (held, summary) = rows(case)
        val read = held.copy(queued = listOf("the next one"), capabilities = summary.capabilities)
        val shown = sessionWithDetail(summary, held, null, read)
        assertEquals(listOf("the next one"), shown.queued)
        assertEquals(summary.capabilities?.queueRevision, shown.capabilities?.queueRevision)
        assertTrue(shown.sendsQueueNow)
    }
}
