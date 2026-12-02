package persona.core.contracts

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.HubUpdateStatus

// The hub broadcasts the shared status from docs/operations/hub-update.md, "In the App".
class HubUpdateContractTest {
    @Test fun anUpdateEventDecodes() {
        val event = ServerEvent.decode("""{"type":"hub_update","update":{"version":"1.42.0","build":420,"channel":"release",
            "can_update":true,"state":"downloading","progress":"12/40 MB","busy":[],"auto":false,"auto_notice":true,"confirmed":true}}""")
        val update = (event as HubUpdateEvent).update
        assertEquals("downloading", (update.state).zhAny())
        assertEquals("12/40 MB", (update.progress).zhAny())
        assertTrue(update.working && update.autoNotice)
    }

    @Test fun withoutTheStatusItIsNotOne() {
        assertNull(ServerEvent.decode("""{"type":"hub_update"}"""))
    }

    @Test fun itRoundTrips() {
        val event = HubUpdateEvent(HubUpdateStatus(version = "1.0.0", state = "idle"))
        assertEquals(event, ServerEvent.decode(JsonCodec.encodeToString(ServerEvent.serializer(), event)))
    }

    @Test fun controlledStatusAndLegacyStatusDecodeWithTheSameClient() {
        val fixture = File(System.getProperty("persona.repo.root"), "spec/fixtures/hub-upgrade/events.json")
        val cases = JsonCodec.parseToJsonElement(fixture.readText()).jsonObject.getValue("cases").jsonArray
        for (sample in cases) {
            val row = sample.jsonObject
            val event = row.getValue("event").jsonObject
            val wire = event.getValue("update").jsonObject
            val update = (ServerEvent.decode(event.toString()) as HubUpdateEvent).update
            assertEquals(row.getValue("state").jsonPrimitive.content, update.state)
            assertEquals(row.getValue("working").jsonPrimitive.boolean, update.working)
            if (row.getValue("name").jsonPrimitive.content == "pinned Docker") {
                assertFalse(update.canUpdate)
                assertEquals("ghcr.io/nwverse/persona", update.image?.name)
                assertEquals("1.0.0", update.image?.tag)
                assertTrue(update.image?.pinned == true)
            } else {
                assertTrue(update.canUpdate && update.latest?.held?.isNotEmpty() == true)
            }
            assertEquals(update, JsonCodec.decodeFromJsonElement(HubUpdateStatus.serializer(), wire))
            assertEquals(update, JsonCodec.decodeFromJsonElement(HubUpdateStatus.serializer(), JsonObject(wire - "upgrade")))
        }
    }

    @Test fun helloDecodesUpdateCompatFields() {
        val event = ServerEvent.decode("""{"type":"hello","features":["x"],"channel":"release","build":202611021500,"protocol":1,"min_app_build":95}""")
        val hello = event as Hello
        assertEquals("release", (hello.channel).zhAny())
        assertEquals(202611021500L, hello.build)
        assertEquals(1, hello.protocol)
        assertEquals(95, hello.minAppBuild)
    }
}
