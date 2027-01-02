package persona.core.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.ResponseBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionLinkLookup
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.InfoOutcome
import persona.core.hub.decodeSessionDetail
import persona.core.hub.infoOutcome
import persona.core.rustcore.RustCoreProjections

internal class ShadowSessionInfoAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::sessionInfo,
) {
    // Missing optional permissions are not denials. Preserve every explicit false on an unlisted row.
    private val permissions = Json { encodeDefaults = true; explicitNulls = false }

    fun detail(key: SessionKey, lookup: Boolean, copy: ResponseBody?, local: SessionLinkLookup) =
        worker.submit(ProjectionKind.SessionDetail, 1) {
            if (copy == null || !key.supported()) return@submit ProjectionRule.Unsupported
            val raw = copy.use { it.string() }
            val body = try { Json.parseToJsonElement(raw) } catch (_: IllegalArgumentException) {
                return@submit ProjectionRule.Unsupported
            }
            // Preserve the original JSON including duplicate fields. Only the hub reader knows the two null-row outcomes.
            val outcome = decodeSessionDetail(raw, key, lookup)
            if (local.confirmedMissing || outcome.row != local.row) return@submit ProjectionRule.DetailRow
            val input = """{"operation":"detail","input":{"target":${key.target()},"lookup":$lookup,"body":$raw}}"""
            if (input.encodeToByteArray().size > 512 * 1024) return@submit ProjectionRule.Unsupported
            projectRawSnapshot(input, project, strict = true) { reply ->
                val answer = reply.jsonObject
                val found = when (answer.getValue("outcome").strictText()) {
                    "found_archived", "found_unlisted" -> true
                    "deleted", "non_detail" -> false
                    else -> return@projectRawSnapshot ProjectionRule.Failure
                }
                check(answer.size == (if (found) 2 else 1))
                val row = if (found) answer.getValue("row").jsonObject else null
                when {
                    answer["outcome"] != JsonPrimitive(outcome.outcome.wire()) -> ProjectionRule.DetailOutcome
                    row == null -> ProjectionRule.Match
                    else -> compareRow(body.jsonObject, row, checkNotNull(local.row))
                }
            }
        }

    private fun compareRow(body: JsonObject, row: JsonObject, local: Session): ProjectionRule {
        val original = body + ("machine_id" to JsonPrimitive(local.machineId))
        if (row["session_id"] != JsonPrimitive(local.sessionId)) return ProjectionRule.DetailRow
        if (local.unlisted) {
            val caps = row.getValue("capabilities").jsonObject
            check(caps.size == 16 && caps.values.all { it == JsonPrimitive(true) || it == JsonPrimitive(false) })
            if (caps != permissions.encodeToJsonElement(local.capabilities) || row["can_fork"] != JsonPrimitive(local.canFork) ||
                row["unlisted"] != JsonPrimitive(true) || "pending_switch" in row || local.pendingSwitch != null) return ProjectionRule.DetailRights
            val changed = setOf("unlisted", "can_fork", "pending_switch", "capabilities")
            if (row - changed != original - changed) return ProjectionRule.DetailRow
        } else if (row != original) return ProjectionRule.DetailRow
        val decoded = JsonCodec.decodeFromJsonElement<Session>(row).copy(unlisted = local.unlisted)
        return if (decoded == local) ProjectionRule.Match else ProjectionRule.DetailRow
    }

    fun error(key: SessionKey, failure: HubFailure, list: Boolean, continued: Boolean, propagated: Boolean, local: SessionLinkLookup?) {
        val status = failure.status ?: return
        val body = failure.body
        val code = failure.code
        // A failed list request that continued without a 404 bypassed infoOutcome (unsupported filters).
        if (list && continued && status != 404) return
        worker.submit(ProjectionKind.SessionError, 1) {
            if (!key.supported() || status !in 100..599 || (body?.length ?: 0) > 65536) return@submit ProjectionRule.Unsupported
            val outcome = HubFailure(HubError.Server, status = status, body = body).infoOutcome(key)
            val input = buildJsonObject {
                put("operation", "errors")
                put("input", buildJsonObject {
                    put("target", key.target())
                    put("status", status)
                    put("body", body.orEmpty())
                })
            }
            projectSnapshot(input, project, strict = true) { reply ->
                val result = reply.jsonObject
                val tag = result.getValue("outcome").strictText()
                val prefix = result.getValue("allow_prefix")
                val wireCode = result["code"]?.strictText()
                check(result.size == (if (wireCode == null) 2 else 3) && tag in setOf("not_found", "non_detail", "deleted", "error"))
                check(prefix == JsonPrimitive(true) || prefix == JsonPrimitive(false))
                val actual = when (outcome) {
                    InfoOutcome.Deleted, InfoOutcome.Error -> propagated
                    InfoOutcome.NotFound -> if (list) continued else local?.confirmedMissing == true
                    InfoOutcome.NonDetail -> if (status == 405 || status == 501) continued else !continued && local == SessionLinkLookup()
                    else -> false
                }
                if (actual && tag == outcome.wire() && prefix == JsonPrimitive(outcome == InfoOutcome.NotFound) && wireCode == code)
                    ProjectionRule.Match else ProjectionRule.ErrorClassification
            }
        }
    }

    private fun SessionKey.supported() = machineId.length <= 512 && sessionId.length <= 512 &&
        machineId.isNotBlank() && '/' !in machineId && sessionId.isNotBlank()
    private fun SessionKey.target() = buildJsonObject { put("machine_id", machineId); put("session_id", sessionId) }
    private fun InfoOutcome.wire() = when (this) {
        InfoOutcome.FoundUnlisted -> "found_unlisted"
        InfoOutcome.FoundArchived -> "found_archived"
        InfoOutcome.NonDetail -> "non_detail"
        InfoOutcome.Deleted -> "deleted"
        InfoOutcome.NotFound -> "not_found"
        InfoOutcome.Error -> "error"
    }
}
