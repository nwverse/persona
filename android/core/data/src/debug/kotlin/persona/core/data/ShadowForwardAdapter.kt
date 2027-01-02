package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

class ObservedForwardOrigin(val machine: String, val session: String, val item: String?)
class ObservedForwardBlock(val kind: String, val title: String, val url: String, val msg: String,
    val attributes: Map<String, String>, val text: String, val origin: ObservedForwardOrigin? = null)
class ObservedForwardRead(val blocks: List<ObservedForwardBlock>, val groups: List<List<Int>>, val rest: String)

/** Compare the actual serialized block, or the entire parse before filtering out non-forward separators. */
internal class ShadowForwardAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::forward,
) {
    fun write(xml: String, block: () -> ObservedForwardBlock?) = worker.submit(ProjectionKind.ForwardWrite, 1) {
        if (xml.length > 131_072) return@submit ProjectionRule.Unsupported
        val local = block() ?: return@submit ProjectionRule.Unsupported
        // The composer has already cut the text. Do not cut it again or invent a localized cut note.
        if (local.kind != "forward" || local.text.codePointCount(0, local.text.length) > 20_000) return@submit ProjectionRule.Unsupported
        val request = buildJsonObject {
            put("operation", "write")
            put("blocks", JsonArray(listOf(local.snapshot(read = false))))
        }
        projectSnapshot(request, project, strict = true) { reply ->
            val actual = reply.strictText()
            check(actual.startsWith("<persona-context kind=\"forward\" ") && actual.endsWith("\n</persona-context>"))
            if (actual == xml) ProjectionRule.Match else ProjectionRule.ForwardXml
        }
    }

    fun read(text: String, count: Int, parsed: () -> ObservedForwardRead?) = worker.submit(ProjectionKind.ForwardRead, count) {
        if (count !in 1..30 || text.length > 131_072) return@submit ProjectionRule.Unsupported
        val local = parsed() ?: return@submit ProjectionRule.Unsupported
        val request = buildJsonObject { put("operation", "read"); put("message", text) }
        projectSnapshot(request, project, strict = true) { reply ->
            val result = reply.jsonObject
            val blocks = result.getValue("blocks").jsonArray
            val groups = result.getValue("groups").jsonArray
            val rest = result.getValue("rest").strictText()
            check(result.size == 3 && blocks.size <= MAX_PROJECTION_RECORDS)
            val forwards = blocks.indices.filter { validateBlock(blocks[it].jsonObject) }
            val indices = groups.map { group ->
                check(group.jsonArray.isNotEmpty())
                group.jsonArray.map { index -> index.jsonPrimitive.int.also { check(index == JsonPrimitive(it)) } }
            }
            check(indices.flatten() == forwards)
            val expected = local.blocks.map { it.snapshot(read = true) }
            when {
                blocks.size != expected.size || blocks.indices.any { blocks[it].jsonObject - "origin" != expected[it] - "origin" } ->
                    ProjectionRule.ForwardBlocks
                blocks != expected -> ProjectionRule.ForwardOrigin
                indices != local.groups -> ProjectionRule.ForwardGroups
                rest != local.rest -> ProjectionRule.ForwardRest
                else -> ProjectionRule.Match
            }
        }
    }

    private fun validateBlock(block: JsonObject): Boolean {
        val forward = block.getValue("kind").strictText() == "forward"
        for (key in listOf("title", "url", "msg", "text")) block.getValue(key).strictText()
        block.getValue("attributes").jsonObject.values.forEach { it.strictText() }
        val origin = block["origin"]?.jsonObject
        if (origin != null) {
            check(forward && origin.size == (if ("item" in origin) 3 else 2))
            for (key in listOf("machine", "session")) check(origin.getValue(key).strictText().isNotEmpty())
            origin["item"]?.let { check(it.strictText().isNotEmpty()) }
        }
        check(block.size == (if (origin == null) 6 else 7))
        return forward
    }

    private fun ObservedForwardBlock.snapshot(read: Boolean) = buildJsonObject {
        if (read) put("kind", kind)
        put("title", title)
        put("url", url)
        put("msg", msg)
        put("attributes", JsonObject(attributes.mapValues { JsonPrimitive(it.value) }))
        put("text", text)
        if (read && origin != null) put("origin", buildJsonObject {
            put("machine", origin.machine)
            put("session", origin.session)
            origin.item?.let { put("item", it) }
        })
    }
}
