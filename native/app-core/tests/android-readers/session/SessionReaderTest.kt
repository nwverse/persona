// Added only to the hub test source set for the opt-in reader differential.
package persona.core.hub

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Test
import persona.core.contracts.SessionKey

class SessionReaderTest {
    private val dir = File(System.getProperty("persona.contract.trace"))
    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content
    private fun InfoOutcome.wire() = name.replace(Regex("([a-z])([A-Z])"), "$1_$2").lowercase()

    @Test fun readSessionTrace() {
        val input = Json.parseToJsonElement(dir.resolve("requests.json").readText()).jsonObject
        for (op in listOf("detail", "errors")) {
            val results = input.getValue(op).jsonArray.map { entry ->
                val request = entry.jsonObject
                val target = request.getValue("target").jsonObject
                val key = SessionKey(target.text("machine_id"), target.text("session_id"))
                if (op == "errors") {
                    val failure = HubFailure(HubError.Server, status = request.text("status").toInt(), body = request.text("body"))
                    JsonPrimitive(failure.infoOutcome(key).wire())
                } else {
                    val detail = decodeSessionDetail(request.getValue("body").toString(), key, request.getValue("lookup").jsonPrimitive.boolean)
                    buildJsonObject {
                        put("outcome", detail.outcome.wire())
                        detail.row?.let { row ->
                            put("machine_id", row.machineId)
                            put("session_id", row.sessionId)
                            put("archived", row.isArchivedAgent)
                            put("unlisted", row.unlisted)
                            if (row.unlisted) {
                                put("can_fork", row.canFork)
                                put("has_pending_switch", row.pendingSwitch != null)
                                val caps = requireNotNull(row.capabilities)
                                putJsonObject("capabilities") {
                                    put("read", caps.read)
                                    put("send", caps.send)
                                    put("interrupt", caps.interrupt)
                                    put("approve", caps.approve)
                                    put("terminal", caps.terminal)
                                    put("attach", caps.attach)
                                    put("modes", caps.modes)
                                    put("model", caps.model)
                                    put("close", caps.close)
                                    put("rename", caps.rename)
                                    put("queue_edit", caps.queueEdit)
                                    put("queue_send_now", caps.queueSendNow)
                                    put("rewind", caps.rewind)
                                    put("rewind_code", caps.rewindCode)
                                    put("edit_in_place", caps.editInPlace)
                                    put("answer_questions", caps.answerQuestions)
                                }
                            }
                        }
                    }
                }
            }
            dir.resolve("$op.json").writeText(JsonArray(results).toString())
        }
    }
}
