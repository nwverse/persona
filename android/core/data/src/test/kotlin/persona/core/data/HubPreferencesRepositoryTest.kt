package persona.core.data

import persona.core.contracts.SessionKey
import persona.core.contracts.Session
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonUnseen
import persona.core.domain.tasks.buildOverviewSnapshot
import persona.core.contracts.api.*
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

@OptIn(ExperimentalCoroutinesApi::class)
class HubPreferencesRepositoryTest {
    @get:Rule val temporary = TemporaryFolder()

    @Test fun acknowledgedAgentMutesPublishWithoutAnotherNetworkRequest() = runTest {
        var reads = 0
        val transport = object : HubPreferencesTransport {
            override suspend fun pins(): HubPreferenceSet { reads++; return HubPreferenceSet(sessions = listOf("machine/pinned")) }
            override suspend fun mutes(): HubPreferenceSet { reads++; return HubPreferenceSet() }
            override suspend fun putPins(value: HubPreferenceSet) = error("Unexpected write")
            override suspend fun putMutes(value: HubPreferenceSet) = error("Unexpected write")
            override suspend fun seen(session: SessionKey) = Unit
        }
        val repository = HubPreferencesRepository(transport, backgroundScope)
        runCurrent()
        val before = reads
        val mutes = HubPreferenceSet(spaces = listOf("machine/project"), sessions = listOf("machine/muted"),
            allowed = setOf("machine/allowed"))
        repository.acceptAgentPreferences(mutes = mutes)
        assertEquals(before, reads)
        assertEquals(mutes, repository.preferences.value.mutes)
        assertEquals(listOf("machine/pinned"), repository.preferences.value.pins.sessions)
    }

    /** The kept mutes are an earlier run's: another device can have muted something since (#52029). They are told apart, and asked for until there is an answer. */
    @Test fun keptMutesAreNotTheHubsAnswerWhichIsAskedForUntilItComes() = runTest {
        val kept = HubPreferenceSet(sessions = listOf("machine/old"))
        val disk = ListSnapshotStore(temporary.newFolder())
        disk.save("preferences", HubPreferencesSnapshot(mutes = kept))
        var reads = 0
        var fails = true
        val transport = object : HubPreferencesTransport {
            override suspend fun pins() = HubPreferenceSet()
            override suspend fun mutes(): HubPreferenceSet { reads++; if (fails) throw java.io.IOException("502"); return HubPreferenceSet(sessions = listOf("machine/new")) }
            override suspend fun putPins(value: HubPreferenceSet) = Unit
            override suspend fun putMutes(value: HubPreferenceSet) = Unit
            override suspend fun seen(session: SessionKey) = Unit
        }
        val connection = object : HubConnection {
            override val state = kotlinx.coroutines.flow.MutableStateFlow(ConnectionState.Connecting)
            override val events = kotlinx.coroutines.flow.MutableSharedFlow<persona.core.contracts.ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: kotlinx.serialization.json.JsonObject) = true
        }
        val repository = HubPreferencesRepository(transport, backgroundScope, disk)
        // a snapshot is read on the IO threads, so wait for what it brings instead of for the test's own scheduler
        repository.preferences.first { it.mutes == kept }
        val given = mutableListOf<HubPreferenceSet?>()
        backgroundScope.launch { repository.mutesGiven.collect(given::add) }
        backgroundScope.launch { repository.askUntilAnswered(connection) }
        runCurrent()
        while (reads < 1) { kotlinx.coroutines.yield(); runCurrent() }
        assertEquals("what the phone kept is shown, and is not the hub's word", kept to listOf(null), repository.preferences.value.mutes to given)
        val start = reads
        connection.state.value = ConnectionState.Online; runCurrent()
        assertEquals("a connection", 1, reads - start)
        repeat(20) { connection.events.emit(persona.core.contracts.SessionsListEvent("r")); runCurrent() }
        assertEquals("and hints 1, 2, 4, 8 and 16", 6, reads - start)
        fails = false
        connection.state.value = ConnectionState.Connecting; runCurrent(); connection.state.value = ConnectionState.Online; runCurrent()
        while (given.size < 2) { kotlinx.coroutines.yield(); runCurrent() }
        assertEquals(listOf(null, listOf("machine/new")), given.map { it?.sessions })
        val after = reads
        repeat(5) { connection.events.emit(persona.core.contracts.SessionsListEvent("r")); runCurrent() }
        assertEquals("then it is quiet", after, reads)
    }

    @Test fun failedPinRollsBackOptimisticStateAndDoesNotPersistIt() = runTest {
        val original = HubPreferenceSet(spaces = listOf("machine/project"), sessions = listOf("machine/old"))
        val requested = CompletableDeferred<HubPreferenceSet>()
        val response = CompletableDeferred<Unit>()
        val transport = object : HubPreferencesTransport {
            override suspend fun pins() = original
            override suspend fun mutes() = HubPreferenceSet(allowed = setOf("machine/allowed"))
            override suspend fun putPins(value: HubPreferenceSet) { requested.complete(value); response.await() }
            override suspend fun putMutes(value: HubPreferenceSet) = Unit
            override suspend fun seen(session: SessionKey) = Unit
        }
        val disk = ListSnapshotStore(temporary.newFolder())
        val repository = HubPreferencesRepository(transport, backgroundScope, disk)
        repository.refresh()
        var failure: Throwable? = null
        val write = launch { failure = runCatching { repository.togglePin("machine/new") }.exceptionOrNull() }
        val sent = requested.await()
        assertEquals(original.spaces, sent.spaces)
        assertEquals(listOf("machine/old", "machine/new"), repository.preferences.value.pins.sessions)
        assertEquals(original, disk.restore<HubPreferencesSnapshot>("preferences")!!.pins)
        response.completeExceptionally(java.io.IOException("Write rejected"))
        write.join()
        assertNotNull(failure)
        assertEquals(original, repository.preferences.value.pins)
        assertEquals(original, disk.restore<HubPreferencesSnapshot>("preferences")!!.pins)
        runCurrent()
    }

    @Test fun markSeenIsTheUsersOwnMarkAsRead() = runTest {
        val sent = mutableListOf<String>()
        val transport = object : HubPreferencesTransport {
            override suspend fun pins() = HubPreferenceSet()
            override suspend fun mutes() = HubPreferenceSet()
            override suspend fun putPins(value: HubPreferenceSet) = Unit
            override suspend fun putMutes(value: HubPreferenceSet) = Unit
            override suspend fun seen(session: SessionKey) { sent += "seen:${session.sessionId}" }
            override suspend fun markRead(session: SessionKey) { sent += "read:${session.sessionId}" }
        }
        val repository = HubPreferencesRepository(transport, backgroundScope)
        repository.markSeen(SessionKey("machine", "s1"), "v1")
        assertEquals(listOf("read:s1"), sent)
        assertEquals("v1", repository.preferences.value.seen["machine/s1"])
    }

    /** A hub with Manual mark as read (#7356): what it says, and every seen and switch call the phone makes. */
    private class ReadHub(var settings: ReadSettings? = ReadSettings(), var refusePut: Boolean = false) : HubPreferencesTransport {
        val sent = mutableListOf<String>()
        override suspend fun pins() = HubPreferenceSet()
        override suspend fun mutes() = HubPreferenceSet()
        override suspend fun putPins(value: HubPreferenceSet) = Unit
        override suspend fun putMutes(value: HubPreferenceSet) = Unit
        override suspend fun seen(session: SessionKey) { sent += "seen:${session.sessionId}" }
        override suspend fun markRead(session: SessionKey) { sent += "read:${session.sessionId}" }
        /** What the hub answers an automatic seen: false, `recorded: false` (the switch went on in the meantime). */
        var recordsLooks = true
        var response: CompletableDeferred<Boolean>? = null
        override suspend fun look(session: SessionKey): Boolean { seen(session); return response?.await() ?: recordsLooks }
        override suspend fun readSettings() = settings
        override suspend fun putReadSettings(manual: Boolean): ReadSettings {
            sent += "put:$manual"
            if (refusePut) throw java.io.IOException("read-only device")
            return ReadSettings(manual, canWrite = true).also { settings = it }
        }
    }

    @Test fun offByDefaultALookIsSentAsBefore() = runTest {
        val hub = ReadHub()
        val repository = HubPreferencesRepository(hub, backgroundScope)
        repository.refresh()
        assertEquals(ReadSettingsState(manual = false, canWrite = false, supported = true, known = true), repository.preferences.value.read)
        assertTrue(repository.markLooked(SessionKey("machine", "s1"), "v1"))
        assertEquals(listOf("seen:s1"), hub.sent)
        assertEquals("v1", repository.preferences.value.seen["machine/s1"])
    }

    @Test fun manualModeDropsLooksAndKeepsTheUsersMarkAsRead() = runTest {
        val hub = ReadHub(ReadSettings(manual = true, canWrite = true))
        val repository = HubPreferencesRepository(hub, backgroundScope)
        repository.refresh()
        assertTrue(repository.preferences.value.read.manual)
        // looking is not reading: nothing sent, nothing shown read
        assertFalse(repository.markLooked(SessionKey("machine", "s1"), "v1"))
        assertTrue(hub.sent.isEmpty())
        assertNull(repository.preferences.value.seen["machine/s1"])
        // the user's own, twice: both say manual, and it is read
        repository.markSeen(SessionKey("machine", "s1"), "v1")
        repository.markSeen(SessionKey("machine", "s1"), "v1")
        assertEquals(listOf("read:s1", "read:s1"), hub.sent)
        assertEquals("v1", repository.preferences.value.seen["machine/s1"])
        // a new turn (another version) is not covered by the old mark, and a look still does not clear it
        assertFalse(repository.markLooked(SessionKey("machine", "s1"), "v2"))
        assertEquals("v1", repository.preferences.value.seen["machine/s1"])
    }

    @Test fun aLookFollowsTheSwitchAnotherDeviceFlipped() = runTest {
        val hub = ReadHub(ReadSettings(manual = false, canWrite = true))
        val repository = HubPreferencesRepository(hub, backgroundScope)
        repository.refresh()
        hub.settings = ReadSettings(manual = true, canWrite = true) // turned on on the web; this phone was not told
        assertFalse(repository.markLooked(SessionKey("machine", "s1"), "v1"))
        assertTrue(hub.sent.isEmpty())
        assertTrue(repository.preferences.value.read.manual)
    }

    /** The ma-review finding on #7517: the full chat's scroll receipt is a look, so it must not read a chat in manual mode. */
    @Test fun theChatScrollReceiptIsALookNotAMarkAsRead() = runTest {
        val hub = ReadHub(ReadSettings(manual = true, canWrite = true))
        val repository = HubPreferencesRepository(hub, backgroundScope)
        repository.refresh()
        val receipt = chatScrollSeen(repository, backgroundScope) { null }
        receipt(SessionKey("machine", "s1")) // the newest reply settled on screen
        assertTrue(hub.sent.isEmpty()) // neither a manual mark nor a seen
        assertNull(repository.preferences.value.seen["machine/s1"])
        // switch off: the same receipt reads it as before, as an automatic seen (never manual)
        hub.settings = ReadSettings(manual = false, canWrite = true)
        receipt(SessionKey("machine", "s1"))
        assertEquals(listOf("seen:s1"), hub.sent)
        assertEquals("", repository.preferences.value.seen["machine/s1"])
    }

    @Test fun backToOverviewDoesNotCancelAVisibleReplyReceiptOrHideTheNextReply() = runTest {
        val hub = ReadHub()
        val preferences = HubPreferencesRepository(hub, backgroundScope)
        preferences.refresh()
        var row = Session("machine", "chat", state = "unread", updatedAt = "2026-12-03T09:45:00Z", rev = 7,
            view = AgentView(AgentPhase.Done, ReasonUnseen(), rank = 20))
        val receipt = chatScrollSeen(preferences, backgroundScope) { row }
        fun unread() = buildOverviewSnapshot(emptyList(), listOf(row), emptyList(),
            seenAgentVersions = preferences.preferences.value.seen).unread.size

        hub.settings = ReadSettings(manual = true)
        receipt(row.key)
        assertEquals(1, unread())
        assertTrue(hub.sent.isEmpty())
        hub.settings = ReadSettings(manual = false)
        val accepted = CompletableDeferred<Boolean>()
        hub.response = accepted
        val page = launch { receipt(row.key) }
        runCurrent()
        assertEquals(0, unread())
        page.cancel()
        runCurrent()
        accepted.complete(true)
        runCurrent()
        assertEquals(0, unread())
        assertEquals(listOf("seen:chat"), hub.sent)

        row = row.copy(rev = 8)
        assertEquals(1, unread())
        val refused = CompletableDeferred<Boolean>()
        hub.response = refused
        val next = launch { receipt(row.key) }
        runCurrent()
        assertEquals(0, unread())
        next.cancel()
        refused.completeExceptionally(java.io.IOException("offline"))
        runCurrent()
        assertEquals(1, unread())
        val failure = runCatching { receipt(row.key) }.exceptionOrNull()
        assertTrue(failure is java.io.IOException)
        assertEquals(1, unread())
    }

    @Test fun aLookTheHubDidNotRecordIsNotKeptAsRead() = runTest {
        val hub = ReadHub(ReadSettings(manual = false, canWrite = true))
        val repository = HubPreferencesRepository(hub, backgroundScope)
        repository.refresh()
        hub.recordsLooks = false // another device turned the switch on after the phone read it
        assertFalse(repository.markLooked(SessionKey("machine", "s1"), "v1"))
        assertEquals(listOf("seen:s1"), hub.sent)
        assertNull(repository.preferences.value.seen["machine/s1"])
        assertTrue(repository.preferences.value.read.manual)
    }

    @Test fun theSwitchIsWrittenToTheHubKeptForARelaunchAndPutBackWhenRefused() = runTest {
        val hub = ReadHub(ReadSettings(manual = false, canWrite = true))
        val disk = ListSnapshotStore(temporary.newFolder())
        val repository = HubPreferencesRepository(hub, backgroundScope, disk)
        repository.refresh()
        repository.setManualRead(true)
        assertEquals(listOf("put:true"), hub.sent)
        assertTrue(repository.preferences.value.read.manual)
        // a relaunch, before the hub answers again, starts from it
        assertTrue(disk.restore<HubPreferencesSnapshot>("preferences")!!.read.manual)
        hub.refusePut = true
        assertNotNull(runCatching { repository.setManualRead(false) }.exceptionOrNull())
        assertTrue(repository.preferences.value.read.manual)
    }

    @Test fun aHubFromBeforeTheSwitchIsOffAndUnsupported() = runTest {
        val hub = ReadHub(settings = null)
        val repository = HubPreferencesRepository(hub, backgroundScope)
        repository.refresh()
        assertEquals(ReadSettingsState(manual = false, supported = false, known = true), repository.preferences.value.read)
        assertTrue(repository.markLooked(SessionKey("machine", "s1"), "v1"))
        assertEquals(listOf("seen:s1"), hub.sent)
    }

    @Test fun theHubsAnswerDecodes() {
        assertEquals(ReadSettings(manual = true, canWrite = true),
            persona.core.contracts.JsonCodec.decodeFromString<ReadSettings>("""{"manual":true,"can_write":true}"""))
        assertEquals(ReadSettings(), persona.core.contracts.JsonCodec.decodeFromString<ReadSettings>("{}"))
    }
}
