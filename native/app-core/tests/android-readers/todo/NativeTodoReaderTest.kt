// Loaded only for the opt-in differential. Use the real tracker, including
// normalized operation IDs, socket generation checks and early settlement.
package persona.core.domain.tasks

import java.io.File
import java.time.Clock
import java.time.Instant
import java.time.ZoneOffset
import kotlinx.serialization.json.*
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.SocketHello
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TodoAnswerDeliveryStatus

class NativeTodoReaderTest {
    private val dir = File(System.getProperty("persona.contract.trace"))
    private val at = "2026-12-10T09:00:00Z"
    private val clock = Clock.fixed(Instant.parse(at), ZoneOffset.UTC)
    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content

    @Test fun readWireAndSettlement() {
        val requests = Json.parseToJsonElement(dir.resolve("requests.json").readText()).jsonObject
        val replies = requests.getValue("outcome").jsonArray.map { row ->
            val delivered = row.jsonObject["delivered"]?.jsonPrimitive?.contentOrNull
            JsonPrimitive(TaskAnswerDelivery.fromWire(delivered).name)
        }
        dir.resolve("android-replies.json").writeText(JsonArray(replies).toString())
        // Only the authenticated hub sees manager notifications. Feed its observed
        // events into Android, not a second interpretation of `handed` here.
        val events = Json.parseToJsonElement(dir.resolve("settle.json").readText()).jsonArray
        val results = requests.getValue("settle").jsonArray.mapIndexed { i, row ->
            val input = row.jsonObject
            val write = input.getValue("write").jsonObject
            if (write.text("status").toInt() !in 200..299 ||
                TaskAnswerDelivery.fromWire(write.text("delivered")) != TaskAnswerDelivery.Pending) return@mapIndexed JsonNull
            val op = write.text("op_id")
            val todo = input.text("todo_id")
            val event = events[i].jsonObject
            val trusted = SocketHello(7L, Hello(hubId = "h", todoSendState = 1))
            val tracker = TodoAnswerDeliveryTracker(clock)
            fun emit(state: String, generation: Long = 7L) = tracker.onEvent(
                TodoSendStateEvent(todo, event.text("op_id"), state, at, socketGeneration = generation), trusted)
            check(emit("failed", 6) == null)
            val early = i % 2 == 0
            if (early) check(emit(event.text("state")) == null)
            tracker.trackPending(todo, "round", op, deliveryRef = input.text("delivery_ref"))
            check(emit("processing") == null && emit("unknown") == null)
            if (!early) emit(event.text("state"))
            if (event.containsKey("settled_at")) {
                check(emit("delivered") == null && emit("failed") == null)
            }
            val record = checkNotNull(tracker.deliveryFor(todo, "round"))
            val state = when (record.status) {
                TodoAnswerDeliveryStatus.Delivered -> "delivered"
                TodoAnswerDeliveryStatus.RecordedRefused -> "failed"
                TodoAnswerDeliveryStatus.Pending -> "unknown"
                TodoAnswerDeliveryStatus.RecordedForSupervisor -> error("unexpected HTTP handoff")
            }
            buildJsonObject {
                put("op_id", record.operationId)
                put("state", state)
            }
        }
        dir.resolve("android-events.json").writeText(JsonArray(results).toString())
    }
}
