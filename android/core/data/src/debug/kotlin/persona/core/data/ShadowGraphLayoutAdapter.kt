package persona.core.data

import kotlin.math.abs
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.double
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.generated.ExtensionGraphComponent
import persona.core.contracts.generated.ExtensionGraphEdge
import persona.core.rustcore.RustCoreProjections

class ObservedGraphLayout(
    val at: Map<String, Pair<Double, Double>>, val size: Pair<Double, Double>, val edges: List<ExtensionGraphEdge>,
    val order: List<String>, val depth: Map<String, Int>, val folds: Map<String, Int>, val frames: List<Pair<String, List<String>>>,
)

/** Use only topology and the active folds. Titles, links, actions and edge annotations are not layout inputs. */
internal class ShadowGraphLayoutAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::graphLayout,
) {
    fun observe(graph: ExtensionGraphComponent, folded: Set<String>?, read: () -> ObservedGraphLayout) =
        worker.submit(ProjectionKind.GraphLayout, graph.nodes.size) {
            val edges = graph.edges.orEmpty()
            val active = folded ?: graph.folded.orEmpty()
            if (graph.nodes.size !in 1..300 || edges.size > 600 || active.size > 300 ||
                graph.nodes.any { it.id.length > 256 || (it.group?.length ?: 0) > 120 } ||
                edges.any { it.from.length > 256 || it.to.length > 256 } || active.any { it.length > 256 } ||
                (graph.layout?.length ?: 0) > 32 || (graph.direction?.length ?: 0) > 32) return@submit ProjectionRule.Unsupported
            val input = buildJsonObject {
                put("layout", graph.layout)
                put("direction", graph.direction)
                put("nodes", JsonArray(graph.nodes.map { node -> buildJsonObject {
                    put("id", node.id)
                    put("group", node.group)
                } }))
                put("edges", JsonArray(edges.map { edge -> buildJsonObject {
                    put("from", edge.from)
                    put("to", edge.to)
                } }))
                put("folded", JsonArray(active.map(::JsonPrimitive)))
            }
            projectSnapshot(input, project, strict = true) { compare(it.jsonObject, read()) }
        }

    private fun compare(result: JsonObject, local: ObservedGraphLayout): ProjectionRule {
        check(result.size == 7)
        val points = result.getValue("at").jsonObject.mapValues { it.value.jsonArray.point() }
        val size = result.getValue("size").jsonArray.point()
        val edges = result.getValue("edges").jsonArray.map {
            val edge = it.jsonArray
            check(edge.size == 2)
            edge[0].strictText() to edge[1].strictText()
        }
        val order = result.getValue("order").jsonArray.map { it.strictText() }
        val depth = result.counts("depth")
        val folds = result.counts("folds")
        val frames = result.getValue("frames").jsonArray.map {
            val frame = it.jsonObject
            check(frame.size == 2)
            frame.getValue("group").strictText() to frame.getValue("members").jsonArray.map { id -> id.strictText() }
        }
        return when {
            points.keys != local.at.keys || points.any { (id, point) -> !point.near(local.at.getValue(id)) } -> ProjectionRule.GraphPoints
            !size.near(local.size) -> ProjectionRule.GraphSize
            edges != local.edges.map { it.from to it.to } -> ProjectionRule.GraphEdges
            order != local.order -> ProjectionRule.GraphOrder
            depth != local.depth -> ProjectionRule.GraphDepth
            folds != local.folds -> ProjectionRule.GraphFolds
            frames != local.frames -> ProjectionRule.GraphFrames
            else -> ProjectionRule.Match
        }
    }

    private fun JsonObject.counts(field: String) = getValue(field).jsonObject.mapValues { (_, value) ->
        value.jsonPrimitive.int.also { check(it >= 0 && value == JsonPrimitive(it)) }
    }

    private fun JsonArray.point(): Pair<Double, Double> {
        check(size == 2 && all { !it.jsonPrimitive.isString && it.jsonPrimitive.double.isFinite() })
        return get(0).jsonPrimitive.double to get(1).jsonPrimitive.double
    }

    private fun Pair<Double, Double>.near(other: Pair<Double, Double>) =
        abs(first - other.first) <= 1e-9 && abs(second - other.second) <= 1e-9
}
