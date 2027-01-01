package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Injected
import persona.core.contracts.JsonCodec
import persona.core.domain.FixtureReader
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptState
import persona.core.domain.StarPromptStep
import persona.core.domain.parseInjected
import persona.core.domain.showsStarCard
import persona.core.domain.showsStarPill
import persona.core.domain.starPromptAfter

/** Run the original contracts and compare the production Kotlin readers with the real host JNI projections. */
class InjectedStarPromptBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/injected_star_prompt_manifest.json")

    private fun names(domain: String, rows: List<JsonObject>, count: Int) {
        val names = manifest.getValue(domain).jsonArray.map { it.jsonPrimitive.content }
        assertEquals(2, manifest.size)
        assertEquals(count, names.size)
        assertTrue(names.none { it.isEmpty() })
        assertEquals(count, names.distinct().size)
        assertEquals(names, rows.map { it.getValue("name").jsonPrimitive.content })
    }

    private fun nativeMessage(text: String): JsonElement {
        val input = buildJsonObject { put("text", text) }
        val result = NativeBridge.projectInjected(input.toString())
        assertTrue("an ordinary message must return JSON null", result.isNotEmpty())
        return Json.parseToJsonElement(result)
    }

    private fun kotlinMessage(text: String): JsonElement = parseInjected(text)?.let {
        JsonCodec.encodeToJsonElement(Injected.serializer(), it)
    } ?: JsonNull

    @Test fun injectedUsesCurrentSplitWhileAndroidStillReadsTheFrozenCopy() {
        val base = FixtureReader.read("injected").map { it.value }
        val split = read("spec/fixtures/injected/split/lost_tasks.json")
        assertEquals(JsonPrimitive(1), split.getValue("version"))
        val replacements = split.getValue("cases").jsonArray.map { it.jsonObject }
        val replaced = split.getValue("replaces").jsonArray
        assertEquals(listOf(JsonPrimitive("system_lost_tasks")), replaced)
        assertEquals(replaced, replacements.map { it.getValue("name") })
        assertEquals(18, base.size)
        val frozen = base[11]
        assertEquals(replaced.single(), frozen.getValue("name"))
        assertEquals(frozen.getValue("input"), replacements.single().getValue("input"))
        val rows = base.filterNot { it.getValue("name") in replaced } + replacements
        names("injected", rows, 18)
        for (row in rows) {
            val name = row.getValue("name").jsonPrimitive.content
            val text = row.getValue("input").jsonObject.getValue("text").jsonPrimitive.content
            val actual = nativeMessage(text)
            assertEquals(name, row.getValue("expected"), actual)
            val kotlin = kotlinMessage(text)
            if (name == "system_lost_tasks") {
                assertEquals(frozen.getValue("expected"), kotlin)
                assertNotEquals(kotlin, actual)
                assertEquals(kotlin.jsonObject - "line", actual.jsonObject - "line")
            } else {
                assertEquals(name, kotlin, actual)
            }
        }
        println("JNI injected: 18/18 complete current results; Kotlin: 17 identical, 1 frozen line")
    }

    @Test fun kotlinAndJniCompareNestedTitlesContextsAndRejection() {
        val leads = listOf(
            "", " \t\n", "<persona-context>snapshot</persona-context>\n",
            "<persona-context kind=\"context\"><persona-context>nested</persona-context></persona-context>\n",
            """<persona-context kind="message-source">{"author":"user"}</persona-context>""",
            """<persona-context kind="message-source">invalid</persona-context>""",
            "<persona-context>unclosed\n", "a quote: ",
        )
        var common = 0
        for (lead in leads) {
            for (title in listOf("x", "a（「b」）", "《a》", "🦀")) {
                for (state in listOf("做完了", "在等用户", "被模型服务出错打断了", "没开起来", "stopped in the agent")) {
                    for (machine in listOf("", "（example）", "（a（b））", "（）")) {
                        for (marker in listOf("", "这是 Persona 的任务通知", "note\n这是 Persona 的任务通知")) {
                            val text = "$lead🔔 任务「$title」$state$machine\n$marker"
                            assertEquals(text, kotlinMessage(text), nativeMessage(text))
                            common++
                        }
                    }
                }
                for (reason in listOf("你之前安排的跟进", "定时任务", "定时任务，每 5 分钟", "定时任务，每 ")) {
                    for (body in listOf("", "\nnotes\n\nprompt", "\n\na\n\nb\n\n（知识库 hint")) {
                        val text = "$lead⏰ $title（$reason）$body"
                        assertEquals(text, kotlinMessage(text), nativeMessage(text))
                        common++
                    }
                }
                val wake = "$lead⏰（Persona 叫醒你，第 12 次）你上一轮停下时说在等「$title」。"
                assertEquals(wake, kotlinMessage(wake), nativeMessage(wake))
                common++
            }
        }
        assertEquals(2336, common)
        for (n in 0..6) {
            val text = "⚠️ 运行你的 node 刚重启过\n" + "- sample\n".repeat(n) + " - ignored"
            val tail = (if (n > 0) "$n 个" else "") + "后台任务停了"
            val kotlin = kotlinMessage(text).jsonObject
            val rust = nativeMessage(text).jsonObject
            assertEquals(kotlin - "line", rust - "line")
            assertEquals("node 重启过，$tail", kotlin.getValue("line").jsonPrimitive.content)
            assertEquals("助手所在电脑上的 Persona 重启过，$tail", rust.getValue("line").jsonPrimitive.content)
        }
        println("JNI/Kotlin injected: $common identical; 7 pinned restart wording differences (0..6 tasks)")
    }

    @Test fun ambiguousSourcesStayVisibleEvenWhenAnOlderReaderAcceptsThem() {
        val notice = "🔔 任务「x」做完了\n这是 Persona 的任务通知"
        val done = kotlinMessage(notice)
        assertNotEquals(JsonNull, done)
        val valid = """<persona-context kind="message-source">{"kind":"reaction","reaction_id":"r1","relay_id":"r1"}</persona-context>"""
        assertEquals(done, nativeMessage("$valid\n$notice"))
        assertEquals(done, kotlinMessage("$valid\n$notice"))
        val samples = listOf(
            """<persona-context kind="context" title="a/>" url="">quote</persona-context>""" to JsonNull,
            """<persona-context title="a > b" kind="message-source">{"author":"user"}</persona-context>""" to done,
            """<persona-context kind="message-source">{"kind":"reaction","reaction_id":"r1","relay_id":"r2"}</persona-context>""" to JsonNull,
            """<persona-context kind="message-source">{"kind":"notice","author":"user","Author":"other"}</persona-context>""" to JsonNull,
            """<persona-context kind="message-source">{"kind":"notice","author":"other","Author":"user"}</persona-context>""" to done,
            """<persona-context kind="message-source">{"Kind":"notice"}</persona-context>""" to JsonNull,
            """<persona-context kind="message-source">{"kind":"notice","author":123}</persona-context>""" to JsonNull,
            """<persona-context kind="message-source">{"kind":"notice","author":null}</persona-context>""" to JsonNull,
            """<persona-context kind="message-source">{"kind":"   "}</persona-context>""" to JsonNull,
            """<persona-context kind="message-source">{"kind":"notice","title":3}</persona-context>""" to done,
        )
        for ((lead, expected) in samples) {
            val text = "$lead\n$notice"
            assertEquals(lead, expected, kotlinMessage(text))
            assertEquals(lead, JsonNull, nativeMessage(text))
        }
    }

    private fun StarPromptState.json() = buildJsonObject {
        put("launches", launches)
        put("threshold", threshold)
        put("snoozedUntil", JsonPrimitive(snoozedUntil))
        put("done", done)
        put("pillHidden", pillHidden)
        put("welcomed", welcomed)
    }

    private fun request(state: StarPromptState, event: StarPromptEvent?, now: Long) = buildJsonObject {
        put("state", state.json())
        put("event", JsonPrimitive(event?.key))
        put("now", now)
    }

    private fun kotlinStep(before: StarPromptState, event: StarPromptEvent?, now: Long): JsonObject {
        val step = event?.let { starPromptAfter(before, it, now) } ?: StarPromptStep(before)
        return buildJsonObject {
            put("state", step.state.json())
            put("pill", showsStarPill(step.state))
            put("card", showsStarCard(step.state, now))
            put("toast", step.toast)
        }
    }

    @Test fun allStarPromptFixturesThroughKotlinAndJni() {
        val rows = FixtureReader.read("star-prompt").map { it.value }
        names("star-prompt", rows, 13)
        for (row in rows) {
            val name = row.getValue("name").jsonPrimitive.content
            val input = JsonObject(row.filterKeys { it in setOf("state", "now", "event") })
            val actual = Json.parseToJsonElement(NativeBridge.projectStarPrompt(input.toString()))
            assertEquals(name, row.getValue("expected"), actual)
            val s = input.getValue("state").jsonObject
            val state = StarPromptState(
                launches = s.getValue("launches").jsonPrimitive.int,
                threshold = s.getValue("threshold").jsonPrimitive.int,
                snoozedUntil = s.getValue("snoozedUntil").jsonPrimitive.longOrNull,
                done = s.getValue("done").jsonPrimitive.boolean,
                pillHidden = s.getValue("pillHidden").jsonPrimitive.boolean,
                welcomed = s.getValue("welcomed").jsonPrimitive.boolean,
            )
            val event = input.getValue("event").jsonPrimitive.contentOrNull?.let { key ->
                StarPromptEvent.entries.single { it.key == key }
            }
            assertEquals(name, kotlinStep(state, event, input.getValue("now").jsonPrimitive.long), actual)
        }
        println("JNI/Kotlin star-prompt: 13/13 complete results")
    }

    @Test fun promptMatrixChecksTheActualDeviceReducerAndItsArithmeticLimits() {
        val now = 1_798_761_600_000L
        val max = Int.MAX_VALUE
        var common = 0
        var overflow = 0
        for (launches in listOf(0, 1, 19, 20, 39, 40, 45, 80, max / 2, max - 1, max)) {
            for (threshold in listOf(0, 1, 20, 40, max / 2, max / 2 + 1, max)) {
                for (until in listOf(null, 0L, now - 1, now, now + 1)) {
                    for (flags in 0..7) {
                        val before = StarPromptState(launches, threshold, until, flags and 1 != 0, flags and 2 != 0, flags and 4 != 0)
                        for (event in StarPromptEvent.entries + listOf(null)) {
                            val raw = request(before, event, now).toString()
                            val actual = NativeBridge.projectStarPrompt(raw)
                            val kotlin = kotlinStep(before, event, now)
                            if (launches == max && event == StarPromptEvent.Launch) {
                                assertEquals(Int.MIN_VALUE, kotlin.getValue("state").jsonObject.getValue("launches").jsonPrimitive.int)
                                assertEquals(raw, "", actual)
                                overflow++
                            } else {
                                assertEquals(raw, kotlin, Json.parseToJsonElement(actual))
                                common++
                            }
                        }
                    }
                }
            }
        }
        assertEquals(18_200, common)
        assertEquals(280, overflow)
        val before = StarPromptState(launches = 20)
        val last = Long.MAX_VALUE - 259_200_000L
        val later = StarPromptEvent.Later
        assertEquals(kotlinStep(before, later, last), Json.parseToJsonElement(NativeBridge.projectStarPrompt(request(before, later, last).toString())))
        assertEquals(Long.MIN_VALUE, starPromptAfter(before, later, last + 1).state.snoozedUntil)
        assertEquals("", NativeBridge.projectStarPrompt(request(before, later, last + 1).toString()))
        println("JNI/Kotlin star-prompt: $common identical; $overflow count overflows rejected; last safe millisecond and first overflow pinned")
    }

    @Test fun invalidJsonNullReferencesAndUnpairedSurrogatesReturnNonNullEmptyStrings() {
        for (name in listOf("projectInjected", "projectStarPrompt")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            assertEquals(name, "", method.invoke(null, null as Any?))
            for (raw in listOf("not JSON", "null", "[]", "{}", """{"expected":null}""")) {
                assertEquals(name, "", method.invoke(null, raw))
            }
        }
        assertEquals("null", NativeBridge.projectInjected("""{"text":""}"""))
        assertEquals("null", NativeBridge.projectInjected("{\"text\":\"�\"}"))
        for (raw in listOf("\uD800", "\uDC00", "\\ud800", "🔔".repeat(16385))) {
            assertEquals("", NativeBridge.projectInjected("{\"text\":\"$raw\"}"))
        }
        assertEquals("", NativeBridge.projectInjected("""{"text":"a","text":"b"}"""))
        val valid = request(StarPromptState(), null, 0).toString()
        for (bad in listOf("\"unknown\"", "{\"launch\":null}", "0", "false")) {
            assertEquals("", NativeBridge.projectStarPrompt(valid.replace("\"event\":null", "\"event\":$bad")))
        }
        assertEquals("", NativeBridge.projectStarPrompt(valid.replace("\"now\":0", "\"now\":-1")))
        assertEquals("", NativeBridge.projectStarPrompt(valid.replace("\"now\":0", "\"now\":0,\"now\":1")))
    }
}
