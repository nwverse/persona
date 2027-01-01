package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Item
import persona.core.contracts.canonicalMcpToolName
import persona.core.domain.ToolNaming
import persona.core.domain.toolBaseName
import persona.core.domain.toolSubjectText
import persona.core.rustcore.RustCoreProjections

/** Replay the neutral readers, not localized words, machine aliases, expanded details or the transcript. */
internal class ShadowToolNamesAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::toolNames,
) {
    fun observe(name: String, input: JsonElement?) = worker.submitTools { report ->
        report(ProjectionKind.ToolHumanize) { words(name) }
        report(ProjectionKind.ToolLabel) { mcp(name) }
        report(ProjectionKind.ToolSubject) { row(name, input) }
        report(ProjectionKind.ToolCommand) { line(name, input) }
        report(ProjectionKind.ToolArguments) { preview(input, emptySet()) }
    }

    fun humanize(name: String) = worker.submit(ProjectionKind.ToolHumanize, 1) { words(name) }
    fun label(name: String) = worker.submit(ProjectionKind.ToolLabel, 1) { mcp(name) }
    fun subject(name: String, input: JsonElement?) = worker.submit(ProjectionKind.ToolSubject, 1) { row(name, input) }
    fun command(name: String, input: JsonElement?) = worker.submit(ProjectionKind.ToolCommand, 1) { line(name, input) }
    fun arguments(input: JsonElement?, skipping: Set<String> = emptySet()) =
        worker.submit(ProjectionKind.ToolArguments, 1) { preview(input, skipping) }

    private fun words(name: String): ProjectionRule {
        if (name.length > 512) return ProjectionRule.Unsupported
        val base = toolBaseName(name)
        return compare("humanize", JsonPrimitive(base)) {
            if (it.strictText() == ToolNaming.humanize(base)) ProjectionRule.Match else ProjectionRule.ToolWords
        }
    }

    private fun mcp(name: String): ProjectionRule {
        if (name.length > 512) return ProjectionRule.Unsupported
        return compare("mcp_label", JsonPrimitive(name)) {
            if (it.optionalText() == ToolNaming.mcpLabel(name)) ProjectionRule.Match else ProjectionRule.ToolLabel
        }
    }

    private fun row(name: String, input: JsonElement?): ProjectionRule {
        return compare("tool_subject", input, name) { reply ->
            // The replay uses English for findings and elapsed time. Never read or change the app's locale.
            val expected = toolSubjectText(Item("call", kind = "tool_use", toolName = name, toolInput = input)).english()
            val actual = reply.strictText()
            when {
                expected == actual -> ProjectionRule.Match
                canonicalMcpToolName(name).startsWith("mcp__") && !ToolNaming.isOtherMcp(name) -> ProjectionRule.ToolRowPrefix
                name == "Workflow" -> ProjectionRule.ToolRowWorkflow
                name in setOf("WebFetch", "Read", "Edit", "MultiEdit", "Write", "NotebookEdit", "NotebookRead") -> ProjectionRule.ToolRowPath
                '\u200b' in actual || '\u200b' in expected || actual.trim() != actual || expected.trim() != expected ||
                    '\n' in actual || '\n' in expected || '\r' in actual || '\r' in expected -> ProjectionRule.ToolRowWhitespace
                else -> ProjectionRule.ToolRow
            }
        }
    }

    private fun line(name: String, input: JsonElement?): ProjectionRule {
        return compare("command_line", input, name) {
            if (it.optionalText() == ToolNaming.commandLine(name, input)) ProjectionRule.Match else ProjectionRule.CommandLine
        }
    }

    private fun preview(input: JsonElement?, skipping: Set<String>): ProjectionRule {
        return compare("arguments", input, skipping = skipping) { result ->
            val args = ToolNaming.arguments(input, skipping)
            val rows = result.jsonArray
            val keys = mutableSetOf<String>()
            for (element in rows) {
                val row = element.jsonObject
                check(row.size == 5 && keys.add(row.getValue("id").strictText()))
                row.getValue("label").strictText()
                row.getValue("value").strictText()
                check(row["code"] == JsonPrimitive(true) || row["code"] == JsonPrimitive(false))
                check(row["lines"] == JsonPrimitive(1) || row["lines"] == JsonPrimitive(3))
            }
            if (rows.size != args.size) return@compare ProjectionRule.ArgumentKeys
            for ((i, arg) in args.withIndex()) {
                val row = rows[i].jsonObject
                if (row["id"] != JsonPrimitive(arg.id)) return@compare ProjectionRule.ArgumentKeys
                if (row["label"] != JsonPrimitive(arg.label)) return@compare ProjectionRule.ArgumentLabel
                if (row["value"] != JsonPrimitive(arg.value)) {
                    // Keep these differences visible: code-point clipping vs graphemes, nested number spelling.
                    val field = (input as? JsonObject)?.get(arg.id)
                    return@compare when {
                        arg.value.codePointCount(0, arg.value.length) == 300 -> ProjectionRule.ArgumentClip
                        field is JsonObject || field is JsonArray -> ProjectionRule.ArgumentNested
                        else -> ProjectionRule.ArgumentPreview
                    }
                }
                if (row["code"] != JsonPrimitive(arg.code) || row["lines"] != JsonPrimitive(arg.lines)) return@compare ProjectionRule.ArgumentStyle
            }
            ProjectionRule.Match
        }
    }

    private fun JsonElement.optionalText() = if (this === JsonNull) null else strictText()

    private fun compare(check: String, input: JsonElement?, tool: String? = null, skipping: Set<String> = emptySet(),
        read: (JsonElement) -> ProjectionRule): ProjectionRule {
        if ((tool?.length ?: 0) > 512 || skipping.size > 128 || skipping.any { it.length > 512 } || !bounded(input)) {
            return ProjectionRule.Unsupported
        }
        val request = buildJsonObject {
            put("check", check)
            put("input", input ?: JsonNull)
            if (tool != null) put("tool", tool)
            if (skipping.isNotEmpty()) put("skipping", JsonArray(skipping.map(::JsonPrimitive)))
        }
        return projectSnapshot(request, project, strict = true, check = read)
    }

    // Rust rejects infinities and non-zero mantissas that round down to zero.
    private fun representableNumber(raw: String): Boolean {
        val number = raw.toDoubleOrNull() ?: return false
        return number.isFinite() && (number != 0.0 || raw.takeWhile { it != 'e' && it != 'E' }.none { it in '1'..'9' })
    }

    // Limit depth, fields and string data before either serialization or Kotlin's recursive preview.
    private fun bounded(input: JsonElement?): Boolean {
        var nodes = MAX_PROJECTION_RECORDS
        var remaining = 65_536
        fun visit(element: JsonElement?, depth: Int): Boolean {
            if (--nodes < 0 || depth > 32) return false
            return when (element) {
                null -> true
                is JsonPrimitive -> {
                    remaining -= element.content.length
                    remaining >= 0 && (element.isString || element === JsonNull || element.content == "true" ||
                        element.content == "false" || representableNumber(element.content))
                }
                is JsonArray -> element.all { visit(it, depth + 1) }
                is JsonObject -> element.all { (key, value) ->
                    remaining -= key.length
                    remaining >= 0 && visit(value, depth + 1)
                }
            }
        }
        return visit(input, 0)
    }
}
