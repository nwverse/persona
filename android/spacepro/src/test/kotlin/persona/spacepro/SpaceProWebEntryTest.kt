package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.spacepro.ui.PackagedHubWeb
import persona.spacepro.ui.WorkspaceLocation

class SpaceProWebEntryTest {
    private val origin = "http://p-example.persona.localhost:19345"
    private val site = PackagedHubWeb { name ->
        name.takeIf { it in setOf("index.html", "admin/index.html", "assets/app.js", "pake/client.wasm", "public-share/index.html") }?.byteInputStream()
    }

    @Test
    fun completeApplicationRoutesUseTheBundledProductionEntrypointAndAssets() {
        for (path in listOf("/", "/s/mac-1/chat-2", "/screen/mac-1", "/machines/mac-1/files", "/settings")) {
            assertEquals("index.html", requireNotNull(site.open(path)).stream.bufferedReader().use { it.readText() })
        }
        assertEquals("admin/index.html", requireNotNull(site.open("/admin/")).stream.bufferedReader().use { it.readText() })
        assertEquals("text/javascript; charset=utf-8", requireNotNull(site.open("/assets/app.js")).contentType)
        assertEquals("application/wasm", requireNotNull(site.open("/pake/client.wasm")).contentType)
    }

    @Test
    fun missingAssetsAndPrivateOrUpstreamPathsNeverBecomeAnHtmlPage() {
        for (path in listOf(
            "/assets/missing.js", "/pake/missing.wasm", "/admin/assets/missing.css", "/public-share/index.html", "/share/signed-id", "/share-assets/app.js",
            "/missing.png", "/.env", "/static/../file", "relative", "//evil", "/api/v1/machines", "/ws", "/ws/x", "/a\\b",
        )) {
            assertNull(path, site.open(path))
        }
    }

    @Test
    fun detachedWindowsUseTheExactSelectedOfficialRouteAndPrivateOrigin() {
        val key = SessionKey("computer", "session+a/b")
        assertEquals(key, WorkspaceLocation.from("$origin/s/computer/session%2Ba%2Fb?view=details", origin).session)
        assertEquals(key, WorkspaceLocation.from("$origin/t/computer/work/slot/session%2Ba%2Fb", origin).session)
        assertEquals(key, WorkspaceLocation.from("$origin/persona/session%2Ba%2Fb?machine=computer", origin).session)
        assertEquals("computer", WorkspaceLocation.from("$origin/machines/computer/files?path=docs", origin).machine)
        for (url in listOf("https://elsewhere.example/s/computer/id", "http://p-example.persona.localhost:9000/s/computer/id", "$origin/s/missing", "$origin/terminal", "$origin/t/computer/work/slot")) {
            assertNull(WorkspaceLocation.from(url, origin).session)
        }
    }

    @Test
    fun onlyTheExactScopedActionCanOpenTheSelectedNativeWindow() {
        val action = "$origin/_spacepro/window"
        assertEquals(SessionKey("mac one", "s+id/1"), WorkspaceLocation.windowAction(
            "$action?type=agent&machine=mac%20one&session=s%2Bid%2F1", origin,
        )?.session)
        assertEquals(WorkspaceLocation(machine = "mac"), WorkspaceLocation.windowAction("$action?type=screen&machine=mac", origin))
        for (url in listOf(
            "$action?type=agent&machine=mac", "$action?type=screen&machine=mac&session=s",
            "$action?type=agent&machine=mac&session=one&session=two", "$action?type=screen&machine=mac#fragment",
            "$action?type=screen&machine=", "$action?type=screen&machine=mac&extra=x",
            "https://outside.example/_spacepro/window?type=screen&machine=mac",
            "$origin/_spacepro/window/other?type=screen&machine=mac",
        )) assertNull(url, WorkspaceLocation.windowAction(url, origin))
    }

    @Test
    fun recoveryRetainsOnlyTheSelectedConversationAndSafeDocumentLocation() {
        assertEquals("/persona/chat?machine=a%20b&manager=z", WorkspaceLocation.resumableRoute(
            "$origin/persona/chat?manager=z&extra=discard&machine=a%20b#discard", origin,
        ))
        assertEquals("/s/mac/chat", WorkspaceLocation.resumableRoute("$origin/s/mac/chat?q=discard#discard", origin))
        for (path in listOf("/api/v1/events", "/__workspace/drafts", "/ws", "/_spacepro/window", "/assets/a.js")) {
            assertNull(WorkspaceLocation.resumableRoute(origin + path, origin))
        }
        assertNull(WorkspaceLocation.resumableRoute("https://elsewhere.example/settings", origin))
        assertTrue(WorkspaceLocation.externalLink("https://docs.example/support"))
        for (url in listOf("http://docs.example", "https://user@docs.example", "https://p-example.persona.localhost", "https://127.0.0.1", "file:///cache")) {
            assertFalse(url, WorkspaceLocation.externalLink(url))
        }
    }
}
