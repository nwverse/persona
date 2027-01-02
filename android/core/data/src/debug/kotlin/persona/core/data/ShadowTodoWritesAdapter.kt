package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.api.TodoAnswerDeliveryStatus
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoAskOutcome
import persona.core.rustcore.RustCoreProjections

/** Compare the answer route only. Never retain the embedded to-do, chosen answer or exception on the queue. */
internal class ShadowTodoWritesAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::todoWrites,
) {
    private val operation = Regex("[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}")

    fun reply(op: String, reply: TodoAskAnswered, local: TaskAnswerDelivery) {
        val outcome = reply.outcome
        val delivered = reply.delivered
        worker.submit(ProjectionKind.TodoOutcome, 1) {
            if (!operation.matches(op) || outcome != TodoAskOutcome.ANSWERED ||
                delivered !in listOf(null, "", "yes", "pending", "none")) return@submit ProjectionRule.Unsupported
            val status = when (local) {
                TaskAnswerDelivery.Pending -> TodoAnswerDeliveryStatus.Pending
                TaskAnswerDelivery.Delivered -> TodoAnswerDeliveryStatus.Delivered
                TaskAnswerDelivery.RecordedForSupervisor -> TodoAnswerDeliveryStatus.RecordedForSupervisor
                TaskAnswerDelivery.RecordedRefused -> TodoAnswerDeliveryStatus.RecordedRefused
            }
            // The ask route returns 200. The projection treats all successful statuses identically.
            compare("outcome", write(op, 200, delivered), op.lowercase(), status)
        }
    }

    fun refusal(op: String, error: HubCodedFailure?, local: TodoAnswerDeliveryRecord) {
        val http = error?.status
        val code = error?.code
        val delivered = error?.delivered
        val recorded = error?.recorded
        val id = local.operationId
        val status = local.status
        worker.submit(ProjectionKind.TodoOutcome, 1) {
            // The accept route has no operation ID. A 2xx handoff is not a recorded refusal.
            if (!operation.matches(op) || http == null || (http != 409 && http != 423) || recorded != true ||
                delivered != "none" || code !in listOf(null, "", "dialog_open", "input_draft", "conflict")) {
                return@submit ProjectionRule.Unsupported
            }
            compare("outcome", write(op, http, delivered, code, recorded), id, status)
        }
    }

    fun settlement(address: TaskAddress?, op: String, ref: String?, local: TodoAnswerDeliveryRecord?) {
        val id = local?.operationId
        val status = local?.status
        val todo = local?.todoId
        val stored = local?.deliveryRef
        worker.submit(ProjectionKind.TodoSettlement, 1) {
            // Only the hub sees manager events. A final todo_send_state (even one that raced the
            // reply) loses the manager, ref and handed bit. Never invent a notification from its result.
            if (address == null || status != TodoAnswerDeliveryStatus.Pending || !operation.matches(op) ||
                id == null || id != op.lowercase() || todo == null || address.id.raw != todo ||
                ref == null || ref.length > 512 || ref.isBlank() || stored != ref ||
                todo.length > 512 || todo.isBlank() || address.manager.raw.length > 512 || address.manager.raw.isBlank()) {
                return@submit ProjectionRule.Unsupported
            }
            val input = buildJsonObject {
                put("write", write(op, 200, "pending"))
                put("todo_id", address.id.raw)
                put("manager", address.manager.raw)
                put("delivery_ref", ref)
                put("events", JsonArray(emptyList()))
            }
            compare("settle", input, id, status)
        }
    }

    private fun write(op: String, status: Int, delivered: String?, code: String? = null, recorded: Boolean? = null) =
        buildJsonObject {
            put("op_id", op)
            put("route", "answer")
            put("status", status)
            delivered?.let { put("delivered", it) }
            code?.let { put("code", it) }
            recorded?.let { put("recorded", it) }
        }

    private fun compare(operation: String, input: JsonObject, id: String, status: TodoAnswerDeliveryStatus): ProjectionRule {
        val request = buildJsonObject { put("operation", operation); put("input", input) }
        val expected = buildJsonObject {
            put("op_id", id)
            // None on success means handed to the supervisor. None on refusal means not delivered.
            when (status) {
                TodoAnswerDeliveryStatus.Pending -> { put("state", "unknown"); put("receipt", "unknown") }
                TodoAnswerDeliveryStatus.RecordedRefused -> { put("state", "failed"); put("receipt", "failed") }
                TodoAnswerDeliveryStatus.Delivered, TodoAnswerDeliveryStatus.RecordedForSupervisor -> {
                    put("state", "delivered"); put("receipt", "done")
                }
            }
            put("retention", "keep")
        }
        return projectSnapshot(request, project, strict = true) {
            if (it == expected) ProjectionRule.Match else ProjectionRule.TodoState
        }
    }
}
