package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.SIDEBAR_PAGES_MAX
import persona.core.contracts.api.canOmitSidebarPage
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.contracts.api.normalizedSidebarPageKeys
import persona.core.domain.navigation.HEALTH_EXTENSION_PAGE_KEY
import persona.core.rustcore.RustCoreProjections

/** Only page keys cross the organizer boundary, never titles, groups or icons. */
class ObservedSidebar(val catalog: List<String>, val hidden: List<String>)

internal class ShadowNavigationAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::navigation,
) {
    fun alias(raw: String, local: String) = worker.submit(ProjectionKind.SidebarAliases, 1) {
        if (raw.length > 512 || !canOmitSidebarPage(local)) return@submit ProjectionRule.Unsupported
        aliases(listOf(raw), listOf(local))
    }

    fun restored(keys: List<String>) {
        if (keys.isEmpty()) return
        worker.submit(ProjectionKind.SidebarAliases, keys.size) {
            if (!bounded(keys)) return@submit ProjectionRule.Unsupported
            aliases(keys, normalizedSidebarPageKeys(keys))
        }
    }

    private fun aliases(keys: List<String>, local: List<String>): ProjectionRule {
        val request = buildJsonObject { put("pages", buildJsonObject { put("order", strings(keys)) }) }
        return projectSnapshot(request, project, strict = true) { reply ->
            val pages = reply.jsonObject
            check(pages.size == 3 && pages.getValue("shown").jsonArray.isEmpty() && pages.getValue("hidden").jsonArray.isEmpty())
            if (pages.keysOf("order") == local) ProjectionRule.Match else ProjectionRule.SidebarAlias
        }
    }

    // Settings supplies its effective v1/v2 masks and actual hidden entries. This comparison has no
    // placement inputs: all visible keys must remain in catalog order under More, in no section.
    fun visibility(count: Int, enabled: Set<String>, omitted: Set<String>, read: () -> ObservedSidebar) =
        worker.submit(ProjectionKind.SidebarVisibility, count) {
            if (count > SIDEBAR_PAGES_MAX || !bounded(enabled) || !bounded(omitted)) return@submit ProjectionRule.Unsupported
            val sample = read()
            if (sample.catalog.size != count || !bounded(sample.catalog) || !bounded(sample.hidden)) return@submit ProjectionRule.Unsupported
            val keys = sample.catalog.map(::canonicalSidebarPageKey)
            if (!keys.all(::canOmitSidebarPage)) return@submit ProjectionRule.Unsupported
            val hidden = sample.hidden.mapTo(mutableSetOf(), ::canonicalSidebarPageKey)
            val expected = keys.distinct().filterNot { it in hidden }
            val request = buildJsonObject {
                put("catalog", JsonArray(sample.catalog.map { buildJsonObject { put("k", it) } }))
                put("record", buildJsonObject {
                    put("sidebar_enabled", mask(enabled))
                    put("sidebar_omitted", mask(omitted))
                })
            }
            projectSnapshot(request, project, strict = true) { reply ->
                val result = reply.jsonObject
                val section = result.getValue("sections").jsonArray.single().jsonObject
                check(section.size == 2 && section.getValue("id").strictText().isEmpty() && section.getValue("pages").jsonArray.isEmpty())
                val visible = result.keysOf("visible_keys")
                check(result.size == 4 && result.getValue("shown").jsonArray.isEmpty() && result.keysOf("more") == visible)
                if (visible == expected) ProjectionRule.Match else ProjectionRule.SidebarMask
            }
        }

    private fun bounded(keys: Collection<String>) = keys.size <= SIDEBAR_PAGES_MAX && keys.all { it.length <= 512 }
    private fun strings(keys: Collection<String>) = JsonArray(keys.map(::JsonPrimitive))

    // Android's merged Health row also follows the extension key. This migration belongs to the host.
    private fun mask(keys: Set<String>) = strings(if (HEALTH_EXTENSION_PAGE_KEY in keys) keys + "health" else keys)

    private fun JsonObject.keysOf(field: String): List<String> {
        val values = getValue(field).jsonArray
        check(values.size <= SIDEBAR_PAGES_MAX)
        val keys = values.map { it.strictText() }
        check(keys.all { it.isNotEmpty() } && keys.distinct().size == keys.size)
        return keys
    }
}
