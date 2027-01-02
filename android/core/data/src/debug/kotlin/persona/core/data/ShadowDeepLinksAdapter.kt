package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

/** The shell owns all navigation types. Both conversions are deferred until the worker accepts the job. */
internal class ShadowDeepLinksAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::deepLinks,
) {
    fun observe(url: String, count: Int, profiles: () -> List<Pair<String, List<String>>>, decision: () -> JsonObject?) =
        worker.submit(ProjectionKind.DeepLinks, count) {
            if (url.length > MAX_PROJECTION_BYTES) return@submit ProjectionRule.Unsupported
            val hubs = profiles()
            // The shell can synthesize an unnamed current hub. Rust requires unique, nonblank IDs.
            if (hubs.size != count || hubs.sumOf { it.second.size.toLong() } + count > MAX_PROJECTION_RECORDS ||
                hubs.any { (id, _) -> id.isBlank() || id.any(Char::isISOControl) } || hubs.distinctBy { it.first }.size != count) {
                return@submit ProjectionRule.Unsupported
            }
            val expected = decision() ?: return@submit ProjectionRule.Unsupported
            val request = buildJsonObject {
                put("operation", "parse")
                put("url", url)
                put("hubs", JsonArray(hubs.map { (id, addresses) -> buildJsonObject {
                    put("id", id)
                    put("addresses", JsonArray(addresses.map { JsonPrimitive(it) }))
                } }))
            }
            projectSnapshot(request, project) {
                when {
                    it == expected -> ProjectionRule.Match
                    expected["page"] == JsonNull -> ProjectionRule.Refusal
                    else -> ProjectionRule.Page
                }
            }
        }
}
