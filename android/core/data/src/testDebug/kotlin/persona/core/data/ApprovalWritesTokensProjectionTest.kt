package persona.core.data

import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.TokenFormat
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TodoAnswerDeliveryStatus
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoAskOutcome
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.ApprovalPolicy
import persona.core.domain.tasks.TodoAnswerDeliveryTracker
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.rustcore.RustCoreProjections

class ApprovalWritesTokensProjectionTest {
    private val op = "A1234567-1234-4321-ABCD-0123456789AB"
    private val address = TaskAddress(TaskManagerID("assistant"), TaskID("task"))
    private val hello = SocketHello(1L, Hello(hubId = "hub", todoSendState = 1))
    private fun event(state: String) = TodoSendStateEvent("task", op, state, "2026-12-10T09:00:00Z", 1L)
    private fun reply(delivered: String?) = TodoAskAnswered(outcome = TodoAskOutcome.ANSWERED,
        delivered = delivered, todo = JsonPrimitive("private-row"))

    private fun ShadowProjectionWorker.expect(rule: ProjectionRule) {
        awaitIdle()
        assertEquals(rule, last?.rule)
    }

    @Test fun orderedUnifiedMatrixIncludesExplicitUnknownGatesAndRejectsNewKindsBeforeJni() {
        val caller = Thread.currentThread()
        var calls = 0
        ShadowProjectionWorker {}.use { worker ->
            val approvals = ShadowApprovalPolicyAdapter(worker) {
                check(caller !== Thread.currentThread())
                calls++
                RustCoreProjections.approvalPolicy(it)
            }
            for (entry in AnswerEntry.entries) for (locked in listOf(true, false)) {
                for (kind in listOf("question", "plan", "screen", "permission")) {
                    approvals.observe(entry, kind, locked, ApprovalPolicy.actions(entry, kind, locked))
                    worker.expect(ProjectionRule.Match)
                }
            }
            val entry = AnswerEntry.Conversation
            for (kind in listOf("elicitation", "call_screen", "future", "plan ", "")) {
                approvals.observe(entry, kind, false, ApprovalPolicy.actions(entry, kind, false))
                worker.expect(ProjectionRule.Unsupported)
            }
            assertEquals(40, calls)
            val actions = ApprovalPolicy.actions(entry, "plan", false)
            approvals.observe(entry, "plan", false, actions.reversed())
            worker.expect(ProjectionRule.ApprovalActions)
            approvals.observe(entry, "plan", false, actions.map { it.copy(requirements = emptyList()) })
            worker.expect(ProjectionRule.ApprovalActions)
            assertEquals(2, worker.last?.mismatches)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun decimalLabelsAreSampledBeforeEnqueueAndAChangedAnswerIsNotSuppressed() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val tokens = ShadowTokenCountAdapter(worker)
            val cases = listOf(Long.MIN_VALUE, Long.MAX_VALUE, -999_500, -1_005, 0, 999, 1_000, 1_005, 9_995,
                99_950, 999_499, 999_500, 999_500_000, 999_500_000_000, 999_500_000_000_000, 1_005_000_000_000_000)
            for (n in cases) {
                val local = TokenFormat.count(n)
                repeat(50) { tokens.sample(n, local) }
                worker.expect(ProjectionRule.Match)
            }
            assertEquals(cases.size, reports.size)
            assertEquals(0, worker.last?.dropped)
            tokens.sample(1_005, "1K")
            worker.expect(ProjectionRule.TokenLabel)
            repeat(32) { tokens.sample(it + 10L, TokenFormat.count(it + 10L)); worker.awaitIdle() }
            tokens.sample(1_005, "1K")
            worker.expect(ProjectionRule.TokenLabel)
            assertEquals(2, worker.last?.mismatches)
        }
    }

    @Test fun receiptsUseTheActualAnswerAndTheTrackerNotTheEmbeddedRowOrDraft() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val tracker = TodoAnswerDeliveryTracker()
        val caller = Thread.currentThread()
        val requests = mutableListOf<String>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val writes = ShadowTodoWritesAdapter(worker) {
                check(caller !== Thread.currentThread())
                requests.add(it)
                RustCoreProjections.todoWrites(it)
            }
            for (raw in listOf(null, "", "yes", "pending", "none")) {
                writes.reply(op, reply(raw), TaskAnswerDelivery.fromWire(raw))
                worker.expect(ProjectionRule.Match)
            }
            val pending = tracker.trackPending("task", "round", op, "private-answer", "ref")
            writes.settlement(address, op, "ref", pending)
            worker.expect(ProjectionRule.Match)
            assertTrue(requests.last().contains("\"events\":[]"))
            assertEquals(op.lowercase(), pending.operationId)
            val refusal = tracker.recordRefused("task", "round", op, "private-answer", "private-reason")
            for (http in listOf(409, 423)) {
                val error = HubFailure(HubError.Server, "private-error", status = http, code = "input_draft",
                    recorded = true, delivered = "none", body = "private-body", dialog = "private-dialog")
                writes.refusal(op, error, refusal)
                worker.expect(ProjectionRule.Match)
            }
            writes.reply(op, reply("pending"), TaskAnswerDelivery.Delivered)
            worker.expect(ProjectionRule.TodoState)
            writes.refusal(op, HubFailure(HubError.Server, status = 423, recorded = true, delivered = "none"),
                refusal.copy(status = TodoAnswerDeliveryStatus.Delivered))
            worker.expect(ProjectionRule.TodoState)
            // A second write can replace the same round before the Debug snapshot is read.
            writes.settlement(address, op, "ref", pending.copy(operationId = "other"))
            worker.expect(ProjectionRule.Unsupported)
            writes.settlement(address, op, "ref", null)
            worker.expect(ProjectionRule.Unsupported)
            assertEquals(2, worker.last?.mismatches)
            assertFalse(requests.any { "private-" in it })
            assertFalse(reports.any { "private-" in it.toString() || op.lowercase() in it.toString().lowercase() })
        }
    }

    @Test fun unclaimedOpaqueOrSettledInputsAreNotCreditedAsReplays() {
        ShadowProjectionWorker {}.use { worker ->
            val writes = ShadowTodoWritesAdapter(worker) { error("must not call native") }
            for (bad in listOf("", "a-b-c-d-e", "  $op", op.replace('1', 'g'), op.dropLast(1), op.lowercase() + "\n")) {
                writes.reply(bad, reply("pending"), TaskAnswerDelivery.Pending)
                worker.expect(ProjectionRule.Unsupported)
            }
            for (raw in listOf("future", "unknown", " pending ", "\uD800")) {
                writes.reply(op, reply(raw), TaskAnswerDelivery.fromWire(raw))
                worker.expect(ProjectionRule.Unsupported)
            }
            for (outcome in listOf(TodoAskOutcome.LATER, TodoAskOutcome.UNDONE, TodoAskOutcome.DECLINED, "future", "")) {
                writes.reply(op, reply(null).copy(outcome = outcome), TaskAnswerDelivery.Delivered)
                worker.expect(ProjectionRule.Unsupported)
            }
            val tracker = TodoAnswerDeliveryTracker()
            val pending = tracker.trackPending("task", "round", op, deliveryRef = "ref")
            for (ref in listOf(null, "", " ", "\uD800", "x".repeat(513))) {
                writes.settlement(address, op, ref, pending.copy(deliveryRef = ref))
                worker.expect(ProjectionRule.Unsupported)
            }
            for (http in listOf(null, 0, 200, 600)) {
                writes.refusal(op, HubFailure(HubError.Server, status = http, delivered = "none", recorded = true), pending)
                worker.expect(ProjectionRule.Unsupported)
            }
            for (state in listOf("delivered", "failed")) {
                // An early or later client frame cannot prove which manager notification was sent.
                val early = TodoAnswerDeliveryTracker()
                assertNull(early.onEvent(event(state), hello))
                val local = early.trackPending("task", "round", op, deliveryRef = "ref")
                assertNotEquals(TodoAnswerDeliveryStatus.Pending, local.status)
                writes.settlement(address, op, "ref", local)
                worker.expect(ProjectionRule.Unsupported)
                writes.settlement(null, op, null, local)
                worker.expect(ProjectionRule.Unsupported)
            }
            assertEquals(0, worker.last?.compared)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun trustedSocketSettlesOnceWithoutInferringManagerFacts() = runTest {
        val connection = object : HubConnection {
            override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
            override val currentHello = MutableStateFlow<SocketHello?>(hello)
            override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 4)
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val previous = ProjectionAdapters.enabled
        try {
            ProjectionAdapters.enabled = true
            val repo = TodoSendStateRepository(connection, backgroundScope)
            val worker = ProjectionAdapters.worker
            worker.awaitIdle()
            val before = worker.last?.skipped ?: 0
            repo.trackPending("task", "round", op, deliveryRef = "ref")
            connection.events.emit(event("failed").copy(socketGeneration = 2))
            connection.events.emit(event("unknown"))
            connection.events.emit(event("delivered"))
            connection.events.emit(event("failed"))
            testScheduler.runCurrent()
            assertEquals(TodoAnswerDeliveryStatus.Delivered, repo.deliveryFor("task", "round")?.status)
            worker.expect(ProjectionRule.Unsupported)
            assertEquals(ProjectionKind.TodoSettlement, worker.last?.domain)
            assertEquals(before + 1, worker.last?.skipped)
        } finally {
            ProjectionAdapters.enabled = previous
        }
    }

    @Test fun malformedAndUnavailableResultsStaySeparateFromDrift() {
        ShadowProjectionWorker {}.use { worker ->
            ShadowTokenCountAdapter(worker) { "" }.observe(8, "8")
            worker.expect(ProjectionRule.Rejected)
            ShadowApprovalPolicyAdapter(worker) { "{\"actions\":[],\"actions\":[]}" }
                .observe(AnswerEntry.Notification, "plan", true, emptyList())
            worker.expect(ProjectionRule.Failure)
            ShadowTodoWritesAdapter(worker) { error("private-error") }.reply(op, reply(null), TaskAnswerDelivery.Delivered)
            worker.expect(ProjectionRule.Failure)
            assertFalse(worker.last.toString().contains("private-error"))
            assertEquals(0, worker.last?.mismatches)
            assertEquals(3, worker.last?.failures)
        }
    }
}
