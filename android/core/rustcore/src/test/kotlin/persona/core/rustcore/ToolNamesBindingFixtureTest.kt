package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.domain.ToolNaming
import persona.core.domain.toolSubject

class ToolNamesBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())

    private fun project(request: JsonObject): JsonElement {
        val output = NativeBridge.projectToolNames(request.toString())
        assertTrue("JNI rejected $request", output.isNotEmpty())
        return Json.parseToJsonElement(output)
    }

    @Test fun completeResultsThroughHostJni() {
        val names = read("native/app-core/tests/tool_names_manifest.json").jsonArray
        val doc = read("spec/fixtures/tool-names/cases.json").jsonObject
        val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        assertEquals(81, names.size)
        assertEquals(81, names.distinct().size)
        assertEquals(names, cases.map { it.getValue("name") })
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val expected = case.getValue("expected")
            val request = JsonObject(case - "expected" - "name")
            val actual = project(request)
            assertEquals(name, expected, actual)
            assertNotEquals(name, if (expected is JsonArray) JsonArray(expected + JsonNull) else JsonPrimitive("wrong"), actual)
            assertEquals(name, kotlinResult(request), actual)
        }
        println("JNI tool-names: ${cases.size}/81 complete results against fixtures and Kotlin")
    }

    @Test fun refusalsAreNotValidEmptyResults() {
        for (bad in listOf(
            "not JSON", "null", "[]", "{}", """{"check":"unknown","input":{}}""", """{"check":0,"input":"x"}""",
            """{"check":"humanize","input":false}""", """{"check":"tool_subject","input":{}}""",
            """{"check":"arguments","input":{},"skipping":[2]}""", """{"check":"subject","input":{},"expected":""}""",
        )) assertEquals(bad, "", NativeBridge.projectToolNames(bad))
        assertEquals("null", NativeBridge.projectToolNames("""{"check":"mcp_label","input":"Read"}"""))
        assertEquals("\"\"", NativeBridge.projectToolNames("""{"check":"subject","input":null}"""))
        assertEquals("[]", NativeBridge.projectToolNames("""{"check":"arguments","input":null}"""))
    }

    // The existing Android implementations, not a second copy of the Rust projection.
    private fun kotlinResult(request: JsonObject): JsonElement {
        val input = request.getValue("input")
        fun name() = input.jsonPrimitive.content
        fun tool() = request.getValue("tool").jsonPrimitive.content
        return when (request.getValue("check").jsonPrimitive.content) {
            "humanize" -> JsonPrimitive(ToolNaming.humanize(name()))
            "server_name" -> JsonPrimitive(ToolNaming.serverName(name()))
            "table_name" -> JsonPrimitive(ToolNaming.tableName(name()))
            "mcp_label" -> JsonPrimitive(ToolNaming.mcpLabel(name()))
            "subject" -> JsonPrimitive(ToolNaming.subject(input))
            "tool_subject" -> JsonPrimitive(toolSubject(Item("call", kind = "tool_use", toolName = tool(), toolInput = input)))
            "command_line" -> JsonPrimitive(ToolNaming.commandLine(tool(), input))
            "arguments" -> {
                val skip = request["skipping"]?.jsonArray.orEmpty().map { it.jsonPrimitive.content }.toSet()
                JsonArray(ToolNaming.arguments(input, skip).map { arg ->
                    buildJsonObject {
                        put("id", arg.id); put("label", arg.label); put("value", arg.value)
                        put("code", arg.code); put("lines", arg.lines)
                    }
                })
            }
            else -> error("Unknown operation")
        }
    }

    // Independent controls for observed differences outside the shared corpus. Assert both sides,
    // rather than normalizing the output of either implementation in the differential above.
    @Test fun appleReferenceBoundaries() {
        fun argumentValue(request: JsonObject, actual: (JsonObject) -> JsonElement) =
            actual(request).jsonArray.single().jsonObject.getValue("value").jsonPrimitive.content
        for ((literal, android, apple) in listOf(
            Triple("-0.0", "0", "-0"), Triple("1e16", "10000000000000000", "1e+16"),
        )) {
            val request = Json.parseToJsonElement("""{"check":"arguments","input":{"a":{"n":$literal}}}""").jsonObject
            assertEquals("""{"n":$android}""", argumentValue(request, ::kotlinResult))
            assertEquals("""{"n":$apple}""", argumentValue(request, ::project))
        }
        val prefix = "a".repeat(299)
        val request = buildJsonObject {
            put("check", "arguments")
            put("input", buildJsonObject { put("title", prefix + "é!") })
        }
        assertEquals(prefix + "e", argumentValue(request, ::kotlinResult))
        assertEquals(prefix + "é", argumentValue(request, ::project))
        for ((tool, android, apple) in listOf(
            Triple("mcp__persona__Bash", "", " run\r\nnext"),
            Triple("PowerShell", "run", " run\r\nnext"),
        )) {
            val row = buildJsonObject {
                put("check", "tool_subject"); put("tool", tool)
                put("input", buildJsonObject { put("command", " run\r\nnext") })
            }
            assertEquals(JsonPrimitive(android), kotlinResult(row))
            assertEquals(JsonPrimitive(apple), project(row))
        }
    }

    @Test fun differentialAgainstKotlin() {
        var count = 0
        fun compare(check: String, input: JsonElement, tool: String? = null, skipping: List<String>? = null) {
            val request = buildJsonObject {
                put("check", check)
                put("input", input)
                if (tool != null) put("tool", tool)
                if (skipping != null) put("skipping", JsonArray(skipping.map(::JsonPrimitive)))
            }
            assertEquals(request.toString(), kotlinResult(request), project(request))
            count++
        }
        for (sep in listOf("_", "-", ".", "/", ":", " ", "_-")) {
            for (word in listOf("HTTPServer", "getPRComments", "ios", "github", "ABC", "v2Build", "λTest")) {
                compare("humanize", JsonPrimitive("find$sep$word${sep}URL"))
                for (prefix in listOf("", "plugin_", "claude_ai_", "plugin_claude_ai_")) {
                    compare("server_name", JsonPrimitive("$prefix$word$sep$word"))
                }
            }
        }
        val args = Json.parseToJsonElement("""{"title":"fallback","command":"run\nagain","taskId":5,"file_path":"/a/b"}""")
        for (server in listOf("files", "plugin_github_github", "claude_ai_drive", "relay__mcp__files", "relay__mcp__persona", "persona", "plugin_persona")) {
            for (tool in listOf("Bash", "PowerShell", "Monitor", "Read", "TaskUpdate", "ListAgents")) {
                val name = "mcp__${server}__$tool"
                compare("table_name", JsonPrimitive(name))
                compare("mcp_label", JsonPrimitive(name))
                compare("command_line", args, name)
                // Kotlin's named rows dispatch on the full name, not a Persona-prefixed built-in.
                if (ToolNaming.isOtherMcp(name)) compare("tool_subject", args, name)
            }
        }
        for (key in ToolNaming.subjectKeys + "other") {
            for (value in listOf("", "  ", " \r\nword\nnext ", "C:\\a\\file.txt", "/a/b/", "line\u2028next", "🦀".repeat(301))) {
                val input = buildJsonObject { put(key, value); put("z", "fallback"); put("count", 3) }
                compare("subject", input)
                compare("arguments", input)
                compare("arguments", input, skipping = listOf(key, "missing"))
            }
        }
        for (seconds in listOf(-1, 0, 59, 60, 61, 3599, 3600, 7201)) {
            for (reason in listOf("", "wait\nnext")) {
                compare("tool_subject", buildJsonObject { put("delaySeconds", seconds); put("reason", reason) }, "ScheduleWakeup")
            }
        }
        for (number in listOf("0", "-4.0", "1.5", "0.0001", "1e-5", "1e20", "-1e-30", "18446744073709551615")) {
            val input = Json.parseToJsonElement("""{"ids":[false,null,$number],"x":$number,"m":{"z":[null,$number],"a":"x/y"}}""")
            compare("arguments", input)
        }
        assertEquals(740, count)
        println("JNI tool-names: $count generated requests matched Kotlin")
    }
}
