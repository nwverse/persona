package persona.core.data

import persona.core.contracts.*
import persona.core.contracts.api.*
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.coroutines.test.runTest
import org.junit.Test
import persona.core.inbox.*

/**
 * Recording an Agent hand-off on its item (docs/android/android.md "Hand to AI", design 9) happens after the message is
 * accepted, and never on the caller's clock: the sheet closes and opens the Agent's chat at once, however slow or gone
 * the hub is.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class InboxHandOffRecordTest {
    @Test fun aHangingRecordingDoesNotHoldTheAcceptedHandOff() = runTest {
        checkHangingHandOffRecord(::recordTestRepository)
    }

    @Test fun aFailedRecordingChangesNeitherTheAnswerNorTheQueuedMessage() = runTest {
        checkHandOffRecordFailures(::recordTestRepository)
    }

    @Test fun aRecordingAnswerNeverReopensADoneItem() = runTest {
        checkDoneItemDuringHandOffRecord(::recordTestRepository)
    }

    @Test fun aMainChatHandOffRecordsNoAgent() = runTest {
        checkMainChatSkipsAgentRecord(::recordTestRepository)
    }

    @Test fun deliveredRecordReplaysAfterOwnerDiesAfterHubSuccess() = runTest {
        checkHandOffReplayAfterOwnerLoss(::recordTestRepository)
    }

    private fun recordTestRepository(
        transport: HandOffRecordTransport, directory: java.io.File, owner: CoroutineScope, agents: MessageSender,
    ) = RealInboxRepository(
        object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) },
        InboxReplyJournal(directory, "hub/generation"),
        object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        },
        object : InteractionCenter {
            override val pending = MutableStateFlow<List<Interaction>>(emptyList())
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }, owner, messageSender = agents,
    ) { _, _ -> error("unused") }
}
