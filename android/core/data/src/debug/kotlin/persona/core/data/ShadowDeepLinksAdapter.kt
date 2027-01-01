package persona.core.data

import java.net.URI
import java.net.URLDecoder
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.ProtocolCompatibility
import persona.core.navigation.AgentsRoute
import persona.core.navigation.ChannelRoute
import persona.core.navigation.ConnectorRoute
import persona.core.navigation.ExtensionCatalogRoute
import persona.core.navigation.ExtensionRoute
import persona.core.navigation.ExtensionUiRoute
import persona.core.navigation.HubLinks
import persona.core.navigation.HubPage
import persona.core.navigation.InboxItemRoute
import persona.core.navigation.InboxRoute
import persona.core.navigation.MachineDetailRoute
import persona.core.navigation.MachinesRoute
import persona.core.navigation.ModelPurposeRoute
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute
import persona.core.navigation.SettingsRoute
import persona.core.navigation.TodoDetailRoute
import persona.core.navigation.TodosRoute
import persona.core.rustcore.RustCoreProjections

/** Observe parse results (including refusals), never the subsequent routing or pairing actions. */
internal class ShadowDeepLinksAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::deepLinks,
) {
    fun observe(url: String, hubs: List<HubLinks.Hub>, local: HubLinks.Result) = worker.submit(ProjectionKind.DeepLinks, hubs.size) {
        // With no groups the shell synthesizes an unnamed current hub. Rust requires unique, nonblank IDs.
        if (url.length > MAX_PROJECTION_BYTES || hubs.sumOf { it.addresses.size.toLong() } + hubs.size > MAX_PROJECTION_RECORDS ||
            hubs.any { it.id.isBlank() || it.id.any(Char::isISOControl) } || hubs.distinctBy { it.id }.size != hubs.size ||
            !comparable(url, local)) return@submit ProjectionRule.Unsupported
        val expected = when (local) {
            is HubLinks.Result.Rejected -> buildJsonObject {
                put("page", JsonNull)
                put("reason", when (local.reason) {
                    HubLinks.Reason.External -> "external"
                    HubLinks.Reason.NotAPage -> "not-a-page"
                    HubLinks.Reason.Unsafe -> "unsafe"
                })
            }
            is HubLinks.Result.Page -> {
                val fields = destination(local.page) ?: return@submit ProjectionRule.Unsupported
                buildJsonObject { put("page", buildJsonObject {
                    fields.forEach { (key, value) -> put(key, value) }
                    local.hub?.let { put("hub", it) }
                }) }
            }
        }
        val request = buildJsonObject {
            put("operation", "parse")
            put("url", url)
            put("hubs", JsonArray(hubs.map { hub -> buildJsonObject {
                put("id", hub.id)
                put("addresses", JsonArray(hub.addresses.map { JsonPrimitive(it) }))
            } }))
        }
        projectSnapshot(request, project) {
            when {
                it == expected -> ProjectionRule.Match
                local is HubLinks.Result.Rejected -> ProjectionRule.Refusal
                else -> ProjectionRule.Page
            }
        }
    }

    // Kotlin decodes once and keeps the first query value. Rust also checks nested escapes, conflicting
    // hub hints and unsafe schemes. Do not treat differences in those policies as route comparisons.
    private fun comparable(url: String, local: HubLinks.Result): Boolean {
        if (url != url.trim() || url.contains("%25")) return false
        val uri = try { URI(url) } catch (_: java.net.URISyntaxException) { return false }
        val scheme = uri.scheme?.lowercase()
        if (scheme in setOf("javascript", "file", "data", "vbscript")) return false
        val app = scheme in ProtocolCompatibility.appSchemes
        if (app && uri.host.isNullOrEmpty()) return false
        if ((scheme == "http" || scheme == "https") && (uri.host.isNullOrEmpty() || uri.port == 0 || uri.port > 65535)) return false
        val query = parameters(uri) ?: return false
        // The older app spelling wraps a single path and its own query. Keep the two scopes separate.
        if (app && uri.host.equals("open", true) && uri.path.isNullOrEmpty()) {
            query["route"]?.let { route ->
                val inner = try { URI(route) } catch (_: java.net.URISyntaxException) { return false }
                if (inner.isAbsolute || inner.rawAuthority != null || !route.startsWith('/')) return false
                return sharedRoute(inner, parameters(inner) ?: return false, local)
            }
            if ("machine" in query || "session" in query) {
                return listOf("machine", "session").all { name ->
                    val id = query[name].orEmpty()
                    id.isNotBlank() && id != "." && id != ".." && '/' !in id && '\\' !in id
                }
            }
        }
        return sharedRoute(uri, query, local)
    }

    private fun parameters(uri: URI): Map<String, String>? {
        val parts = uri.rawQuery.orEmpty().split('&', limit = MAX_PROJECTION_RECORDS + 1)
        if (parts.size > MAX_PROJECTION_RECORDS || uri.query.orEmpty().any { it.isISOControl() || it == '�' }) return null
        val query = mutableMapOf<String, String>()
        try {
            for (part in parts) {
                val key = URLDecoder.decode(part.substringBefore('='), "UTF-8")
                if (key in query) return null
                query[key] = URLDecoder.decode(part.substringAfter('=', ""), "UTF-8")
            }
        } catch (_: IllegalArgumentException) {
            return null
        }
        return query
    }

    private fun sharedRoute(uri: URI, query: Map<String, String>, local: HubLinks.Result): Boolean {
        val path = uri.path.orEmpty()
        val parts = path.split('/', limit = MAX_PROJECTION_RECORDS + 1)
        if (parts.size > MAX_PROJECTION_RECORDS || path.any { it == '\\' || it.isISOControl() || it == '�' } ||
            parts.any { it == "." || it == ".." }) return false
        val key = ((local as? HubLinks.Result.Page)?.page as? HubPage.Screen)?.key
        // Android retains an old place link, aliases /tasks to /todos and drops calendar hints on the list.
        if ((key == AgentsRoute && "t" in parts) || (key is TodoDetailRoute && "tasks" in parts)) return false
        if (key == TodosRoute && ("mode" in query || "date" in query)) return false
        if (key is ExtensionUiRoute && (key.manager != null || "subscriptions" in parts || "settings" in parts)) return false
        // Only these Settings paths map to the same tuple. Android can reject an owner-qualified path
        // outright or translate an integration token to a specific screen, and has no second owner field.
        val legacy = uri.scheme?.lowercase() in ProtocolCompatibility.appSchemes && uri.host.equals("settings", true)
        if (legacy || "settings" in parts) {
            if ('@' in path || "integration" in query || "plugin" in query || query["tab"] in
                setOf("plugins", "avatar", "messaging", "shortcuts", "sources")) return false
            if ("manager" in query && (key == SettingsRoute || key is SettingsPageRoute || key is ChannelRoute)) return false
            val tail = if (legacy) path.trim('/') else path.substringAfterLast("/settings/", "").trimEnd('/')
            return tail.isEmpty() || tail == "sent" || tail == "integrations" ||
                (legacy && tail.startsWith("extensions/") && key is ExtensionRoute) ||
                (tail.startsWith("integrations/-market/") && key is ExtensionCatalogRoute)
        }
        return true
    }

    private fun destination(page: HubPage): JsonObject? = when (page) {
        is HubPage.Agent -> fields("session", "machine" to page.machineId, "session" to page.sessionId,
            "at" to page.itemId, "view" to page.view)
        is HubPage.Conversation -> if (page.sessionId == null) fields("persona") else fields("conversation",
            "id" to page.sessionId, "machine" to page.machineId, "manager" to page.managerId, "at" to page.itemId)
        HubPage.NewConversation -> fields("persona-new")
        is HubPage.Knowledge -> fields("knowledge", "kind" to page.kind)
        is HubPage.KnowledgeEntry -> fields("knowledge-entry", "kind" to page.kind, "id" to page.id)
        is HubPage.Screen -> when (val key = page.key) {
            AgentsRoute -> fields("agents")
            InboxRoute -> fields("inbox")
            is InboxItemRoute -> fields("inbox-item", "id" to key.itemId, "manager" to key.manager)
            TodosRoute -> fields("todos")
            is TodoDetailRoute -> fields("todo", "id" to key.todoId)
            MachinesRoute -> fields("machines")
            is MachineDetailRoute -> fields("machine", "id" to key.machineId, "range" to key.range, "subview" to key.subview)
            SettingsRoute -> fields("settings")
            is ModelPurposeRoute -> settings("models", key.purposeId, key.manager)
            is ConnectorRoute -> settings("connectors", key.connectorId, key.manager)
            is ChannelRoute -> settings("channels", key.channelId)
            is ExtensionRoute -> settings("extensions", key.extensionId, key.manager)
            is ExtensionCatalogRoute -> settings("integrations", "-market/${key.marketId}/${key.extensionId}", key.manager)
            is ExtensionUiRoute -> fields("extension", "extension" to key.extensionId, "ui" to key.uiId, "state" to key.state)
            is SettingsPageRoute -> when (key.page) {
                SettingsPage.Sent -> settings("connectors", "-sent")
                SettingsPage.Connectors -> settings("connectors")
                SettingsPage.Hubs -> settings("hub")
                SettingsPage.Integrations -> settings("integrations")
                SettingsPage.ModelConfig -> settings("models")
                SettingsPage.Extensions -> settings("extensions")
                SettingsPage.Channels -> settings("channels")
                else -> null
            }
            else -> null
        }
    }

    private fun settings(tab: String, item: String? = null, manager: String? = null) =
        fields("settings", "tab" to tab, "item" to item, "manager" to manager)

    private fun fields(page: String, vararg entries: Pair<String, String?>) = buildJsonObject {
        put("page", page)
        for ((key, value) in entries) if (value != null) put(key, value)
    }
}
