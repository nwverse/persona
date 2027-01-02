package persona.core.data

import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.generated.InboxStoredSources
import persona.core.rustcore.RustCoreProjections

internal class ShadowInboxSourcesAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::inboxSources,
) {
    fun observe(larkOffered: Boolean, mailOffered: Boolean, stored: InboxStoredSources?, lark: Boolean, mail: Boolean) =
        worker.submit(ProjectionKind.InboxSources, 2) {
            val request = buildJsonObject {
                put("operation", "presence")
                put("input", buildJsonObject {
                    put("offers", flags(larkOffered, mailOffered))
                    // Omission means unknown. A known false must survive default-value elision.
                    if (stored != null) put("stored_sources", flags(stored.lark, stored.mail))
                })
            }
            projectSnapshot(request, project, strict = true) { reply ->
                val result = reply.jsonObject
                check(result.keys == setOf("lark", "mail") && result.values.all { it == JsonPrimitive(true) || it == JsonPrimitive(false) })
                if (result == flags(lark, mail)) ProjectionRule.Match else ProjectionRule.SourceVisibility
            }
        }

    private fun flags(lark: Boolean, mail: Boolean) = buildJsonObject { put("lark", lark); put("mail", mail) }
}
