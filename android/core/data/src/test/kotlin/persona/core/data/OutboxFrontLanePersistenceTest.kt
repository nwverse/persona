package persona.core.data

import android.database.sqlite.SQLiteDatabase
import androidx.room.Room
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import java.io.File

/**
 * The front lane's marks (#52083) survive the app's process. The message a "Send to Persona instead" takes back and
 * its part are in the database, so the try after a relaunch asks the same, and a tap after it still sends nothing
 * twice. So are the mark of a message typed in the main conversation's composer and the message it was typed right
 * after, which the hub hashes with the rest of the body under the message's id. Version 9 rows migrate with none.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class OutboxFrontLanePersistenceTest {
    @get:Rule val folder = TemporaryFolder()
    private val scope = HubScope("hub", "front-lane-persistence-test")
    private var database: PersistentDatabase? = null

    @After fun close() {
        database?.close()
        database = null
    }

    private fun open(file: File): PersistentDatabase = Room.databaseBuilder(
        RuntimeEnvironment.getApplication(), PersistentDatabase::class.java, file.absolutePath,
    ).allowMainThreadQueries().build().also { database = it }

    private class RecordingTransport(ready: Boolean) : MessageTransport {
        override val readyToSend = MutableStateFlow(ready)
        override val supportsClientOps = false
        val requests = MutableStateFlow<List<MessageRequest>>(emptyList())
        override suspend fun send(request: MessageRequest): MessageTransportResult {
            requests.value = requests.value + request
            return MessageTransportResult.Accepted
        }
    }

    @Test fun takeBackSurvivesReopenAndAsksTheSameFromAFreshSender() = runBlocking {
        val file = folder.newFile("outbox-front-lane.db")
        val session = SessionKey("machine", "main")

        // Process 1: the owner taps while offline; one of two requests of a message, the whole of another, and a plain message.
        var db = open(file)
        val firstScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        // One instant for everything written here: the two typed messages are then surely within the two seconds.
        val written = System.currentTimeMillis()
        val firstSender = OutboxMessageSender(scope, RoomOutboxStore(db, scope), RecordingTransport(ready = false), firstScope) { written }
        try {
            assertTrue(firstSender.takeBackFromLead(session, "book the dentist for Friday", "back-part", "first-message", 1))
            assertTrue(firstSender.takeBackFromLead(session, "Move the download button up", "back-whole", "other-message", null))
            firstSender.send(session, "hello", "plain")
            // Typed in the main conversation's composer, the second right after the first (the clock stands still).
            firstSender.sendTypedInMain(session, "Move the download button up", "typed-first", null, null, null)
            firstSender.sendTypedInMain(session, "and make it blue", "typed-after", null, null, null)
            withTimeout(5_000) { RoomOutboxStore(db, scope).entries.first { it.size == 5 } }
        } finally {
            firstSender.close()
            firstScope.cancel()
        }
        db.close()
        database = null

        // Process 2: the rows say what each one takes back, and the fresh sender asks exactly that.
        db = open(file)
        val store = RoomOutboxStore(db, scope)
        val restored = store.entries.first().associateBy { it.clientMessageId }
        assertEquals("first-message", restored.getValue("back-part").frontLaneBack)
        assertEquals(1, restored.getValue("back-part").frontLaneBackPart)
        assertEquals("other-message", restored.getValue("back-whole").frontLaneBack)
        assertNull(restored.getValue("back-whole").frontLaneBackPart)
        assertNull(restored.getValue("plain").frontLaneBack)
        assertNull(restored.getValue("plain").frontLaneBackPart)
        assertFalse(restored.getValue("plain").frontLane)
        assertNull(restored.getValue("plain").frontLaneFollows)
        assertTrue(restored.getValue("back-part").frontLane)
        assertTrue(restored.getValue("back-whole").frontLane)
        assertTrue(restored.getValue("typed-first").frontLane)
        assertNull(restored.getValue("typed-first").frontLaneFollows)
        assertTrue(restored.getValue("typed-after").frontLane)
        assertEquals("typed-first", restored.getValue("typed-after").frontLaneFollows)

        val secondScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val online = RecordingTransport(ready = true)
        val secondSender = OutboxMessageSender(scope, store, online, secondScope)
        try {
            val sent = withTimeout(5_000) { online.requests.first { it.size == 5 } }
            assertEquals("back-part", sent[0].clientMessageId)
            assertEquals("book the dentist for Friday", sent[0].text)
            assertEquals("first-message", sent[0].frontLaneBack)
            assertEquals(1, sent[0].frontLaneBackPart)
            assertEquals("other-message", sent[1].frontLaneBack)
            assertNull(sent[1].frontLaneBackPart)
            assertNull(sent[2].frontLaneBack)
            // Only what the owner typed in the main composer and the take-backs declare the lane, as before the restart.
            assertEquals(listOf(true, true, false, true, true), sent.map { it.frontLane })
            assertEquals("agent_message_hold", sent[2].headers["X-Persona-Features"])
            assertEquals("agent_message_hold, front_lane", sent[4].headers["X-Persona-Features"])
            assertEquals("typed-first", sent[3].clientMessageId)
            assertNull(sent[3].frontLaneFollows)
            assertEquals("typed-after", sent[4].clientMessageId)
            assertEquals("typed-first", sent[4].frontLaneFollows)
            // The receipt still offered its button when the app came back: the first ask stands, and nothing is added.
            assertFalse(secondSender.takeBackFromLead(session, "book the dentist for Friday", "back-again", "first-message", 1))
            assertEquals(5, store.entries.first().size)
        } finally {
            secondSender.close()
            secondScope.cancel()
        }
    }

    @Test fun versionNineRowsMigrateAsOrdinaryMessages() = runBlocking {
        val file = folder.newFile("migration-v9.db")
        val sqlite = SQLiteDatabase.openOrCreateDatabase(file, null)
        try {
            sqlite.execSQL("CREATE TABLE IF NOT EXISTS outbox (position INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, scope TEXT NOT NULL, machine TEXT NOT NULL, session TEXT NOT NULL, client_msg_id TEXT NOT NULL, text TEXT NOT NULL, clear_draft TEXT, state TEXT NOT NULL, error TEXT, created_at INTEGER NOT NULL, main_target INTEGER NOT NULL DEFAULT 0, op_id TEXT, launcher TEXT, model TEXT, apply_switch INTEGER NOT NULL DEFAULT 0, via TEXT, reason TEXT, steer INTEGER)")
            sqlite.execSQL("CREATE UNIQUE INDEX IF NOT EXISTS index_outbox_scope_client_msg_id ON outbox (scope, client_msg_id)")
            sqlite.execSQL("CREATE TABLE IF NOT EXISTS drafts (scope TEXT NOT NULL, machine TEXT NOT NULL, session TEXT NOT NULL, text TEXT NOT NULL, version INTEGER NOT NULL, attachments TEXT NOT NULL DEFAULT '[]', session_version TEXT, PRIMARY KEY(scope, machine, session))")
            sqlite.execSQL("CREATE TABLE IF NOT EXISTS main_conversation (scope TEXT NOT NULL, machine TEXT, session TEXT, PRIMARY KEY(scope))")
            sqlite.execSQL("CREATE TABLE IF NOT EXISTS room_master_table (id INTEGER PRIMARY KEY, identity_hash TEXT)")
            sqlite.execSQL("INSERT INTO room_master_table (id, identity_hash) VALUES (42, 'dab320060e0ef3bf1e1c34159497e212')")
            sqlite.execSQL("INSERT INTO outbox (scope, machine, session, client_msg_id, text, state, created_at, steer) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
                arrayOf<Any>(scope.path, "machine", "session", "old-v9", "typed", "queued", 1, 1))
            sqlite.version = 9
        } finally {
            sqlite.close()
        }
        val db = open(file)
        assertEquals(10, db.openHelper.readableDatabase.version)
        val restored = RoomOutboxStore(db, scope).entries.first().single()
        assertEquals("old-v9", restored.clientMessageId)
        assertEquals(true, restored.steer)
        assertNull(restored.frontLaneBack)
        assertNull(restored.frontLaneBackPart)
        assertFalse(restored.frontLane)
        assertNull(restored.frontLaneFollows)
    }
}
