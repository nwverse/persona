// Added only to the Inbox unit test source set for the opt-in reader differential.
package persona.feature.inbox

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Test
import persona.core.contracts.generated.InboxStoredSources

class SourceReaderTest {
    private fun JsonObject.flag(key: String) = getValue(key).jsonPrimitive.boolean

    @Test fun readPresenceTrace() {
        val dir = File(System.getProperty("persona.contract.trace"))
        val input = Json.parseToJsonElement(dir.resolve("requests.json").readText()).jsonObject
        val results = input.getValue("presence").jsonArray.map { entry ->
            val offers = entry.jsonObject.getValue("offers").jsonObject
            val stored = (entry.jsonObject["stored_sources"] as? JsonObject)?.let {
                InboxStoredSources(it.flag("lark"), it.flag("mail"))
            }
            val got = inboxSourceVisibility(offers.flag("lark"), offers.flag("mail"), stored)
            buildJsonObject {
                put("lark", got.lark)
                put("mail", got.mail)
            }
        }
        dir.resolve("presence.json").writeText(JsonArray(results).toString())
    }
}
