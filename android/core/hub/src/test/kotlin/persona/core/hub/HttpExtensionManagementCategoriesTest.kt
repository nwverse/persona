package persona.core.hub

import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ExtensionUiContext
import persona.core.contracts.generated.ExtensionAlertPriority
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

/**
 * T13402-16: `ExtensionManagement.notificationCategories()` is `GET /api/v1/extensions/-/notification-categories`
 * and must answer null on an older hub's 404 or any failure, so the Android channel sync never reconciles (and never
 * deletes channels) from a failed list.
 */
class HttpExtensionManagementCategoriesTest {
    private val device = ExtensionUiContext(tz = "Asia/Shanghai", locale = "zh-Hans-CN", platform = "android", uiVersion = 12)

    private fun <T> withHub(block: suspend (MockWebServer, HttpExtensionManagement) -> T): T = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            block(server, HttpExtensionManagement({ path, method, body ->
                http.newCall(Request.Builder().url(server.url(path)).method(method, body).build()).execute()
            }, device = { device }, legacy = false))
        }
    }

    @Test fun parsesTheCategoryListFromTheHubWideRoute() = withHub { server, api ->
        server.enqueue(MockResponse().setBody("""{"categories":[
            {"extension":"example-gateway","extension_name":"Example Gateway","id":"digest","title":"Digest",
             "priority":"P2","enabled":true,"can_disable":true},
            {"extension":"health-reminders","extension_name":"Health","id":"reminders","title":"Reminders",
             "priority":"P0","enabled":false,"can_disable":false}
        ]}"""))

        val answer = api.notificationCategories()
        val categories = requireNotNull(answer).categories
        assertEquals(2, categories.size)

        val digest = categories[0]
        assertEquals("example-gateway", digest.extension.raw)
        assertEquals("Example Gateway", digest.extensionName)
        assertEquals("digest", digest.id.raw)
        assertEquals("Digest", digest.title)
        assertEquals(ExtensionAlertPriority.P2, digest.priority)
        assertTrue(digest.enabled)
        assertTrue(digest.canDisable)

        val reminders = categories[1]
        assertEquals("health-reminders", reminders.extension.raw)
        assertEquals("reminders", reminders.id.raw)
        assertEquals(ExtensionAlertPriority.P0, reminders.priority)
        assertEquals(false, reminders.enabled)
        assertEquals(false, reminders.canDisable)

        val request = server.takeRequest()
        assertEquals("GET", request.method)
        assertEquals("/api/v1/extensions/-/notification-categories", request.path)
    }

    @Test fun emptyListDecodesAsAnEmptySuccessfulAnswer() = withHub { server, api ->
        server.enqueue(MockResponse().setBody("""{"categories":[]}"""))
        val answer = requireNotNull(api.notificationCategories())
        assertTrue(answer.categories.isEmpty())
        assertEquals("/api/v1/extensions/-/notification-categories", server.takeRequest().path)
    }

    @Test fun olderHub404ReturnsNull() = withHub { server, api ->
        server.enqueue(MockResponse().setResponseCode(404).setBody("""{"code":"not_found"}"""))
        assertNull(api.notificationCategories())
        assertEquals("/api/v1/extensions/-/notification-categories", server.takeRequest().path)
    }

    @Test fun serverFailureReturnsNull() = withHub { server, api ->
        server.enqueue(MockResponse().setResponseCode(500).setBody("boom"))
        assertNull(api.notificationCategories())
        assertEquals("/api/v1/extensions/-/notification-categories", server.takeRequest().path)
    }

    @Test fun malformedBodyReturnsNullInsteadOfThrowing() = withHub { server, api ->
        server.enqueue(MockResponse().setBody("""{"categories":"not-a-list"}"""))
        assertNull(api.notificationCategories())
    }

    @Test fun legacyPluginBaseAlsoCallsTheReservedRouteAndTreats404AsNull() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val api = HttpExtensionManagement({ path, method, body ->
                http.newCall(Request.Builder().url(server.url(path)).method(method, body).build()).execute()
            }, device = { device }, legacy = true)
            server.enqueue(MockResponse().setResponseCode(404))
            assertNull(api.notificationCategories())
            assertEquals("/api/v1/plugins/-/notification-categories", server.takeRequest().path)
        }
    }
}
