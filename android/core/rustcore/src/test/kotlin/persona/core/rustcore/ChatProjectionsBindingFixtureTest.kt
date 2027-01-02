package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.agentView
import persona.core.contracts.generated.ReasonAsks
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.needsYouCards
import persona.core.domain.tasks.PassedUpFrom
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.otherConversations
import persona.core.domain.tasks.passedUpFrom
import persona.core.domain.tasks.trayNeedsYou
import persona.core.domain.tasks.trayRequests

/** Load the host library, not a replacement bridge. Each call receives one request, without fixture answers. */
class ChatProjectionsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/chat_projections_manifest.json")
    private val exports = read("spec/fixtures/chat-export/cases.json")

    private fun JsonObject.text(field: String) = getValue(field).jsonPrimitive.content
    private fun JsonObject?.strings(key: String) = this?.get(key)?.jsonArray.orEmpty().map { it.jsonPrimitive.content }

    private fun cases(kind: String, count: Int): List<JsonObject> {
        assertEquals(setOf("bot_sessions", "passed_up_cards", "chat_export"), manifest.keys)
        val doc = when (kind) {
            "bot_sessions" -> read("spec/fixtures/bot-sessions/cases.json")
            "passed_up_cards" -> read("spec/fixtures/passed-up-cards/cases.json")
            "chat_export" -> exports
            else -> error("Unknown projection: $kind")
        }
        if (kind != "chat_export") assertEquals(JsonPrimitive(1), doc["version"])
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.text("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(names, manifest.strings(kind))
        assertNotEquals(names.reversed(), manifest.strings(kind))
        return rows
    }

    private fun exportRequest(row: JsonObject) = buildJsonObject {
        put("meta", exports.getValue("meta"))
        put("words", exports.getValue("words"))
        put("time", "utc")
        for (field in listOf("items", "work", "partial")) put(field, row.getValue(field))
    }

    @Test fun decoratedNodeRowsAlsoReadBackThroughTheKotlinWireCodec() {
        for (row in cases("bot_sessions", 30)) {
            val name = row.text("name")
            val input = row.getValue("input").jsonObject
            val result = Json.parseToJsonElement(NativeBridge.projectBotSessions(input.toString())).jsonObject
            assertEquals(name, row.getValue("expected"), result)
            val wire = input.getValue("row").jsonObject.toMutableMap()
            for ((key, value) in result) {
                if (value == JsonNull || value == JsonPrimitive(false) || value == JsonPrimitive("")) wire.remove(key)
                else wire[key] = value
            }
            if (input.text("seen_at").isNotEmpty()) wire["seen_at"] = input.getValue("seen_at")
            val decoded = JsonCodec.decodeFromJsonElement<Session>(JsonObject(wire))
            assertEquals(name, result.text("state"), decoded.agentState.wire)
            assertEquals(name, result.text("asks"), decoded.asks.orEmpty())
            assertEquals(name, result.getValue("awaits_reply").jsonPrimitive.boolean, decoded.awaitsReply)
            assertEquals(name, decoded.awaitsReply, decoded.agentView.reason is ReasonAsks)
            assertEquals(name, result.getValue("bot"), decoded.bot?.let { bot -> buildJsonObject {
                put("id", bot.id)
                put("name", bot.name)
                put("home", bot.home)
            } } ?: JsonNull)
        }
    }

    // The same Android path as PassedUpCardsFixtureTest, including real entry grouping and suppression.
    private fun androidLists(input: JsonObject): JsonObject {
        val main = input.text("main")
        val manager = input.text("manager")
        val sessions = input.getValue("sessions").jsonArray.map { JsonCodec.decodeFromJsonElement<Session>(it) }
        val cards = input.getValue("interactions").jsonArray.map { JsonCodec.decodeFromJsonElement<Interaction>(it) }
        val mutes = input["mutes"]?.jsonObject.let { AgentPreferences(it.strings("spaces"), it.strings("sessions"), it.strings("allowed").toSet()) }
        val byKey = sessions.associateBy { it.key }
        assertTrue(needsYouCards(cards, byKey).none { byKey[it.homeKey]?.assistant == true })
        fun own(conversation: String): JsonArray {
            val isMain = conversation == main
            val from = if (isMain) passedUpFrom(otherConversations(sessions, main, manager, manager), sessions, SessionKey("hub", main), mutes)
                else PassedUpFrom()
            val requests = trayRequests(SessionKey("hub", conversation), cards, sessions, emptySet(), manager, manager,
                includeSessionlessOwnerCards = isMain, passedUpFrom = from)
            val entries = assistantEntries(conversation, main, emptyList(), sessions, requests, emptyList(), emptyList(), now = 0L)
            val tray = trayNeedsYou(conversation, entries, requests, emptyList(), groupByOrigin = isMain,
                includeSessionlessOwnerCards = isMain, passedUpFrom = from)
            assertEquals(tray.own.size, tray.count)
            return JsonArray(tray.own.map { JsonPrimitive(it.id) })
        }
        return buildJsonObject {
            put("main", own(main))
            put("lead", own(input.text("lead")))
        }
    }

    @Test fun allPassedUpCardsInOrderAgainstBothKotlinTrays() {
        for (case in cases("passed_up_cards", 13)) {
            val input = case.getValue("input").jsonObject
            val actual = Json.parseToJsonElement(NativeBridge.projectPassedUpCards(input.toString()))
            assertEquals(case.text("name"), case["expected"], actual)
            assertEquals(case.text("name"), androidLists(input), actual)
        }
    }

    @Test fun everyEscalationFieldAndMuteCombinationAgainstKotlin() {
        val input = cases("passed_up_cards", 13).first().getValue("input").jsonObject
        val rows = input.getValue("sessions").jsonArray
        val original = input.getValue("interactions").jsonArray.first().jsonObject
        var count = 0
        for (field in listOf("reason", "what", "why_now", "recommend", "cost", "deadline")) {
            for (bits in 0 until 256) {
                fun flag(i: Int) = bits and (1 shl i) != 0
                val card = JsonObject(original + buildJsonObject {
                    put("delegating", flag(0))
                    put("kind", if (flag(1)) "permission" else "question")
                    put("delegate", buildJsonObject { put(field, if (flag(2)) "2026-11-10T10:00:00Z" else " \n") })
                })
                val asker = JsonObject(rows[1].jsonObject + buildJsonObject {
                    put("space_name", "room")
                    put("session_hidden", flag(3))
                    put("hidden_by_directory", flag(4))
                })
                fun paths(bit: Int, path: String) = JsonArray(if (flag(bit)) listOf(JsonPrimitive(path)) else emptyList())
                val request = JsonObject(input + buildJsonObject {
                    put("sessions", JsonArray(listOf(rows[0], asker)))
                    put("interactions", JsonArray(listOf(card)))
                    put("mutes", buildJsonObject {
                        put("sessions", paths(5, "hub/garden"))
                        put("spaces", paths(6, "hub/room"))
                        put("allowed", paths(7, "hub/garden"))
                    })
                })
                val actual = Json.parseToJsonElement(NativeBridge.projectPassedUpCards(request.toString()))
                assertEquals("$field/$bits", androidLists(request), actual)
                count++
            }
        }
        assertEquals(1536, count)
        println("JNI and Kotlin: $count passed-up card comparisons")
    }

    @Test fun allFiveMarkdownDocumentsIncludeTheFinalNewline() {
        for (row in cases("chat_export", 5)) {
            val raw = NativeBridge.projectChatExport(exportRequest(row).toString())
            val result = Json.parseToJsonElement(raw)
            assertEquals(row.text("name"), row["markdown"], result)
            assertNotEquals(row.text("name"), JsonPrimitive(row.text("markdown").trimEnd()), result)
        }
    }

    @Test fun badInputsReturnRealEmptyStringsUnderCheckJniAndDoNotPoisonTheNextCall() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val valid = mapOf<String, JsonElement>(
            "projectBotSessions" to cases("bot_sessions", 30).first().getValue("input"),
            "projectPassedUpCards" to cases("passed_up_cards", 13).first().getValue("input"),
            "projectChatExport" to exportRequest(cases("chat_export", 5).first()),
        )
        for ((method, request) in valid) {
            val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
            val raw = request.toString()
            for (bad in listOf(null, "", "[", "{}", "[]", "null", "$raw{}", "\uD800", "{\"expected\":$raw}")) {
                assertEquals(method, "", bridge.invoke(null, bad))
            }
            assertTrue((bridge.invoke(null, raw) as String).isNotEmpty())
        }
    }
}
